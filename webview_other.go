//go:build !windows

package main

// openWebView 在非 Windows 平台是空实现：不启动任何窗口，仅让 HTTP 服务正常运行。
// 存在这个函数是为了让 main.go 的调用点无需平台判断——两个平台各自编译对应的版本。
// Linux 上用户通过浏览器访问 addr 即可，窗口关闭回调 onClosed 不会被触发。
func openWebView(addr string, onClosed func()) {}
