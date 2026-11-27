//go:build windows

package main

import (
	"log"
	"net"
	"runtime"
	"time"

	"github.com/jchv/go-webview2"
)

// openWebView 在 Windows 上启动一个内嵌 WebView2 的窗口控制台，加载本地 HTTP 服务地址。
// 该函数只在 Windows 编译（见文件头 //go:build windows），Linux 版本见 webview_other.go。
// 执行流程：锁定 UI 线程 → 等待服务端就绪 → 建窗 → 导航 → 阻塞跑消息循环 → 窗口关闭后回调 onClosed。
func openWebView(addr string, onClosed func()) {
	go func() {
		// 必须先锁定当前 goroutine 到固定的 OS 线程，再调用 webview2.New。
		// 原因：WebView2 的窗口创建与消息循环（Run 内部的 GetMessageW）必须在同一 OS 线程，
		// 否则窗口过程与消息循环分属两线程，会出现窗口无响应、Dispatch 回调丢失。
		// Go 的 goroutine 会被调度器在不同 OS 线程间迁移，LockOSThread 杜绝这种迁移。
		runtime.LockOSThread()

		// 等待 HTTP 服务就绪后再导航，避免窗口打开时连接被拒。
		// 用轮询端口探测替代固定 Sleep：服务快时立即可见、慢时也不会白屏。
		waitHTTPReady(addr, 5*time.Second)

		// WebView2 运行时未安装时 New 返回 nil，必须判空，否则后续 w.SetTitle 会 panic。
		// 这里降级处理：打日志提示，不调用 onClosed，让 HTTP 服务继续以纯浏览器模式运行。
		w := webview2.New(false) // false = 关闭右键菜单与开发者工具（生产环境口径）
		if w == nil {
			log.Printf("WebView2 初始化失败，已降级为浏览器模式，请访问 http://%s", addr)
			return
		}
		defer w.Destroy()

		w.SetTitle("Netprobe 监控面板")
		w.SetSize(1280, 800, webview2.HintNone)

		// 接管窗口过程：点 X 改为隐藏到托盘，托盘右键退出时才真正结束。
		// 必须先取窗口句柄再安装子类化，因为 webview2 内部 wndproc 处理 WM_CLOSE
		// 时会直接 DestroyWindow → Terminate，不拦截就无法实现「关闭即隐藏」。
		tray := &trayController{hwnd: uintptr(w.Window()), terminate: w.Terminate}
		tray.install()
		defer tray.uninstall()
		tray.addIcon()
		defer tray.removeIcon()
		// 替换窗口标题栏与任务栏图标：webview2 建窗时固定用系统默认图标，
		// 这里用嵌入的自定义 ICO 通过 WM_SETICON 覆盖大/小图标。
		tray.setWindowIcons()

		w.Navigate("http://" + dialAddr(addr))

		// Run 阻塞运行窗口消息循环：点 X 只隐藏、循环继续；
		// 托盘菜单「退出」调 Terminate() → PostQuitMessage → Run 返回。
		w.Run()
		// 真正退出 → 回调 stop()，触发 ctx 取消 → HTTP 优雅关闭 → 主程序退出。
		onClosed()
	}()
}

// waitHTTPReady 轮询探测 addr 的 TCP 端口是否已监听，超时则放弃（不阻断窗口打开）。
// 输入 addr 形如 "127.0.0.1:8080" 或 ":8080"；输出无，仅通过端口就绪时提前返回来缩短等待。
func waitHTTPReady(addr string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		// net.DialTimeout 建连探测：端口未就绪时连接被拒，err != nil，继续下一轮。
		// 只判断「能否连上」，不关心 HTTP 响应内容，TCP 层探测即可。
		conn, err := net.DialTimeout("tcp", dialAddr(addr), 200*time.Millisecond)
		if err == nil {
			_ = conn.Close() // 探测连接用后立即关闭，不占用服务端连接数
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// dialAddr 把监听地址转换成浏览器可导航、也可拨号探测的地址。
// 输入 addr 形如 "0.0.0.0:8080" / ":8080" / "127.0.0.1:8080"；
// 输出：通配主机（空 / 0.0.0.0 / ::）统一替换为 127.0.0.1，避免 "http://:8080" 这类无效 URL。
func dialAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr // 解析失败时原样返回，由浏览器 / 拨号方自行处理
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}
