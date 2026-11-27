//go:build windows

package main

import (
	_ "embed"
	"encoding/binary"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

//go:embed tray.ico
var trayIconBytes []byte

// 本文件用 x/sys/windows 的 LazyDLL 直接调用 Win32 API，实现系统托盘图标，
// 不引入任何第三方依赖。所有函数必须在 UI 线程（已 LockOSThread 的 goroutine）调用。

var (
	shell32Tray = windows.NewLazySystemDLL("shell32")
	user32Tray  = windows.NewLazySystemDLL("user32")

	procShellNotifyIcon        = shell32Tray.NewProc("Shell_NotifyIconW")
	procCreateIconFromResource = user32Tray.NewProc("CreateIconFromResourceEx")
	procDestroyIcon            = user32Tray.NewProc("DestroyIcon")

	procLoadIcon         = user32Tray.NewProc("LoadIconW")
	procShowWindow       = user32Tray.NewProc("ShowWindow")
	procSetForeground    = user32Tray.NewProc("SetForegroundWindow")
	procGetWindowLongPtr = user32Tray.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtr = user32Tray.NewProc("SetWindowLongPtrW")
	procCallWindowProc   = user32Tray.NewProc("CallWindowProcW")
	procCreatePopupMenu  = user32Tray.NewProc("CreatePopupMenu")
	procAppendMenu       = user32Tray.NewProc("AppendMenuW")
	procGetCursorPos     = user32Tray.NewProc("GetCursorPos")
	procTrackPopupMenuEx = user32Tray.NewProc("TrackPopupMenuEx")
	procDestroyMenu      = user32Tray.NewProc("DestroyMenu")
	procPostMessage      = user32Tray.NewProc("PostMessageW")
	procSendMessage      = user32Tray.NewProc("SendMessageW")
)

const (
	wmNull          = 0x0000
	wmClose         = 0x0010
	wmSetIcon       = 0x0080
	wmCommand       = 0x0111
	wmRButtonUp     = 0x0205
	wmLButtonDblClk = 0x0203

	// WM_SETICON 的 wParam，决定替换大图标还是小图标。
	// 标题栏/任务栏主要显示小图标(ICON_SMALL=16px)，Alt+Tab/任务栏预览用大图标(ICON_BIG=32px)。
	iconSmall = 0
	iconBig   = 1
	// WM_APP(0x8000) 被 webview2 内部用作 Dispatch 队列信号，
	// 托盘回调用 WM_APP+1，避免冲突。
	wmTray = 0x8001

	swHide = 0
	swShow = 5

	nimAdd    = 0
	nimDelete = 2

	nifMessage = 0x0001
	nifIcon    = 0x0002
	nifTip     = 0x0004

	idiApplication = 32512

	mfString       = 0x0000
	tpmRightButton = 0x0002

	idShowWindow = 1
	idQuitApp    = 2

	trayIconID = 1
)

// gwlpWndProcIndex 是 GetWindowLongPtr 的索引 GWLP_WNDPROC(-4)。
// 用 ^uintptr(3) 得到 -4 的补码表示，避免常量 -4 转 uintptr 溢出。
var gwlpWndProcIndex = ^uintptr(3)

type trayPoint struct {
	X int32
	Y int32
}

// notifyIconData 对应 Win32 NOTIFYICONDATAW 的基础版本（含 szTip[128]）。
// 64 位下大小为 296 字节；cbSize 用 unsafe.Sizeof 计算，避免硬编码位数。
type notifyIconData struct {
	cbSize           uint32
	hwnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
}

// trayController 管理托盘图标，并持有被子类化前的原窗口过程地址。
// terminate 是退出回调，由 openWebView 传入 w.Terminate，用于让 Run() 返回。
type trayController struct {
	hwnd      uintptr
	terminate func()
	origProc  uintptr
	callback  uintptr
	icon      notifyIconData
	ownsHICON bool // true=自建图标需 DestroyIcon；false=系统共享图标不可销毁
}

// install 用 SetWindowLongPtr 把窗口过程替换成自定义过程，保存原地址用于转发。
// 必须在 UI 线程、窗口创建之后、Run() 之前调用。
func (t *trayController) install() {
	orig, _, _ := procGetWindowLongPtr.Call(t.hwnd, gwlpWndProcIndex)
	t.origProc = orig
	t.callback = windows.NewCallback(func(hwnd, msg, wParam, lParam uintptr) uintptr {
		return t.wndProc(hwnd, msg, wParam, lParam)
	})
	procSetWindowLongPtr.Call(t.hwnd, gwlpWndProcIndex, t.callback)
}

// uninstall 恢复 webview2 原来的窗口过程，在程序退出前调用。
func (t *trayController) uninstall() {
	procSetWindowLongPtr.Call(t.hwnd, gwlpWndProcIndex, t.origProc)
}

// wndProc 拦截三类消息，其余交给 webview2 原过程：
// WM_CLOSE 改为隐藏窗口；托盘右键/双击弹出菜单或恢复窗口；菜单命令处理显示/退出。
func (t *trayController) wndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmClose:
		// 点窗口 X：隐藏到托盘，不销毁窗口、不结束消息循环
		procShowWindow.Call(hwnd, uintptr(swHide))
		return 0
	case wmTray:
		switch lParam {
		case wmRButtonUp:
			t.showMenu(hwnd)
			return 0
		case wmLButtonDblClk:
			t.showWindow(hwnd)
			return 0
		}
		return 0
	case wmCommand:
		switch wParam & 0xffff {
		case idShowWindow:
			t.showWindow(hwnd)
			return 0
		case idQuitApp:
			if t.terminate != nil {
				t.terminate() // PostQuitMessage → Run() 返回 → 主程序退出
			}
			return 0
		}
	}
	// 其它消息（如 WMSize / WMMove / 控件消息）必须转发给 webview2 原过程，
	// 否则页面无法随窗口缩放、位置变化而重绘。
	ret, _, _ := procCallWindowProc.Call(t.origProc, hwnd, uintptr(msg), wParam, lParam)
	return ret
}

