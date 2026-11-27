package main

import (
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/smtp"
	"os"
	"strconv"
	"strings"
	"time"
)

// Mailer结构体，其中只有一个字段，即Store 的指针
type Mailer struct {
	store *Store
}

/*
&：取地址 → 拿到一个指针
* 有两种完全不同场景：
  1. 写在类型上（类型声明）：`*Store`，代表「Store 指针类型」
  2. 写在变量前面（解引用）：`*s`，代表顺着指针去拿它指向的值
*/

// 构造器，传入已经建好的 Store 实例指针
func NewMailer(s *Store) *Mailer {
	return &Mailer{store: s} // 创建 Mailer 实例，把传入的 s 赋值给内部的 store 字段，然后返回 Mailer实例 的指针
}

// Mailer结构体的指针接收者方法，发送告警邮件，入参是Config结构体实例和ProbeResult结构体实例，均为值传递
func (m *Mailer) SendAlert(cfg Config, r ProbeResult) error {
	if !cfg.SMTP.Enabled {
		return nil
	}
	body := fmt.Sprintf(
		"网络探测发现异常，请及时检查。\n\n"+
			"探测项：%s\n类型：%s\n目标地址：%s\n结果：%s\n降级状态：%s\n发生时间：%s\n",
		r.Name, r.Kind, targetAddress(r.TargetID, cfg), r.Detail,
		yesNo(r.Degraded), time.Now().Format("2006-01-02 15:04:05"),
	)
	return m.send(cfg, "网络探测异常："+r.Name, body)
}

// Mailer结构体的指针接收者方法，发送网络状态恢复正常邮件，入参是Config结构体实例和ProbeResult结构体实例，均为值传递
func (m *Mailer) SendRecovery(cfg Config, r ProbeResult) error {
	if !cfg.SMTP.Enabled {
		return nil
	}
	body := fmt.Sprintf(
		"网络探测项已恢复正常。\n\n"+
			"探测项：%s\n类型：%s\n目标地址：%s\n最近结果：%s\n恢复时间：%s\n",
		r.Name, r.Kind, targetAddress(r.TargetID, cfg), r.Detail,
		time.Now().Format("2006-01-02 15:04:05"),
	)
	return m.send(cfg, "网络探测恢复："+r.Name, body)
}

// SendTest 使用当前已保存配置发送一封测试邮件。
// 测试不要求 smtp.enabled=true，便于在正式启用前先验证连通性。
func (m *Mailer) SendTest() error {
	cfg := m.store.Get()
	cfg.SMTP.Enabled = true
	body := "这是一封来自网络探测程序的测试邮件。\n" +
		"若您收到此邮件，说明 SMTP 参数与网络连通正常。\n" +
		"发送时间：" + time.Now().Format("2006-01-02 15:04:05") + "\n"
	return m.send(cfg, "测试邮件", body)
}

// Mailer结构体的指针接收者方法，执行邮件发送行为，入参是Config结构体实例（值传递）、string类型的主题和内容
func (m *Mailer) send(cfg Config, subject, body string) error {
	if !cfg.SMTP.Enabled {
		return errors.New("邮件告警未启用")
	}
	if strings.TrimSpace(cfg.SMTP.Host) == "" {
		return errors.New("SMTP 主机未配置")
	}
	if strings.TrimSpace(cfg.SMTP.From) == "" {
		return errors.New("发件人未配置")
	}
	if len(cfg.SMTP.To) == 0 {
		return errors.New("收件人未配置")
	}
	// SMTP建立连接，返回smtp.Client结构体实例指针；连接失败则返回错误
	client, err := m.dial(cfg)
	// `err != nil`，直接 return，不会走到下面 `defer client.Close()`，不会空指针调用 Close
	if err != nil {
		return err
	}
	//登记延迟关闭：函数正常走完、或者中间 return 退出，都会自动调用 `client.Close()`，关闭 SMTP 会话和底层 TCP 连接，防止连接占用、句柄泄漏
	defer client.Close()

	// 用户名非空时才要求密码，匿名 SMTP 不需要环境变量。
	if cfg.SMTP.Username != "" {
		pass := os.Getenv(smtpPasswordEnv)
		if pass == "" {
			return fmt.Errorf("已配置 SMTP 用户名，但环境变量 %s 未设置", smtpPasswordEnv)
		}
		// 查询服务器 EHLO 广告的 AUTH 机制，自适应选择 PLAIN 或 LOGIN。
		// 必须先于 client.Auth 调用：Extension 内部触发 EHLO，Auth 依赖握手结果。
		ok, mechs := client.Extension("AUTH")
		if !ok {
			return errors.New("服务器不支持 AUTH 认证")
		}
		auth, err := chooseAuth(mechs, cfg.SMTP.Username, pass, cfg.SMTP.Host)
		if err != nil {
			return err
		}
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP 认证失败: %w", err)
		}
	}

	// 设置SMTP发件人地址（MAIL FROM命令）。注意：这一步只是通知服务器发件地址，还没有发送邮件正文。
	if err := client.Mail(cfg.SMTP.From); err != nil {
		return fmt.Errorf("发件人被拒绝: %w", err)
	}
	// 遍历所有收件人，执行SMTP RCPT TO命令。注意：这一步只是通知服务器收件人地址，还没有发送邮件正文。
	for _, to := range cfg.SMTP.To {
		to = strings.TrimSpace(to) // 去除收件人地址前后空白
		if to == "" {
			continue // 空地址跳过
		}
		if err := client.Rcpt(to); err != nil {
			return fmt.Errorf("收件人 %s 被拒绝: %w", to, err)
		}
	}
	// 调用DATA命令，获取邮件内容写入流
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("打开邮件数据通道失败: %w", err)
	}
	// 组装邮件原始报文并写入数据流
	if _, err := w.Write(buildMessage(cfg, subject, body)); err != nil {
		w.Close()
		return fmt.Errorf("写入邮件内容失败: %w", err)
	}
	// 关闭数据流，向服务端发送".\r\n"，正式提交邮件
	if err := w.Close(); err != nil {
		return fmt.Errorf("提交邮件失败: %w", err)
	}
	// 发送QUIT命令，正常结束SMTP会话
	return client.Quit()
}

