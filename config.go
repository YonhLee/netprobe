package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// smtpPasswordEnv 是 SMTP 密码的唯一来源。密码不写入配置文件，也不通过 Web 接口回传。
const smtpPasswordEnv = "NETPROBE_SMTP_PASS"

// Target 描述一条探测项。
//   - kind=icmp：Host 为 IP 或域名，FallbackPort 为 ICMP 不可用时降级使用的 TCP 端口
//   - kind=tcp ：Host + Port
//   - kind=dns ：Host 为 DNS 服务器地址，Domain 为待解析域名
type Target struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Host         string `json:"host"`
	Port         int    `json:"port,omitempty"`
	Domain       string `json:"domain,omitempty"`
	FallbackPort int    `json:"fallback_port,omitempty"`
	TimeoutMS    int    `json:"timeout_ms,omitempty"`
	Enabled      bool   `json:"enabled"`
}

type AlertPolicy struct {
	IntervalSec      int  `json:"interval_sec"`
	FailureThreshold int  `json:"failure_threshold"`
	CooldownMin      int  `json:"cooldown_min"`
	NotifyRecovery   bool `json:"notify_recovery"`
}

type SMTPConfig struct {
	Enabled       bool     `json:"enabled"`
	Host          string   `json:"host"`
	Port          int      `json:"port"`
	Security      string   `json:"security"` // none | starttls | ssl
	SkipVerify    bool     `json:"skip_verify"`
	Username      string   `json:"username"`
	From          string   `json:"from"`
	To            []string `json:"to"`
	SubjectPrefix string   `json:"subject_prefix"`
}

type Config struct {
	ListenAddr string      `json:"listen_addr"`
	Targets    []Target    `json:"targets"`
	Alert      AlertPolicy `json:"alert"`
	SMTP       SMTPConfig  `json:"smtp"`
}

// DefaultConfig 返回内置默认配置。
// 内置地址均为公共泛化地址，不含任何客户、项目或厂商标识；
// 内网网关与业务地址请在 Web 界面中自行增补。
func DefaultConfig() Config {
	return Config{
		ListenAddr: "127.0.0.1:8080",
		Targets: []Target{
			{ID: "icmp-public-a", Name: "公共解析节点 A", Kind: "icmp", Host: "223.5.5.5", FallbackPort: 53, TimeoutMS: 1500, Enabled: true},
			{ID: "icmp-public-b", Name: "公共解析节点 B", Kind: "icmp", Host: "119.29.29.29", FallbackPort: 53, TimeoutMS: 1500, Enabled: true},
			{ID: "tcp-dns", Name: "DNS 服务端口", Kind: "tcp", Host: "223.5.5.5", Port: 53, TimeoutMS: 1500, Enabled: true},
			{ID: "tcp-https", Name: "HTTPS 端口", Kind: "tcp", Host: "example.com", Port: 443, TimeoutMS: 2000, Enabled: true},
			{ID: "dns-lookup", Name: "域名解析", Kind: "dns", Host: "223.5.5.5", Domain: "example.com", TimeoutMS: 2000, Enabled: true},
		},
		Alert: AlertPolicy{
			IntervalSec: 30, FailureThreshold: 3, CooldownMin: 10, NotifyRecovery: true,
		},
		SMTP: SMTPConfig{
			Enabled: false, Host: "", Port: 25, Security: "none", SkipVerify: false,
			Username: "", From: "", To: []string{}, SubjectPrefix: "[网络探测]",
		},
	}
}

