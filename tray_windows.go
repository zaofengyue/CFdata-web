//go:build windows

package main

import (
	"context"
	_ "embed"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

//go:embed web/icon.ico
var trayIconICO []byte

var (
	modUser32   = syscall.NewLazyDLL("user32.dll")
	modShell32  = syscall.NewLazyDLL("shell32.dll")
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")

	procMessageBoxW             = modUser32.NewProc("MessageBoxW")
	procGetModuleHandleW        = modKernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW        = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW         = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW          = modUser32.NewProc("DefWindowProcW")
	procDestroyWindow           = modUser32.NewProc("DestroyWindow")
	procPostQuitMessage         = modUser32.NewProc("PostQuitMessage")
	procPostMessageW            = modUser32.NewProc("PostMessageW")
	procGetMessageW             = modUser32.NewProc("GetMessageW")
	procTranslateMessage        = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW        = modUser32.NewProc("DispatchMessageW")
	procRegisterWindowMessageW  = modUser32.NewProc("RegisterWindowMessageW")
	procLoadIconW               = modUser32.NewProc("LoadIconW")
	procCreateIconFromResEx     = modUser32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon             = modUser32.NewProc("DestroyIcon")
	procCreatePopupMenu         = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW             = modUser32.NewProc("AppendMenuW")
	procDestroyMenu             = modUser32.NewProc("DestroyMenu")
	procTrackPopupMenu          = modUser32.NewProc("TrackPopupMenu")
	procSetForegroundWindow     = modUser32.NewProc("SetForegroundWindow")
	procGetCursorPos            = modUser32.NewProc("GetCursorPos")
	procShellNotifyIconW        = modShell32.NewProc("Shell_NotifyIconW")
)

const (
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmNull          = 0x0000
	wmCommand       = 0x0111
	wmContextMenu   = 0x007B
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmTrayCallback  = 0x8000 + 1 // WM_APP + 1

	nimAdd    = 0x00000000
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString    = 0x00000000
	mfSeparator = 0x00000800

	tpmLeftAlign   = 0x0000
	tpmBottomAlign = 0x0020
	tpmRightButton = 0x0002

	idiApplication = 32512
	lrDefaultSize  = 0x00000040

	mbOK        = 0x00000000
	mbIconError = 0x00000010

	cmdOpenWeb = 1001
	cmdOpenDir = 1002
	cmdExitApp = 1003
)

type winGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type winPoint struct {
	X int32
	Y int32
}

type winMsg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         winGUID
	HBalloonIcon     uintptr
}

type trayState struct {
	hwnd           uintptr
	hIcon          uintptr
	urlStr         string
	dataDir        string
	taskbarCreated uint32
	nid            notifyIconDataW
	removeOnce     sync.Once
}

var activeTray *trayState

func showFatalError(title, text string) {
	tPtr, _ := syscall.UTF16PtrFromString(title)
	mPtr, _ := syscall.UTF16PtrFromString(text)
	_, _, _ = procMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(mPtr)),
		uintptr(unsafe.Pointer(tPtr)),
		mbOK|mbIconError,
	)
}

func runTrayOrWait(ctx context.Context, urlStr, dataDir string, onQuit func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := syscall.UTF16PtrFromString("CFdataWebTrayWindow")
	windowTitle, _ := syscall.UTF16PtrFromString("CFdata-web")
	tbMsgName, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	tbCreated, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(tbMsgName)))

	hIcon := loadTrayIcon()

	st := &trayState{
		hIcon:          hIcon,
		urlStr:         urlStr,
		dataDir:        dataDir,
		taskbarCreated: uint32(tbCreated),
	}
	activeTray = st

	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(trayWndProc),
		HInstance:     hInst,
		HIcon:         hIcon,
		HIconSm:       hIcon,
		LpszClassName: className,
	}
	_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(windowTitle)),
		0,
		0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		if hIcon != 0 {
			_, _, _ = procDestroyIcon.Call(hIcon)
		}
		<-ctx.Done()
		onQuit()
		return
	}
	st.hwnd = hwnd

	tipText := "CFdata-web - " + urlStr
	st.nid = notifyIconDataW{
		CbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:             hwnd,
		UID:              1,
		UFlags:           nifMessage | nifIcon | nifTip,
		UCallbackMessage: wmTrayCallback,
		HIcon:            hIcon,
	}
	copyUTF16Fixed(st.nid.SzTip[:], tipText)
	_, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&st.nid)))

	// 响应外部中断信号关闭消息循环
	go func() {
		<-ctx.Done()
		_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}()

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	st.removeIcon()
	if hIcon != 0 {
		_, _, _ = procDestroyIcon.Call(hIcon)
	}
	activeTray = nil
	onQuit()
}