// iconFromICO 从嵌入的 ICO 字节流中解析指定尺寸的 DIB 帧并创建 HICON。
// ICO 文件结构：6 字节头 + N×16 字节目录项 + 若干图像数据（此处为 DIB）。
// 返回 0 表示未找到该尺寸或创建失败。
func iconFromICO(data []byte, wantSize uint16) windows.Handle {
	if len(data) < 6 {
		return 0
	}
	count := int(binary.LittleEndian.Uint16(data[4:6]))
	for i := 0; i < count; i++ {
		off := 6 + i*16
		if off+16 > len(data) {
			break
		}
		w := int(data[off])
		h := int(data[off+1])
		if w == 0 {
			w = 256 // ICO 目录中 0 表示 256
		}
		if h == 0 {
			h = 256
		}
		if uint16(w) != wantSize || uint16(h) != wantSize {
			continue
		}
		bytesInRes := binary.LittleEndian.Uint32(data[off+8 : off+12])
		imageOffset := binary.LittleEndian.Uint32(data[off+12 : off+16])
		if uint64(imageOffset)+uint64(bytesInRes) > uint64(len(data)) {
			return 0
		}
		dib := data[imageOffset : imageOffset+bytesInRes]
		// CreateIconFromResourceEx(pbIconBits, cchIconBits, fIcon=TRUE,
		//   dwVersion=0x00030000, cx, cy, LR_DEFAULTCOLOR=0)
		ret, _, _ := procCreateIconFromResource.Call(
			uintptr(unsafe.Pointer(&dib[0])),
			uintptr(len(dib)), 1, 0x00030000,
			uintptr(w), uintptr(h), 0,
		)
		return windows.Handle(ret)
	}
	return 0
}

