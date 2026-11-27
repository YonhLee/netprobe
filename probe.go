package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"golang.org/x/net/icmp" // 标准库 `net` 没有 icmp 包，是扩展包 `x/net/icmp`，go.mod 项目要拉依赖
	"golang.org/x/net/ipv4"
)

// 探测结果结构体
type ProbeResult struct {
	TargetID  string    `json:"target_id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Checked   bool      `json:"checked"`
	OK        bool      `json:"ok"`
	Degraded  bool      `json:"degraded"`
	RTTMS     float64   `json:"rtt_ms"`
	Detail    string    `json:"detail"`
	CheckedAt time.Time `json:"checked_at"`
}

// ProbeOne 是单次探测的统一入口，保证任何分支都不会超出 timeout。返回值为ProbeResult类型
func ProbeOne(parent context.Context, t Target) ProbeResult {
	// 将传入Target实例中的超时时间转换为毫秒对应的time.Duration 类型
	timeout := time.Duration(t.TimeoutMS) * time.Millisecond
	// 如果timeout小于等于0，将timeout设置为2秒
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	// 创建带超时的子上下文，继承父上下文parent，超时时间为timeout，并会计算此ctx的deadline，值是time.Now() + timeout
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel() // 函数退出时释放上下文资源，避免泄漏

	start := time.Now()                      // 记录当前时间为开始时间
	ok, degraded, detail := false, false, "" // 初始化结果状态变量：是否正常、是否降级、详情信息
	// switch case分支，根据探测目标类型，走不同探测逻辑（TCP / ICMP ping等）
	switch t.Kind {
	case "icmp":
		// ICMP探测
		ok, degraded, detail = doICMP(ctx, t, timeout)
	case "tcp":
		// TCP探测
		ok, detail = doTCP(ctx, t)
	case "dns":
		// DNS探测
		ok, detail = doDNS(ctx, t)
	default:
		detail = "未知探测类型: " + t.Kind
	}

	/*  以下代码存在冗余，根据上面探测结果看，detail字段总会返回值，不会为空
	if detail == "" {
		if ok {
			detail = "正常"
		} else {
			detail = "探测失败"
		}
	}
	*/
	// 返回ProbeResult实例
	return ProbeResult{
		TargetID: t.ID, Name: t.Name, Kind: t.Kind,
		Checked: true, OK: ok, Degraded: degraded,
		RTTMS:     float64(time.Since(start).Microseconds()) / 1000.0,
		Detail:    detail,
		CheckedAt: time.Now(),
	}
}

// TCP连接测试
func doTCP(ctx context.Context, t Target) (bool, string) {
	// 把主机 + 端口拼接成 `host:port` 格式字符串
	addr := net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
	//`net.Dialer{}` 是拨号器，这里直接用空结构体，取地址调用方法。
	// `DialContext`：带上下文的 TCP 拨号，会受 ctx 的超时、取消控制
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return false, "TCP 连接失败: " + err.Error()
	}
	// 连接成功后立刻关闭，我们只做连通性探测，不需要收发业务数据
	defer conn.Close()
	return true, "TCP 连接建立成功"
}

// doDNS 使用指定 DNS 服务器解析域名，而非操作系统默认解析器。
// net.Resolver 的 Dial 回调会忽略系统下发的 address，固定连到配置的目标服务器。
func doDNS(ctx context.Context, t Target) (bool, string) {
	// 地址拼接
	server := net.JoinHostPort(t.Host, "53")
	// 标准库的 DNS 解析器结构体，用来自定义 DNS 解析行为。不使用系统默认 DNS，用指定的 DNS 服务器
	r := &net.Resolver{
		PreferGo: true,
		// Dial 是net.Resolver的自定义拨号回调函数
		// 这个回调由Resolver内部在需要建立DNS连接时自动调用
		// dialCtx：Resolver传入的上下文，源头是LookupHost的外层ctx，用来控制本次拨号超时/取消
		// network：Resolver原本想要使用的协议（我们这里弃用，硬编码udp）
		// address：Resolver原本想要连接的地址（我们这里弃用，硬编码指定DNS服务server）
		Dial: func(dialCtx context.Context, network, address string) (net.Conn, error) {
			// 使用Resolver传过来的dialCtx，以UDP协议拨号到我们指定的DNS服务器地址server
			// DialContext返回连接对象和错误，直接return交给Resolver，供它发送DNS报文
			return (&net.Dialer{}).DialContext(dialCtx, "udp", server)
		},
	}
	/*
		net.Resolver 的 Dial 成员是函数类型，签名要求返回 net.Conn, error。
		所以赋值的匿名函数必须 return 对应类型的返回值，供解析器建立DNS连接。
		这里的匿名函数是函数字面量，代表这个函数本身，是一个 “函数值”，存到变量 / 字段里，别人调用它的时候才执行。

		分层拆解总结：
		1. 这里匿名函数是“回调函数”：我们只定义函数逻辑，什么时候执行、dialCtx 由谁传，由 net.Resolver 控制
		2. 参数：
		   - `dialCtx`：Resolver 调用时传入，派生自外层 `LookupHost(ctx)`，外层 ctx 取消，这个 ctx 也会取消
		   - `network, address`：Resolver 本来计划要连的协议和地址，**本代码直接忽略，不使用**
		3. 函数内部行为：
		   - 新建空的 `net.Dialer{}`
		   - 调用 `DialContext`，绑定 `dialCtx`，固定协议 udp、固定目标为我们自己配置的 DNS 地址 `server`
		4. return：把拨号结果（连接 / 错误）返回给 Resolver，Resolver 拿到连接后去发 DNS 查询包

		一句话核心：劫持 Resolver 的底层连接，强制所有 DNS 查询走我们指定的 DNS 服务器，而不是 Resolver 默认的地址。
	*/

	// net.Resolver结构体LookupHost方法，A 记录解析，把域名翻译成 IP 列表
	ips, err := r.LookupHost(ctx, t.Domain)
	if err != nil {
		return false, "DNS 解析失败: " + err.Error()
	}
	if len(ips) == 0 {
		return false, "DNS 解析结果为空"
	}
	return true, "解析成功: " + ips[0]
}

// doICMP 使用非特权 udp4 ICMP socket。
// Windows 通常可直接创建；Linux 需要内核允许 ping_group_range 或具备 CAP_NET_RAW。
// 创建失败时按既定策略自动降级为 TCP 连通性探测，并在结果中明确标注 degraded。
func doICMP(ctx context.Context, t Target, timeout time.Duration) (bool, bool, string) {
	// 解析地址，解析失败直接返回fasle值及相关错误说明
	dst, err := net.ResolveIPAddr("ip4", t.Host)
	if err != nil {
		return false, false, "地址解析失败: " + err.Error()
	}

	/*
		1. `icmp.ListenPacket(network, addr string)`
		- 第一个参数 `udp4`：**UDP 封装的 IPv4 ICMP**（俗称 “datagram ping”）
		  - 对比：`ip4` 是原生 ICMP，Linux 需要 root 权限、Windows 需要管理员；
		  - `udp4` 模式：普通权限就能跑，Windows/macOS/Linux 都支持，是 Go 做 ping 最常用的方案。
		- 第二个参数 `0.0.0.0`：在本机所有网卡上监听。

		2. 返回值
		- `c *icmp.PacketConn`：读写 ICMP 报文的连接对象，可以用来 `WriteTo` 发 ping 包、`ReadFrom` 收应答
		- `err error`：监听失败错误（端口被占用、权限不足等）
	*/

	// 原先采集udp4协议的ICMP报文（ping用，UDP封装ICMP，适配跨平台，不需要root），但测试发现会报socket错误：
	// socket: The requested protocol has not been configured into the system, or no implementation for it exists.
	// 现在直接使用ICMP协议封包进行测试
	c, err := icmp.ListenPacket("ip4:icmp", "0.0.0.0")
	if err != nil {
		// 当出现失败，改用TCP探测
		fallback := Target{ID: t.ID, Name: t.Name, Kind: "tcp", Host: t.Host, Port: t.FallbackPort}
		ok, detail := doTCP(ctx, fallback)
		// TCP探测成功
		if ok {
			return true, true, "ICMP 不可用（" + err.Error() + "），已降级为 TCP 端口探测: " + detail
		}
		// ICMP探测失败，TCP探测亦失败
		return false, true, "ICMP 不可用且 TCP 降级探测失败: " + detail
	}
	defer c.Close() // 函数退出时关闭ICMP监听

	// 获取ctx的截止时间；如果ctx设置了截止时间，给连接设置相同截止时间，否则使用timeout计算截止时间
	if deadline, ok := ctx.Deadline(); ok {
		c.SetDeadline(deadline) // 给网络连接（`PacketConn` / `net.Conn`）设置 IO 读写截止时间，到点之后读写操作直接超时返回错误
	} else {
		c.SetDeadline(time.Now().Add(timeout)) //`time.Now()` 获取**当前时刻**，`Add(timeout)` 在这个时刻基础上，加上一段时长，得到一个**未来的绝对时间点（time.Time）**
	}
	/*ctx在定义时设置了超时间，但执行到if deadline, ok := ctx.Deadline()时超时间时间是不是消耗了一些时间？
		是的，**会消耗一部分时间**，这个点很关键，我们拆开讲：

		1. `ctx, cancel := context.WithTimeout(parent, timeout)`
		这里传入的 `timeout` 是**时长**，Go 内部立刻算出一个绝对截止时刻：`deadline = time.Now() + timeout`，这个**截止时刻是固定写死在 ctx 里的，不会重新计算**。
		2. 从创建 ctx，到后面执行 `ctx.Deadline()` 这中间，代码还要跑：
		变量赋值、进入 switch、走到这行 if，中间已经过去了一小段时间（比如几毫秒）。
		所以：

		>
		> 拿到的 `deadline` 还是当初创建 ctx 时算出来的那个时间点，**剩余可用时间 = 截止时刻 - 当前时刻，已经变少了**。

		举个例子：

		```
		// 现在 10:00:00.000
		ctx, cancel := context.WithTimeout(parent, 2*time.Second)
		// ctx内部截止时间：10:00:02.000

		// 中间跑了一堆代码，耗时 0.3s，现在时间 10:00:00.300
		if deadline, ok := ctx.Deadline(); ok {
		    c.SetDeadline(deadline) // 设置的截止依然是 10:00:02.000
		}
		```

		留给网络 IO 的时间只剩下 1.7s，而不是最开始的 2s。

		✅ 但这**恰恰是正确的、符合预期的**：
		整个探测流程（包含前面准备代码 + 网络收发）共享同一个 ctx 的总超时，前面准备环节花掉的时间，要从总超时里面扣掉，不会单独
		给网络 IO 再完整 2 秒。

		上面代码逻辑中有可能消耗时间的是：
		net.ResolveIPAddr("ip4", t.Host)（105 行）——包级函数，签名不带 ctx，内部用 context.Background()，不受本 ctx 超时约束。默认配置是 IP 字面量（如 223.5.5.5），几乎瞬时；但界面允许填域名，此时走系统 DNS，慢解析可能耗掉数秒。
	    icmp.ListenPacket("udp4", "0.0.0.0")（121 行）——建 socket，通常很快，但有调度延迟的可能。
	*/

	seq := int(time.Now().UnixNano() & 0xffff) // 取当前纳秒时间低16位，作为ICMP报文序列号（0~65535）
	// 构造ICMP Echo请求报文，`icmp.Message`是ICMP 报文结构体
	msg := icmp.Message{
		Type: ipv4.ICMPTypeEcho, //ICMP Echo 请求（ping 请求）
		Code: 0,
		Body: &icmp.Echo{
			ID:   os.Getpid() & 0xffff,
			Seq:  seq,
			Data: []byte("netprobe-ping"),
		},
	}
	/*
		icmp.Message 的 Body 字段是 MessageBody 接口类型。MessageBody 接口要求类型拥有 `Len(proto int) int` 和 `Marshal(proto int) ([]byte, error)` 这两个方法。
		这两个方法是**指针接收者**，绑定在 `*icmp.Echo` 上，所以是 `*icmp.Echo` 实现了 MessageBody。
		因此给 Body 赋值时，必须传 `&icmp.Echo{...}`（指针），不能直接传 `icmp.Echo{...}`（值）。

		`icmp.MessageBody` 是一个接口，`*icmp.Echo` 实现了这个接口，所以可以赋值。
		1. `icmp.Echo{...}`：先创建一个 `icmp.Echo` 结构体**实例（值）
		2. 前面的 `&`：对这个结构体字面量取地址 → 结果是 **`*icmp.Echo` 指针

		- `ID: os.Getpid() & 0xffff`
				`os.Getpid()` 获取当前进程号（int）；`& 0xffff` 保留低 16 位。
		ICMP Echo 的 ID 是 16 位，用来区分不同进程的 ping 包，避免和别的 ping 程序回包混淆。
		- `Seq: seq`：刚才生成的 16 位序列号，用来区分**同一个进程里连续发的多个 ping 请求**，配对请求和响应。
		- `Data`：ping 携带的自定义数据，回包会原样带回这一段内容。

		> 配对逻辑：回包的 ID + Seq 和发出的一致，就说明是本次 ping 对应的应答。
	*/

	// 调用icmp.Message结构体的Marshal方法将ICMP报文序列化为二进制字节
	wb, err := msg.Marshal(nil)
	if err != nil {
		return false, false, "构造 ICMP 报文失败: " + err.Error()
	}
	// 发送ICMP echo请求报文到目标IP。其中&net.IPAddr{IP: dst.IP}是构造IP端点地址指针，供ICMP发包使用
	if _, err := c.WriteTo(wb, &net.IPAddr{IP: dst.IP}); err != nil {
		return false, false, "发送 ICMP 报文失败: " + err.Error()
	}
	// 分配1500字节的接收缓冲区切片，用于存放读到的ICMP报文
	rb := make([]byte, 1500)
	//`ReadFrom` 是 `PacketConn` 的方法，阻塞等待接收报文。返回值 `n int`：真正读到的字节数量（报文实际长度）
	n, _, err := c.ReadFrom(rb)
	if err != nil {
		return false, false, "接收 ICMP 响应失败: " + err.Error()
	}
	// 把收到的二进制ICMP报文解析为Message结构体
	rm, err := icmp.ParseMessage(ipv4.ICMPTypeEchoReply.Protocol(), rb[:n])
	if err != nil {
		return false, false, "解析 ICMP 响应失败: " + err.Error()
	}
	// 校验报文类型，必须是Echo应答包
	if rm.Type != ipv4.ICMPTypeEchoReply {
		return false, false, fmt.Sprintf("收到非 EchoReply 报文: %v", rm.Type)
	}
	return true, false, "ICMP 可达"
}
