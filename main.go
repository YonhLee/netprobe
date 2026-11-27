package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

const version = "1.0.0"

func main() {
	// flag.String 返回 *string（指针），第二个参数是默认值，第三个是帮助说明。
	// 这里只是"登记旋钮"，还没读命令行。
	configPath := flag.String("config", "config.json", "配置文件路径（不存在时自动生成内置默认配置）")
	listen := flag.String("listen", "", "覆盖监听地址，例如 127.0.0.1:8080 或 0.0.0.0:8080")
	logDirFlag := flag.String("logdir", "logs", "事件日志目录（相对路径基于配置文件所在目录）")
	showVersion := flag.Bool("version", false, "输出版本号后退出")
	withWebView := flag.Bool("webview", true, "启动内置WebView2桌面面板（仅Windows）")

	flag.Parse() // 关键：调用后才解析参数，必须在所有定义之后
	// 返回指针而不是值。因为 `flag.Parse()` 要在**定义之后**才能把命令行值写进去。如果直接返回值，`Parse` 时那份值已经拷贝走了、改不到。
	// 返回指针，`Parse` 就能通过这个指针回头改写变量

	// 指针解引用才拿到 bool 值
	if *showVersion {
		fmt.Println("netprobe", version)
		return
	}

	// 加载默认配置，如果未指定，则使用默认配置config.json，默认值 `"config.json"` 是**相对路径**
	// 不管是默认值、还是命令行传参，`flag` 本身**不区分相对 / 绝对路径**，只是原样把字符串给到你；路径解析是后面读取的逻辑
	store, err := LoadStore(*configPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}

	// Store结构体的Get方法，返回Config结构体的副本
	cfg := store.Get()

	// 取出监听地址，如果在程序启动时有指定地址，则使用指定的地址，而非配置中的地址
	addr := cfg.ListenAddr
	if *listen != "" {
		addr = *listen
	}

	// 日志记录路径，如果给的是相对路径，不是基于启动目录，而是基于配置文件所在目录拼接
	// 如果不指定logDirFlag，是不是意味着会在config.json所在目录中创建logs目录，日志将放在logdir中
	logDir := *logDirFlag

	// 判断路径是不是绝对路径，如果不是，并根据配置文件所在路径进行拼接
	if !filepath.IsAbs(logDir) {
		logDir = filepath.Join(filepath.Dir(*configPath), logDir)
	}

	// 调用构造器创建mailer实例，注入store，用于后续读取告警SMTP配置、发送邮件
	mailer := NewMailer(store)
	// 调用构造器创建engine探测引擎实例，注入store、mailer、日志目录
	engine := NewEngine(store, mailer, logDir)

	// signal.NotifyContext：绑定操作系统信号和 context，收到指定信号时自动 cancel 这个 ctx，专门用于服务优雅关闭
	//入参是 根上下文、中断信号（对应操作：在终端按下 `Ctrl + C`）、终止信号
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()      // 函数退出时执行 stop，**解除信号劫持**，恢复系统默认信号处理
	engine.Start(ctx) // Start 引擎启动，接收取消上下文；新开协程执行主循环，函数不阻塞

	/*上下文作用：用来在协程之间传递「取消信号、超时、截止时间、请求元数据」，控制一套调用链的生命周期
	1.取消：上游发出取消，下游所有协程感知到 `ctx.Done()`，停止工作、退出循环、释放资源
	2.超时控制：`context.WithTimeout`，到时间自动取消
	3.截止时间：`context.WithDeadline`，指定一个固定时刻自动取消
	4.传递请求携带的值：`context.WithValue`，传 traceId、用户标识等
	*/

	// 设置变量srv，构造http.Server结构体实例，取地址赋值给srv，srv类型为*http.Server
	srv := &http.Server{
		Addr: addr, // 监听地址
		// HTTP 根处理器，`NewHandler` 内部一般是构造 `ServeMux`、注册各个路由；所有进来的请求都会交给这个 handler 分发
		Handler:           NewHandler(store, engine, mailer),
		ReadHeaderTimeout: 5 * time.Second, //读取请求头的超时时间
	}

	// 新开一个 goroutine，专门等待关闭信号；收到信号后，给 HTTP 服务最多 5 秒时间优雅关闭，超时就强制结束
	go func() {
		// 阻塞在这里，等待 ctx 取消（就是前面 `signal.NotifyContext` 捕获 Ctrl+C / SIGTERM）。
		// 没收到关闭信号时，这一行一直卡住，goroutine 内部的后面逻辑代码不执行，外面主协程、其他协程（比如引擎探测、http 服务）不受影响
		<-ctx.Done()
		// 当按下 Ctrl+C → ctx.Done () 就绪，这个协程才继续执行下面Shutdown的逻辑
		// 新建一个独立的上下文 `shutdownCtx`，专门给 `srv.Shutdown()` 使用，作用是限制优雅关闭，最多等待 5 秒，和外面接收信号的 `ctx` 是两套东西
		// 外层 `ctx`：负责接收 Ctrl+C / SIGTERM，触发 “开始关闭” 这个动作；`shutdownCtx`：负责控制 `Shutdown` 的等待时长，给正在处理的请求一个收尾期限，超时就不再等待。
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel() // shutdownCtx 用完之后释放资源

		// 执行Shutdown逻辑，执行http.Server的方法，接收者是 `*http.Server`，传入上下文类型参数
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("HTTP 服务关闭异常: %v", err)
		}
	}() // 末尾的 `()`作用：立刻调用这个匿名函数（闭包）

	// ========== 窗口控制台（Windows 走 WebView2，其他平台空实现）==========
	// 具体实现按 build tag 拆分：webview_windows.go / webview_other.go。
	// Windows：建窗并阻塞等用户关闭；Linux：空实现，不影响纯 HTTP 模式。
	if *withWebView {
		openWebView(addr, stop)
	}
	// ====================================================================

	// 遍历所有探测目标，统计启用状态为true的目标数量
	enabled := 0
	for _, t := range cfg.Targets {
		if t.Enabled {
			enabled++
		}
	}
	log.Printf("netprobe %s 启动，访问 http://%s", version, addr)
	log.Printf("配置文件: %s", *configPath)
	log.Printf("探测目标 %d 项 | 周期 %d 秒 | 失败阈值 %d 次 | 冷却 %d 分钟 | 恢复通知 %v",
		enabled, cfg.Alert.IntervalSec, cfg.Alert.FailureThreshold, cfg.Alert.CooldownMin, cfg.Alert.NotifyRecovery)
	if cfg.SMTP.Enabled {
		pwd := "未设置"
		if SMTPPasswordSet() {
			pwd = "已设置"
		}
		log.Printf("邮件告警已启用: %s:%d (%s) | 密码环境变量 %s: %s",
			cfg.SMTP.Host, cfg.SMTP.Port, cfg.SMTP.Security, smtpPasswordEnv, pwd)
	} else {
		log.Print("邮件告警未启用（请在 Web 界面「邮件设置」中启用）")
	}
	log.Printf("事件日志目录: %s", logDir)

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("HTTP 服务异常: %v", err)
	}
	log.Println("netprobe 已退出")
}
