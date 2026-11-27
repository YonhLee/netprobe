package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// 日志事件记录结构体
type Event struct {
	At       time.Time `json:"at"`
	Level    string    `json:"level"` // info | ok | warn | error
	TargetID string    `json:"target_id,omitempty"`
	Message  string    `json:"message"`
}

// 状态结构体
type Status struct {
	Total           int           `json:"total"`
	Healthy         int           `json:"healthy"`
	Unhealthy       int           `json:"unhealthy"`
	Degraded        int           `json:"degraded"`
	Pending         int           `json:"pending"`
	LastRound       time.Time     `json:"last_round"`
	IntervalSec     int           `json:"interval_sec"`
	MailEnabled     bool          `json:"mail_enabled"`
	MailPasswordSet bool          `json:"mail_password_set"`
	Results         []ProbeResult `json:"results"`
	Events          []Event       `json:"events"`
}

type targetState struct {
	healthy         bool
	consecutiveFail int
	consecutiveOK   int
	lastAlert       time.Time
}

// Engine结构体
type Engine struct {
	store  *Store        // Store指针类型
	mailer *Mailer       // Mailer指针类型
	reload chan struct{} // 元素类型为struct{}的通道

	mu        sync.RWMutex            // 读写锁
	results   map[string]ProbeResult  // map类型，key是string类型，value是ProbeResult值类型
	states    map[string]*targetState // map类型，key是string类型，value是targetState指针类型
	events    []Event                 // Event切片类型
	lastRound time.Time               // time.Time类型

	logMu  sync.Mutex // 互斥锁（普通排他锁）
	logDir string
}

// 构造器，入参是Store、Mailer指针及logDir字符串，返回值是Engine类型指针
func NewEngine(s *Store, m *Mailer, logDir string) *Engine {
	return &Engine{
		store:  s,
		mailer: m,
		// 带缓冲通道，缓冲大小为1，用于接收配置重载信号
		reload: make(chan struct{}, 1),
		// map类型，key是string类型，value是ProbeResult类型，容量按配置中的目标数量预分配；后续新增目标由 map 自动扩容。
		results: make(map[string]ProbeResult),
		// map类型，key是string类型，value是targetState指针类型
		states: make(map[string]*targetState),
		// Event切片类型，长度为0，预分配容量200，用于存放事件日志
		events: make([]Event, 0, 200),
		logDir: logDir,
	}
}

// Engine结构体的Start方法，入参是上下文类型，无返回值
// 会新开goroutine执行主循环loop，Start本身不阻塞，立即返回
func (e *Engine) Start(ctx context.Context) {
	go e.loop(ctx)
}

// Engine指针接收者方法，发送配置重载信号；无入参、无返回值
func (e *Engine) Reload() {
	select {
	case e.reload <- struct{}{}: // 往reload通道发送信号，通知调度循环重载配置
	default: // 通道已经有未消费信号，不阻塞，直接放弃本次发送
	}
}

// loop 探测引擎主循环。每完成一轮探测后等待间隔，
// 可被ctx关闭信号退出，或被reload信号触发配置重载，立刻开始下一轮探测。
func (e *Engine) loop(ctx context.Context) {
	for {
		// 提前检查上下文是否已经取消，如果已经取消，直接退出当前函数，不再往下执行业务逻辑
		// `Err()` 是 Context 接口自带的方法，如果 ctx 已经被取消（收到关闭信号、超时），返回非 nil 错误；ctx 正常，返回 nil
		if ctx.Err() != nil {
			return
		}
		// e 为 Engine 实例，e.store 是它内部的 Store 类型成员实例；调用 Store 的 Get 方法，获取当前生效配置
		cfg := e.store.Get()

		// cfg 是配置实例，cfg.Alert.IntervalSec 为int类型秒数；转为time.Duration再乘以time.Second，得到时间间隔
		// `time.Duration(...)`：强制类型转换，把 int 转成 `time.Duration`（Go 的时间长度类型，底层是 int64，单位纳秒）
		interval := time.Duration(cfg.Alert.IntervalSec) * time.Second
		// 如果时间间隔小于1秒，强制设置为1秒，防止探测频率过高
		if interval < time.Second {
			interval = time.Second
		}
		// 调用runRound方法进行一轮探测，入参为上下文、配置实例，无返回值
		e.runRound(ctx, cfg)

		ticker := time.NewTicker(interval)
		select {
		case <-ctx.Done():
			ticker.Stop()
			return
		case <-e.reload:
			ticker.Stop()
		case <-ticker.C:
			ticker.Stop()
		}
	}
}