// ValidateConfig 在保存与加载时统一校验，避免 Web 界面写入非法配置导致后台崩溃。
func ValidateConfig(c Config) error {
	// **去掉字符串首尾的空白字符**（中间空白不动）。空白包含：空格、制表符 `\t`、换行 `\n`、回车 `\r`、垂直制表符等
	if strings.TrimSpace(c.ListenAddr) == "" {
		return errors.New("监听地址不能为空")
	}
	// c为传入的Config结构体类型的值传递，即调用时会传入加载的config配置，其中Config为复合结构体，此处在取嵌套结构体中IntervalSec值
	if c.Alert.IntervalSec < 5 {
		return errors.New("探测周期不得小于 5 秒")
	}
	if c.Alert.FailureThreshold < 1 {
		return errors.New("失败阈值不得小于 1")
	}
	if c.Alert.CooldownMin < 0 {
		return errors.New("告警冷却时间不得为负数")
	}
	// 执行map初化，其中中key是string类型，value是bool类型
	seen := make(map[string]bool)

	// 通过 for range 遍历 Targets，逐条校验目标配置，不符合规则则返回错误
	for i, t := range c.Targets {
		if strings.TrimSpace(t.ID) == "" {
			return fmt.Errorf("第 %d 条目标缺少 ID", i+1)
		}
		if seen[t.ID] {
			return fmt.Errorf("目标 ID 重复: %s", t.ID)
		}
		seen[t.ID] = true
		if strings.TrimSpace(t.Host) == "" {
			return fmt.Errorf("目标 %s 缺少地址", t.ID)
		}
		switch t.Kind {
		case "icmp":
			if t.FallbackPort <= 0 || t.FallbackPort > 65535 {
				return fmt.Errorf("目标 %s 的降级端口不合法", t.ID)
			}
		case "tcp":
			if t.Port <= 0 || t.Port > 65535 {
				return fmt.Errorf("目标 %s 的端口不合法", t.ID)
			}
		case "dns":
			if strings.TrimSpace(t.Domain) == "" {
				return fmt.Errorf("目标 %s 缺少待解析域名", t.ID)
			}
		default:
			return fmt.Errorf("目标 %s 的类型不合法: %s", t.ID, t.Kind)
		}
	}
	if c.SMTP.Enabled {
		if strings.TrimSpace(c.SMTP.Host) == "" {
			return errors.New("已启用邮件告警，SMTP 主机不能为空")
		}
		if c.SMTP.Port <= 0 || c.SMTP.Port > 65535 {
			return errors.New("SMTP 端口不合法")
		}
		switch c.SMTP.Security {
		case "none", "starttls", "ssl":
		default:
			return errors.New("SMTP 加密方式须为 none / starttls / ssl")
		}
		if strings.TrimSpace(c.SMTP.From) == "" {
			return errors.New("发件人不能为空")
		}
		if len(c.SMTP.To) == 0 {
			return errors.New("收件人列表不能为空")
		}
	}
	return nil
}

// applyDefaults 补齐旧版本配置文件中缺失的字段。
// 注意：CooldownMin=0 与 NotifyRecovery=false 都是合法值，不做自动填充。
func applyDefaults(c *Config) {
	d := DefaultConfig()
	if strings.TrimSpace(c.ListenAddr) == "" {
		c.ListenAddr = d.ListenAddr
	}
	if c.Alert.IntervalSec == 0 {
		c.Alert.IntervalSec = d.Alert.IntervalSec
	}
	if c.Alert.FailureThreshold == 0 {
		c.Alert.FailureThreshold = d.Alert.FailureThreshold
	}
	if c.SMTP.Port == 0 {
		c.SMTP.Port = d.SMTP.Port
	}
	if c.SMTP.Security == "" {
		c.SMTP.Security = d.SMTP.Security
	}
	if c.SMTP.SubjectPrefix == "" {
		c.SMTP.SubjectPrefix = d.SMTP.SubjectPrefix
	}
	if c.SMTP.To == nil {
		c.SMTP.To = []string{}
	}
	for i := range c.Targets {
		if c.Targets[i].TimeoutMS <= 0 {
			c.Targets[i].TimeoutMS = 2000
		}
		if c.Targets[i].Kind == "icmp" && c.Targets[i].FallbackPort <= 0 {
			c.Targets[i].FallbackPort = 53
		}
	}
}