// Mailer结构体的指针接收者方法，执行登录邮箱行为，入参是Config结构体实例（值传递），返回值smtp.Client是结构体实例的指针
func (m *Mailer) dial(cfg Config) (*smtp.Client, error) {
	// 地址拼接
	addr := net.JoinHostPort(cfg.SMTP.Host, strconv.Itoa(cfg.SMTP.Port))
	tlsCfg := &tls.Config{
		ServerName: cfg.SMTP.Host,
		// 仅在内网自签证书场景下由用户显式开启，默认保持证书校验。
		InsecureSkipVerify: cfg.SMTP.SkipVerify,
	}

	// 启用SSL登录
	if cfg.SMTP.Security == "ssl" {
		// 带超时的tls拨号，直接建立TLS加密连接
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 8 * time.Second}, "tcp", addr, tlsCfg)
		if err != nil {
			return nil, fmt.Errorf("SSL 连接 SMTP 失败: %w", err)
		}
		// 在已经建好的TLS连接上，构造smtp客户端
		c, err := smtp.NewClient(conn, cfg.SMTP.Host)
		if err != nil {
			// smtp客户端创建失败，手动关闭连接，防止句柄泄漏
			conn.Close()
			return nil, err
		}
		return c, nil
	}
	// 先建立明文TCP连接，超时8秒，再根据配置判断是否开启STARTTLS（一般587端口）
	conn, err := net.DialTimeout("tcp", addr, 8*time.Second)
	if err != nil {
		return nil, fmt.Errorf("连接 SMTP 失败: %w", err)
	}
	// 基于明文TCP连接创建SMTP客户端
	c, err := smtp.NewClient(conn, cfg.SMTP.Host)
	if err != nil {
		// smtp客户端创建失败，手动关闭连接，防止句柄泄漏
		conn.Close()
		return nil, err
	}
	// 根据配置判断若为STARTTLS模式：明文连接建立后，动态升级TLS加密
	if cfg.SMTP.Security == "starttls" {
		// 查询SMTP服务端是否支持STARTTLS扩展能力
		ok, _ := c.Extension("STARTTLS")
		if !ok {
			//不支持STARTTLS，释放TCP连接，防止句柄泄漏
			c.Close()
			return nil, errors.New("服务器不支持 STARTTLS")
		}
		// 执行STARTTLS握手，把明文连接升级为TLS加密
		if err := c.StartTLS(tlsCfg); err != nil {
			// STARTTLS握手失败，手动关闭连接，防止句柄泄漏
			c.Close()
			return nil, fmt.Errorf("STARTTLS 协商失败: %w", err)
		}
	}
	return c, nil
}

// plainAuth 实现 smtp.Auth，用于内网明文 SMTP 也需要认证的常见情形。
// 标准库 smtp.PlainAuth 会拒绝非 TLS 连接，这里不做该限制，仅用于受信任内网。
type plainAuth struct {
	username string
	password string
	host     string
}

func (a *plainAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	return "PLAIN", []byte("\x00" + a.username + "\x00" + a.password), nil
}

func (a *plainAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("SMTP 服务器返回了意外的认证质询")
	}
	return nil, nil
}