// Engine结构体的方法，入参是上下文和配置实例
func (e *Engine) runRound(ctx context.Context, cfg Config) {
	// 上下文检测是否有效，无效直接返回
	if ctx.Err() != nil {
		return
	}
	var targets []Target // Target类型切片，元素类型是Target
	// 对配置实例中Targets进行遍历，对Enabled开关为true的，将其加入到新的切片中
	for _, t := range cfg.Targets {
		if t.Enabled {
			targets = append(targets, t)
		}
	}
	// 如果新切片长度为0，修改Engine实例中的lastRound值为当前时间
	if len(targets) == 0 {
		e.mu.Lock()
		e.lastRound = time.Now()
		e.mu.Unlock()
		return
	}
	// 创建带缓冲通道，通道内元素类型为 ProbeResult
	ch := make(chan ProbeResult, len(targets))

	// `sync` 里的**等待组结构体**，用来**等待一组 goroutine 全部执行完成**，主协程阻塞等待所有子协程结束
	var wg sync.WaitGroup // 等待组结构体，用于等待一组goroutine全部执行完毕，主协程阻塞等待所有子协程结束

	// 遍历所有探测目标，启动goroutine执行单次探测
	for _, t := range targets {
		wg.Add(1)           //在启动 goroutine 之前执行，新增1个任务计数器。Add函数中传入数字必须和要启动的 goroutine 数量严格匹配。这里每进for循环一次就会添加一个计数器
		go func(t Target) { // 循环变量t作为参数传入，避免循环变量捕获bug
			defer wg.Done()
			ch <- ProbeOne(ctx, t) //往通道 `ch` 发送 ProbeResult 结构体值
		}(t)
	}
	wg.Wait() // 阻塞等待所有探测goroutine执行完成
	close(ch) // 全部写入完成后关闭通道，供后续range读取

	// 遍历通道中结果数据，调用apply方法更新探测状态
	for r := range ch {
		e.apply(cfg, r)
	}
	e.mu.Lock()
	// 记录最近一次轮询时间
	e.lastRound = time.Now()
	e.mu.Unlock()
}