func (s *trayState) removeIcon() {
	s.removeOnce.Do(func() {
		if s.hwnd != 0 {
			_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&s.nid)))
		}
	})
}

func loadTrayIcon() uintptr {
	// web/icon.ico 头部为 6 字节 ICONDIR + 16 字节 ICONDIRENTRY，偏移 22 起为标准 DIB 图像数据
	if len(trayIconICO) > 22 {
		dib := trayIconICO[22:]
		hIcon, _, _ := procCreateIconFromResEx.Call(
			uintptr(unsafe.Pointer(&dib[0])),
			uintptr(len(dib)),
			1,
			0x00030000,
			0, 0,
			lrDefaultSize,
		)
		if hIcon != 0 {
			return hIcon
		}
	}
	hDefault, _, _ := procLoadIconW.Call(0, idiApplication)
	return hDefault
}

func copyUTF16Fixed(dst []uint16, src string) {
	if len(dst) == 0 {
		return
	}
	u16, err := syscall.UTF16FromString(src)
	if err != nil {
		return
	}
	maxCopy := len(dst) - 1
	if len(u16) < maxCopy {
		maxCopy = len(u16)
	}
	copy(dst[:maxCopy], u16[:maxCopy])
	dst[len(dst)-1] = 0
}

func trayWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	st := activeTray
	if st != nil && st.taskbarCreated != 0 && uint32(msg) == st.taskbarCreated {
		_, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&st.nid)))
		return 0
	}

	switch msg {
	case wmTrayCallback:
		switch lParam {
		case wmLButtonUp, wmLButtonDblClk:
			if st != nil {
				openBrowser(st.urlStr)
			}
		case wmRButtonUp, wmContextMenu:
			if st != nil {
				showTrayMenu(hwnd, st)
			}
		}
		return 0

	case wmCommand:
		cmdID := uint16(wParam & 0xffff)
		switch cmdID {
		case cmdOpenWeb:
			if st != nil {
				openBrowser(st.urlStr)
			}
		case cmdOpenDir:
			if st != nil && st.dataDir != "" {
				_ = exec.Command("explorer.exe", st.dataDir).Start()
			}
		case cmdExitApp:
			if st != nil {
				st.removeIcon()
			}
			_, _, _ = procDestroyWindow.Call(hwnd)
		}
		return 0

	case wmClose:
		if st != nil {
			st.removeIcon()
		}
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		if st != nil {
			st.removeIcon()
		}
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return ret
}

func showTrayMenu(hwnd uintptr, st *trayState) {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	openLabel, _ := syscall.UTF16PtrFromString("打开控制台 (" + st.urlStr + ")")
	dirLabel, _ := syscall.UTF16PtrFromString("打开数据目录")
	exitLabel, _ := syscall.UTF16PtrFromString("退出 CFdata-web")

	_, _, _ = procAppendMenuW.Call(hMenu, mfString, cmdOpenWeb, uintptr(unsafe.Pointer(openLabel)))
	_, _, _ = procAppendMenuW.Call(hMenu, mfString, cmdOpenDir, uintptr(unsafe.Pointer(dirLabel)))
	_, _, _ = procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	_, _, _ = procAppendMenuW.Call(hMenu, mfString, cmdExitApp, uintptr(unsafe.Pointer(exitLabel)))

	var pt winPoint
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(hwnd)
	_, _, _ = procTrackPopupMenu.Call(
		hMenu,
		tpmLeftAlign|tpmBottomAlign|tpmRightButton,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		hwnd,
		0,
	)
	_, _, _ = procPostMessageW.Call(hwnd, wmNull, 0, 0)
}