// addIcon 创建托盘图标：优先加载嵌入的自定义雷达图标，失败则回退系统默认图标。
func (t *trayController) addIcon() {
	hicon := iconFromICO(trayIconBytes, 32)
	if hicon != 0 {
		t.ownsHICON = true // 自建图标，退出时需销毁
	} else {
		// 嵌入图标解析失败时降级为系统共享图标，保证托盘图标位不空缺
		ret, _, _ := procLoadIcon.Call(0, uintptr(idiApplication))
		hicon = windows.Handle(ret)
	}
	t.icon = notifyIconData{
		cbSize:           uint32(unsafe.Sizeof(notifyIconData{})),
		hwnd:             t.hwnd,
		uID:              trayIconID,
		uFlags:           nifMessage | nifIcon | nifTip,
		uCallbackMessage: wmTray,
		hIcon:            uintptr(hicon),
	}
	tip := utf16.Encode([]rune("Netprobe 监控面板"))
	copy(t.icon.szTip[:], tip)
	procShellNotifyIcon.Call(uintptr(nimAdd), uintptr(unsafe.Pointer(&t.icon)))
}

// setWindowIcons 用嵌入 ICO 替换窗口标题栏图标与任务栏图标。
// 系统对这两个位置取不同的句柄：标题栏/任务栏用 ICON_SMALL(16px)，
// Alt+Tab 与任务栏预览用 ICON_BIG(32px)。webview2 注册窗口类时固定用
// 系统默认图标(IDI_APPLICATION)，且未暴露 SetIcon API，只能靠 WM_SETICON 消息替换。
// 必须在窗口创建后、消息循环 Run() 之前、UI 线程上调用。
func (t *trayController) setWindowIcons() {
	small := iconFromICO(trayIconBytes, 16)
	if small != 0 {
		procSendMessage.Call(t.hwnd, uintptr(wmSetIcon), uintptr(iconSmall), uintptr(small))
	}
	big := iconFromICO(trayIconBytes, 32)
	if big != 0 {
		procSendMessage.Call(t.hwnd, uintptr(wmSetIcon), uintptr(iconBig), uintptr(big))
	}
	// 注意：WM_SETICON 成功后，图标句柄的所有权移交窗口，窗口销毁时系统自动释放，
	// 这里不再手动 DestroyIcon（否则与窗口释放重复）。本程序窗口只创建一次，无泄漏问题。
}

// removeIcon 在退出前删除托盘图标，避免图标残留在通知区域。
func (t *trayController) removeIcon() {
	procShellNotifyIcon.Call(uintptr(nimDelete), uintptr(unsafe.Pointer(&t.icon)))
	if t.ownsHICON {
		procDestroyIcon.Call(t.icon.hIcon)
	}
}

// showMenu 在鼠标位置弹出托盘右键菜单。
// SetForegroundWindow + PostMessage(WM_NULL) 是 Windows 的经典要求：
// 否则菜单失去焦点后不会自动消失。
func (t *trayController) showMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	show, _ := windows.UTF16PtrFromString("显示窗口")
	quit, _ := windows.UTF16PtrFromString("退出")
	procAppendMenu.Call(menu, uintptr(mfString), uintptr(idShowWindow), uintptr(unsafe.Pointer(show)))
	procAppendMenu.Call(menu, uintptr(mfString), uintptr(idQuitApp), uintptr(unsafe.Pointer(quit)))

	var pt trayPoint
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForeground.Call(hwnd)
	procTrackPopupMenuEx.Call(menu, uintptr(tpmRightButton), uintptr(pt.X), uintptr(pt.Y), hwnd, 0)
	procPostMessage.Call(hwnd, uintptr(wmNull), 0, 0)
}

// showWindow 恢复并显示窗口，同时置前。
func (t *trayController) showWindow(hwnd uintptr) {
	procShowWindow.Call(hwnd, uintptr(swShow))
	procSetForeground.Call(hwnd)
}