// Engine结构体的指针接收者方法。apply 实现状态机：连续失败达到阈值才判异常；连续成功 2 次判恢复；
// 告警邮件受冷却时间抑制，且以异步方式发送，不阻塞探测轮次。
func (e *Engine) apply(cfg Config, r ProbeResult) {
	e.mu.Lock() //互斥锁加锁，保护共享变量 `e.states` 的并发读写
	// 根据本次探测结果里的目标 ID，去 Engine 的状态 map 中，查询这个目标之前保存的状态
	st := e.states[r.TargetID] // targetState 的指针类型
	// 当前目标还没有状态记录，初始化状态
	if st == nil {
		st = &targetState{healthy: true}
		e.states[r.TargetID] = st
	}
	// 记录本次探测更新前的健康状态，用于后续判断状态是否翻转。这里`st.healthy`是指针解引用，访问结构体里的 healthy 字段
	wasHealthy := st.healthy
	if r.OK { //本次探测成功，连续失败清零，连续成功计数 + 1
		st.consecutiveFail = 0
		st.consecutiveOK++
	} else { //本次探测失败，连续成功清零，连续失败计数 + 1
		st.consecutiveOK = 0
		st.consecutiveFail++
	}
	alertNow, recoverNow, canSend := false, false, false
	/*
		之前是健康的，现在连续失败达到告警阈值

		1. 把目标状态改成不健康 `st.healthy = false`
		2. 冷却时间 cooldown：防止短时间疯狂刷屏告警
		3. 判断距离上一次告警的时间是否超过冷却期：
		   - 超过：更新 `lastAlert`，标记 `canSend=true` → 外层可以发告警通知
		   - 没到冷却：就算状态翻转，也不发送告警
		4. `alertNow=true`：标记发生了告警翻转（用于上层逻辑）
	*/
	if wasHealthy && st.consecutiveFail >= cfg.Alert.FailureThreshold {
		st.healthy = false
		cooldown := time.Duration(cfg.Alert.CooldownMin) * time.Minute
		if time.Since(st.lastAlert) >= cooldown {
			st.lastAlert = time.Now()
			canSend = true
		}
		alertNow = true
	}

	/*
		之前是不健康的，现在连续成功达到 2 次

		- 状态置为健康 `st.healthy = true`
		- `recoverNow=true`：标记恢复，上层可以发恢复通知

		>
		> 这里写死阈值 2，和告警的阈值（配置里的 FailureThreshold）分开
	*/
	if !wasHealthy && st.consecutiveOK >= 2 {
		st.healthy = true
		recoverNow = true
	}
	// 保存这个目标最新一条探测结果。在状态计算全部完成、校验走完之后，再覆盖保存最新结果，
	// 保证 `e.results` 和 `e.states` 始终对齐
	e.results[r.TargetID] = r
	e.mu.Unlock() // 释放互斥锁，临界区结束，其他 goroutine 可以进入 apply

	// 进入告警流程
	if alertNow {
		msg := fmt.Sprintf("探测异常: %s (%s) %s", r.Name, r.Kind, r.Detail)
		e.record(Event{Level: "error", TargetID: r.TargetID, Message: msg})
		log.Printf("[异常] %s", msg)
		if canSend {
			// 匿名函数执行邮件发送
			go func() {
				if err := e.mailer.SendAlert(cfg, r); err != nil {
					e.record(Event{Level: "warn", Message: "告警邮件发送失败: " + err.Error()})
					log.Printf("告警邮件发送失败: %v", err)
				}
			}()
		}
	}
	if recoverNow {
		msg := fmt.Sprintf("探测恢复: %s (%s) 已连续 2 次成功", r.Name, r.Kind)
		e.record(Event{Level: "ok", TargetID: r.TargetID, Message: msg})
		log.Printf("[恢复] %s", msg)
		if cfg.Alert.NotifyRecovery {
			go func() {
				if err := e.mailer.SendRecovery(cfg, r); err != nil {
					e.record(Event{Level: "warn", Message: "恢复通知发送失败: " + err.Error()})
					log.Printf("恢复通知发送失败: %v", err)
				}
			}()
		}
	}
}

// Engine结构体的指针接收者方法，记录事件，入参是Event结构体实例（传入的 `ev` 是值拷贝（Event 是值传递））
func (e *Engine) record(ev Event) {
	ev.At = time.Now()              // 当前时间
	e.mu.Lock()                     //互斥锁加锁，保护共享变量 `e.events` 的并发读写
	e.events = append(e.events, ev) // 将传入事件日志追加到Engine实例的events对象中
	// 事件数量超过200条时，截断，只保留最新200条
	if len(e.events) > 200 {
		e.events = e.events[len(e.events)-200:]
	}
	e.mu.Unlock()

	e.logMu.Lock()         // 互斥锁加锁，保护日志文件写入流程，防止多协程并发打开、追加日志产生错乱
	defer e.logMu.Unlock() // 注册延迟解锁，函数退出时执行；保护后续目录创建、文件打开、日志写入全流程
	// 递归创建日志目录，权限0o755；目录已存在则不会报错
	if err := os.MkdirAll(e.logDir, 0o755); err != nil {
		log.Printf("事件日志目录创建失败: %v", err)
		return
	}
	// 拼接日志文件名：netprobe-日期.jsonl，按天分割日志
	name := filepath.Join(e.logDir, "netprobe-"+time.Now().Format("2006-01-02")+".jsonl")
	// 打开日志文件：不存在则创建，以追加、只写模式打开，文件权限0o644
	f, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("事件日志打开失败: %v", err)
		return
	}
	defer f.Close() // 注册延迟关闭文件句柄，函数退出时自动关闭文件，避免文件句柄泄漏
	// 将事件结构体序列化为json字节数组
	line, err := json.Marshal(ev)
	if err != nil {
		return
	}
	// 追加换行符，构成jsonl一行记录，写入文件
	if _, err := f.Write(append(line, '\n')); err != nil {
		log.Printf("事件日志写入失败: %v", err)
	}
}