// loginAuth 实现 smtp.Auth，用于只支持 AUTH LOGIN 的服务器（如内网 Exchange）。
// LOGIN 是两轮质询：服务器先问 Username、再问 Password，客户端各回一次。
type loginAuth struct {
	username, password string
}

// Start 返回 LOGIN 机制名和 nil 响应。
// 第二个参数必须为 nil：标准库据此发出不带参数的 "AUTH LOGIN"，
// 若返回非空字节会被拼成 "AUTH LOGIN <xxx>"，部分服务器会直接拒绝。
func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	return "LOGIN", nil, nil
}

// Next 处理服务器的 334 质询。
// 标准库已把质询 base64 解码后传入（smtp.go 第 214 行），拿到的是 "Username:" / "Password:" 明文；
// 返回的字节也必须是明文，标准库随后会自动编码（第 233-235 行），不可重复 base64。
func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	q := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.Contains(q, "username"), strings.HasPrefix(q, "u:"):
		return []byte(a.username), nil
	case strings.Contains(q, "password"), strings.HasPrefix(q, "p:"):
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("意外的认证质询: %q", fromServer)
	}
}

// chooseAuth 按服务器 EHLO 广告的 AUTH 机制列表自适应选择认证方式：优先 PLAIN，其次 LOGIN。
// 用 strings.Fields 精确分词再匹配，避免把 CRAM-MD5 等机制误判成 PLAIN。
func chooseAuth(mechs, username, password, host string) (smtp.Auth, error) {
	supported := make(map[string]bool)
	for _, m := range strings.Fields(mechs) {
		supported[strings.ToUpper(m)] = true
	}
	switch {
	case supported["PLAIN"]:
		return &plainAuth{username: username, password: password, host: host}, nil
	case supported["LOGIN"]:
		return &loginAuth{username: username, password: password}, nil
	default:
		return nil, fmt.Errorf("服务器不支持 PLAIN 或 LOGIN 认证（广告: %q）", mechs)
	}
}

// 组装邮件原始报文，入参：配置(值拷贝)、主题、正文，返回邮件报文字节数组
func buildMessage(cfg Config, subject, body string) []byte {
	// 邮件主题前缀
	prefix := strings.TrimSpace(cfg.SMTP.SubjectPrefix)
	// 邮件主题前缀和传入的主题进行拼接
	if prefix != "" {
		subject = prefix + " " + subject
	}

	var b strings.Builder                            // 声明字符串构建器，用来高效拼接字符串，减少内存拷贝。专门用来**高效拼接字符串**的类型，底层是字节缓冲，适合循环多次写入
	b.WriteString("From: " + cfg.SMTP.From + "\r\n") // 向strings.Builder缓冲内追加字符串。邮件报文必须用 `\r\n` 换行，不能只用 `\n`，这是 SMTP 协议规范
	b.WriteString("To: " + strings.Join(cfg.SMTP.To, ", ") + "\r\n")
	b.WriteString("Subject: " + mime.BEncoding.Encode("UTF-8", subject) + "\r\n")
	b.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("Content-Transfer-Encoding: base64\r\n")
	b.WriteString("\r\n") // 空行分隔邮件头部与正文，协议强制要求

	// 将正文换行转为 \r\n，再做base64编码
	encoded := base64.StdEncoding.EncodeToString([]byte(strings.ReplaceAll(body, "\n", "\r\n")))
	// base64邮件规范：每行最多76字符，循环切割换行
	for len(encoded) > 76 {
		b.WriteString(encoded[:76])
		b.WriteString("\r\n")
		encoded = encoded[76:]
	}
	// 写入剩下不足76的部分
	b.WriteString(encoded)
	b.WriteString("\r\n")     // 给 base64 正文末尾补一个换行，符合报文格式
	return []byte(b.String()) // 拼成完整报文，转成 `[]byte` 返回，供给前面 `w.Write()` 发送给 SMTP 服务端
}

// 根据目标ID，在配置Targets列表中查找对应目标，组装显示地址
func targetAddress(id string, cfg Config) string {
	for _, t := range cfg.Targets {
		if t.ID != id {
			continue // 当前遍历的目标ID和待查找ID不一致，跳过，继续下一轮循环
		}
		switch t.Kind {
		// tcp类型：主机+端口拼接成 host:port
		case "tcp":
			return net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
		// dns类型：返回格式化文本，用于日志/告警展示
		case "dns":
			return t.Host + "（解析 " + t.Domain + "）"
		// icmp等其他类型，直接返回主机地址
		default:
			return t.Host
		}
	}
	return "-" // 找不到对应ID，返回占位符"-"
}

// 布尔值转中文“是/否”，用于日志、告警展示
func yesNo(v bool) string {
	if v {
		return "是"
	}
	return "否"
}