func cloneConfig(c Config) Config {
	// Go 里结构体是值拷贝，先把整个 `c` 完整复制一份到 `out`
	out := c
	// **切片是引用类型**，结构体里的 `Targets []Target`、`SMTP.To []string` (切片类型)拷贝之后，新旧两个结构体（out、c）的切片底层数组指向同一块内存
	// 如果直接返回这个副本，外部拿到后修改 `cfg.Targets[0]`，会把 Store 内部的 `s.cfg` 也改掉（并发数据竞争）
	// 新建一个空切片，把 `c.Targets` 所有元素复制进去，**生成新的底层数组**。现在 `out.Targets` 和原来 `c.Targets` 底层数组分离，互不影响
	out.Targets = append([]Target(nil), c.Targets...)
	// 同理，把字符串切片也深度复制一份
	out.SMTP.To = append([]string(nil), c.SMTP.To...)
	// 返回的是一份**独立副本**：外部修改返回的 Config 里面的 Targets、SMTP.To，不会改动 Store 内部保存的配置
	return out
}

// Store 负责配置的并发安全读写与落盘。
type Store struct {
	mu   sync.RWMutex
	path string
	cfg  Config
}

// 传入参数配置路径是指针
func LoadStore(path string) (*Store, error) {
	s := &Store{path: path} // `s` 是**指针变量**，里面存的是结构体的地址
	// 1. 新建一个 `Store` 对象，它内部 `path` 字段 = 外部变量 `path` 的值 ；2. 拿到这个对象的地址，交给 s

	// 读取给定路径的配置，若报文件不存在，则生成默认配置
	data, err := os.ReadFile(path)
	// errors.Is判断 `err` 错误链里，是否包含目标 `os.ErrNotExist` 哨兵错误
	if errors.Is(err, os.ErrNotExist) {
		// 生成默认配置
		cfg := DefaultConfig()
		// 配置校验
		if err := ValidateConfig(cfg); err != nil {
			return nil, err
		}
		// 将生成的默认配置写入
		if err := s.writeFile(cfg); err != nil {
			return nil, fmt.Errorf("生成默认配置失败: %w", err)
		}
		// 将默认配置赋值给 Store 实例 s 的 cfg 字段
		s.cfg = cfg
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取配置失败: %w", err)
	}
	// 定义局部变量cfg，类型是Config结构体
	var cfg Config
	// 将JSON字节数据反序列化，填充到cfg结构体中
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}
	// 补齐缺失的必填字段
	applyDefaults(&cfg)
	// 配置校验
	if err := ValidateConfig(cfg); err != nil {
		return nil, fmt.Errorf("配置校验失败: %w", err)
	}
	// 将加载的配置赋值给 Store 实例 s 的 cfg 字段
	s.cfg = cfg
	return s, nil
}

func (s *Store) Get() Config {
	// 通过加读锁读出，防止外部篡改内部cfg
	s.mu.RLock()
	// 解锁，会在最后执行
	defer s.mu.RUnlock()
	return cloneConfig(s.cfg) // 返回的是一份**独立副本**：外部修改返回的 Config 里面的 Targets、SMTP.To，不会改动 Store 内部保存的配置

	/*
		1. `s.mu.RLock()` → 加读锁
		2. 计算 `cloneConfig(s.cfg)`，拿到要返回的 Config 副本
		3. **把这个结果赋值给函数返回变量**
		4. 触发 defer：执行 `s.mu.RUnlock()`，解锁
		5. 函数退出，把返回值交给外面调用者
	*/
}

// Store结构体指针接收者方法，更新并持久化配置，入参为Config结构体（值拷贝）
func (s *Store) Update(cfg Config) error {
	// 对传入配置进行校验
	if err := ValidateConfig(cfg); err != nil {
		return err
	}

	s.mu.Lock()         // 加互斥写锁，独占访问，阻止其他读锁、写锁进入临界区
	defer s.mu.Unlock() // 函数退出前解锁，释放资源
	// 将配置写入磁盘文件持久化
	if err := s.writeFile(cfg); err != nil {
		return fmt.Errorf("保存配置失败: %w", err)
	}

	// 更新当前配置：深拷贝配置，更新Store内部生效配置
	s.cfg = cloneConfig(cfg)
	return nil
}

// writeFile 采用临时文件 + 重命名，避免写入中途被读取到半截 JSON。
func (s *Store) writeFile(cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// 判断环境变量中是否配置了SMTP密码，有配置返回true，无配置返回false
func SMTPPasswordSet() bool {
	return os.Getenv(smtpPasswordEnv) != ""
}