// Engine指针接收者方法，汇总探测状态，返回Status结构体
func (e *Engine) Status() Status {
	cfg := e.store.Get() // 获取当前生效配置拷贝
	e.mu.RLock()         // 加读锁，保护并发读取results、events等共享数据
	defer e.mu.RUnlock() // 函数退出自动释放读锁

	// 初始化Status状态对象，预分配切片容量
	s := Status{
		LastRound:       e.lastRound,
		IntervalSec:     cfg.Alert.IntervalSec,
		MailEnabled:     cfg.SMTP.Enabled,
		MailPasswordSet: SMTPPasswordSet(),
		Results:         make([]ProbeResult, 0, len(cfg.Targets)),
		Events:          make([]Event, 0, 50),
	}

	// 遍历所有启用的探测目标，统计状态、填充探测结果
	for _, t := range cfg.Targets {
		if !t.Enabled {
			continue // 跳过已禁用的目标
		}
		s.Total++
		r, ok := e.results[t.ID]
		// 还没有探测结果，标记为待探测
		if !ok {
			s.Pending++
			s.Results = append(s.Results, ProbeResult{
				TargetID: t.ID, Name: t.Name, Kind: t.Kind,
				Checked: false, Detail: "等待首次探测",
			})
			continue
		}
		// 已有探测结果，追加到结果列表，并统计健康/异常/降级数量
		s.Results = append(s.Results, r)
		switch {
		case !r.OK:
			s.Unhealthy++
		case r.Degraded:
			s.Degraded++
		default:
			s.Healthy++
		}
	}
	// 倒序读取事件数组，取最近最多50条事件（最新的放前面）
	for i := len(e.events) - 1; i >= 0 && len(s.Events) < 50; i-- {
		s.Events = append(s.Events, e.events[i])
	}
	return s
}

func LocalDnsProbe(ctx context.Context, dns []string) map[string]bool {
	// 上下文检测是否有效，无效直接返回
	if ctx.Err() != nil {
		return nil
	}

	// 去重
	var dnss []string
	for _, s := range dns {
		if !slices.Contains(dnss, s) {
			dnss = append(dnss, s)
		}
	}
	// 创建带缓冲通道，通道内元素类型为ProbeResult
	ch := make(chan ProbeResult, len(dnss))

	// `sync` 里的**等待组结构体**，用来**等待一组 goroutine 全部执行完成**，主协程阻塞等待所有子协程结束
	var wg sync.WaitGroup // 等待组结构体，用于等待一组goroutine全部执行完毕，主协程阻塞等待所有子协程结束

	// 遍历所有探测目标，启动goroutine执行单次探测
	for _, t := range dnss {
		target := Target{
			ID:           "",
			Name:         t,
			Kind:         "dns",
			Host:         t,
			Port:         53,
			Domain:       "www.baidu.com",
			FallbackPort: 53,
			TimeoutMS:    3000,
			Enabled:      true,
		}
		wg.Add(1)             //在启动 goroutine 之前执行，新增1个任务计数器。Add函数中传入数字必须和要启动的 goroutine 数量严格匹配。这里每进for循环一次就会添加一个计数器
		go func(tar Target) { // 循环变量t作为参数传入，避免循环变量捕获bug
			defer wg.Done()
			ch <- ProbeOne(ctx, tar) //往通道 `ch` 发送 ProbeResult 结构体值
		}(target)
	}
	wg.Wait() // 阻塞等待所有探测goroutine执行完成
	close(ch) // 全部写入完成后关闭通道，供后续range读取

	// 遍历通道，将结果取出封装返回
	var probeRes = make(map[string]bool)
	for r := range ch {
		probeRes[r.Name] = r.OK
	}
	return probeRes
}
