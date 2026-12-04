package main

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	uiWindowTitle       = "Claude Keeper"
	uiWindowClassName   = "ClaudeKeeperUIWindowClass"
	uiInstanceMutexName = "Local\\claude-keeper-ui-instance"
	uiSettingsFileName  = "ui_settings.json"
	uiWindowWidth       = 540
	uiWindowHeight      = 820
	uiMinWindowWidth    = 420
	uiMinWindowHeight   = 520
	uiLocalSyncInterval = 15 * time.Second
	uiLogSyncInterval   = 5 * time.Second
	uiMaxLogEntries     = 40
	uiWheelStep         = 48
	uiWidthCacheLimit   = 256
)

var (
	activeUIWindow    atomic.Pointer[uiWindow]
	uiWndProcOnce     sync.Once
	uiWndProcCallback uintptr
)

type logFileStamp struct {
	size    int64
	modTime time.Time
}

type textWidthKey struct {
	style gdipFontStyle
	text  string
}

// uiWindow giữ trạng thái runtime của cửa sổ native Win32 + GDI/GDI+.
// Các trường vẽ và tương tác chỉ truy cập trên UI thread đã khóa bằng runtime.LockOSThread.
type uiWindow struct {
	ctx          context.Context
	settingsPath string
	ctrl         *UIController

	hwnd       uintptr
	hwndAtomic atomic.Uintptr
	dpi        uint32
	clientW    float32
	clientH    float32
	scrollY    float32
	logScrollY float32
	layout     uiLayout
	themeMode  ThemeMode

	backBuf    backBuffer
	fonts      *gdipFontSet
	widthCache map[textWidthKey]float32

	hoveredID      uiHitID
	pressedID      uiHitID
	trackingMouse  bool
	lastMouseX     float32
	lastMouseY     float32
	dragMainScroll bool
	dragLogScroll  bool
	dragStartY     float32
	dragStartOff   float32

	snapMu sync.RWMutex
	snap   UISnapshot
	logs   []LogEntry

	logMu      sync.Mutex
	logStamp   logFileStamp
	hasLogStat bool
}

// acquireUIInstance tạo named mutex đảm bảo chỉ mở 1 cửa sổ UI cùng lúc.
func acquireUIInstance() (windows.Handle, bool) {
	name, err := windows.UTF16PtrFromString(uiInstanceMutexName)
	if err != nil {
		return 0, true
	}
	h, err := windows.CreateMutex(nil, false, name)
	if err == windows.ERROR_ALREADY_EXISTS {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return 0, false
	}
	if err != nil {
		moduleLog("ui").Warn("không tạo được mutex UI, tiếp tục mở cửa sổ", "err", err)
		return 0, true
	}
	return h, true
}

// runUIApp khởi chạy cửa sổ desktop Win32 + GDI/GDI+ cho claude-keeper và chặn đến khi cửa sổ đóng.
func runUIApp(dir string, store *StateStore, usage *UsageClient, agyGeminiStore, agy3PStore *StateStore, agyUsage *AgyUsageClient) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	log := moduleLog("ui")
	enablePerMonitorDPI()

	gdip, err := startGdiplus()
	if err != nil {
		log.Error("không khởi tạo được GDI+", "err", err)
		return
	}
	defer gdip.Close()

	mutexHandle, ok := acquireUIInstance()
	if !ok {
		log.Info("cửa sổ UI đã mở sẵn, đưa lên trước")
		bringExistingUIToFront(uiWindowTitle)
		return
	}
	if mutexHandle != 0 {
		defer windows.CloseHandle(mutexHandle)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sched := NewScheduler(store, Ping, nil)
	if usage != nil {
		sched.SetResetSource(usage)
	}
	var agyGeminiSched, agy3PSched *Scheduler
	if agyGeminiStore != nil {
		agyGeminiSched = NewScheduler(agyGeminiStore, PingAgyGemini, nil)
		if agyUsage != nil {
			agyGeminiSched.SetResetSource(agyUsage.ResetSource(AgyGroupGemini))
		}
	}
	if agy3PStore != nil {
		agy3PSched = NewScheduler(agy3PStore, PingAgyThirdParty, nil)
		if agyUsage != nil {
			agy3PSched.SetResetSource(agyUsage.ResetSource(AgyGroupThirdParty))
		}
	}
	// Tránh chạy trùng auto-ping khi tiến trình khay hệ thống đang hoạt động.
	if !isTrayRunning() {
		log.Info("không phát hiện khay hệ thống, chạy scheduler độc lập trong UI")
		go sched.Run(ctx)
		if AgyAvailable() {
			if agyGeminiSched != nil {
				go agyGeminiSched.Run(ctx)
			}
			if agy3PSched != nil {
				go agy3PSched.Run(ctx)
			}
		}
	}

	ctrl := NewUIController(dir, store, usage, sched, isTrayRunning)
	ctrl.AttachAntigravity(agyGeminiStore, agy3PStore, agyUsage, agyGeminiSched, agy3PSched)
	settingsPath := filepath.Join(dir, uiSettingsFileName)
	mode := NormalizeThemeMode(LoadUISettings(settingsPath).Theme)

	hIcon := createIconFromICO(iconData, 32)
	if hIcon != 0 {
		defer procDestroyIcon.Call(hIcon)
	}
	hIconSm := createIconFromICO(iconData, 16)
	if hIconSm != 0 {
		defer procDestroyIcon.Call(hIconSm)
	}

	hInstance, _, _ := procGetModuleHandleW.Call(0)
	className, err := windows.UTF16PtrFromString(uiWindowClassName)
	if err != nil {
		log.Error("không mã hóa được tên lớp cửa sổ", "err", err)
		return
	}
	titlePtr, err := windows.UTF16PtrFromString(uiWindowTitle)
	if err != nil {
		log.Error("không mã hóa được tiêu đề cửa sổ", "err", err)
		return
	}

	uiWndProcOnce.Do(func() {
		uiWndProcCallback = syscall.NewCallback(uiWndProc)
	})

	arrowCursor, _, _ := procLoadCursorW.Call(0, idcArrow)
	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		Style:         csHRedraw | csVRedraw,
		LpfnWndProc:   uiWndProcCallback,
		HInstance:     hInstance,
		HIcon:         hIcon,
		HIconSm:       hIconSm,
		HCursor:       arrowCursor,
		LpszClassName: className,
	}
	if atom, _, regErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		// Bỏ qua nếu class đã đăng ký trước đó trong cùng tiến trình (ERROR_CLASS_ALREADY_EXISTS = 1410).
		if errno, ok := regErr.(syscall.Errno); !ok || errno != 1410 {
			log.Error("RegisterClassExW thất bại", "err", regErr)
			return
		}
	}

	w := &uiWindow{
		ctx:          ctx,
		settingsPath: settingsPath,
		ctrl:         ctrl,
		dpi:          96,
		themeMode:    mode,
		widthCache:   make(map[textWidthKey]float32, 64),
		snap:         ctrl.Snapshot(),
	}
	activeUIWindow.Store(w)
	defer activeUIWindow.Store(nil)

	initW, initH := adjustWindowSize(uiWindowWidth, uiWindowHeight, wsOverlappedWindow, 0, 96)
	posX, posY := centeredWindowPos(initW, initH)

	hwnd, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsOverlappedWindow,
		uintptr(posX),
		uintptr(posY),
		uintptr(initW),
		uintptr(initH),
		0,
		0,
		hInstance,
		0,
	)
	if hwnd == 0 {
		log.Error("CreateWindowExW thất bại", "err", createErr)
		return
	}

	w.hwnd = hwnd
	w.hwndAtomic.Store(hwnd)
	w.dpi = getWindowDPI(hwnd)
	if w.dpi != 96 {
		scaledW, scaledH := adjustWindowSize(uiWindowWidth, uiWindowHeight, wsOverlappedWindow, 0, w.dpi)
		sx, sy := centeredWindowPos(scaledW, scaledH)
		_, _, _ = procSetWindowPos.Call(
			hwnd, 0,
			uintptr(sx), uintptr(sy),
			uintptr(scaledW), uintptr(scaledH),
			swpNoZOrder|swpNoActivate,
		)
	}
	if hIcon != 0 {
		_, _, _ = procSendMessageW.Call(hwnd, wmSetIcon, iconBig, hIcon)
	}
	if hIconSm != 0 {
		_, _, _ = procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, hIconSm)
	}
	setDarkTitleBar(hwnd, mode == ThemeDark)
	w.syncClientSize()

	// Dùng swShow thay vì swShowDefault để cửa sổ luôn hiện ngay lần đầu,
	// không bị ảnh hưởng nếu tiến trình cha truyền STARTUPINFO.wShowWindow = SW_HIDE.
	_, _, _ = procShowWindow.Call(hwnd, swShow)
	_, _, _ = procUpdateWindow.Call(hwnd)
	_, _, _ = procSetForegroundWindow.Call(hwnd)

	w.startBackgroundLoop()
	log.Info("cửa sổ UI Win32 khởi động", "theme", mode, "dpi", w.dpi)

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	cancel()
	log.Info("cửa sổ UI đã đóng")
}

func adjustWindowSize(logicalW, logicalH int32, style, exStyle uint32, dpi uint32) (int32, int32) {
	if dpi == 0 {
		dpi = 96
	}
	scale := float64(dpi) / 96.0
	rc := winRect{
		Right:  int32(math.Round(float64(logicalW) * scale)),
		Bottom: int32(math.Round(float64(logicalH) * scale)),
	}
	if procAdjustWindowRectExForDpi.Find() == nil {
		_, _, _ = procAdjustWindowRectExForDpi.Call(
			uintptr(unsafe.Pointer(&rc)),
			uintptr(style),
			0,
			uintptr(exStyle),
			uintptr(dpi),
		)
	} else {
		rc.Right += 16
		rc.Bottom += 39
	}
	return rc.Right - rc.Left, rc.Bottom - rc.Top
}

func centeredWindowPos(winW, winH int32) (int32, int32) {
	sw, _, _ := procGetSystemMetrics.Call(smCxScreen)
	sh, _, _ := procGetSystemMetrics.Call(smCyScreen)
	x := (int32(sw) - winW) / 2
	y := (int32(sh) - winH) / 2
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	return x, y
}

func loWord(v uintptr) uint16 {
	return uint16(v & 0xFFFF)
}

func hiWord(v uintptr) uint16 {
	return uint16((v >> 16) & 0xFFFF)
}

func signedLoWord(v uintptr) int32 {
	return int32(int16(loWord(v)))
}

func signedHiWord(v uintptr) int32 {
	return int32(int16(hiWord(v)))
}

// uiWndProc điều phối toàn bộ thông điệp Win32 trên UI thread.
func uiWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	w := activeUIWindow.Load()
	if w == nil {
		ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
		return ret
	}

	switch msg {
	case wmEraseBkgnd:
		return 1

	case wmSize:
		w.syncClientSize()
		w.recomputeLayout()
		_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		return 0

	case wmGetMinMaxInfo:
		if lParam != 0 {
			mmi := (*minMaxInfo)(unsafe.Add(unsafe.Pointer(nil), lParam))
			minW, minH := adjustWindowSize(uiMinWindowWidth, uiMinWindowHeight, wsOverlappedWindow, 0, w.dpi)
			mmi.PtMinTrackSize = winPoint{X: minW, Y: minH}
		}
		return 0

	case wmDpiChanged:
		newDPI := uint32(loWord(wParam))
		if newDPI == 0 {
			newDPI = 96
		}
		w.dpi = newDPI
		if w.fonts != nil {
			w.fonts.Close()
			w.fonts = nil
		}
		clear(w.widthCache)
		if lParam != 0 {
			rc := (*winRect)(unsafe.Add(unsafe.Pointer(nil), lParam))
			_, _, _ = procSetWindowPos.Call(
				hwnd, 0,
				uintptr(rc.Left), uintptr(rc.Top),
				uintptr(rc.Right-rc.Left), uintptr(rc.Bottom-rc.Top),
				swpNoZOrder|swpNoActivate,
			)
		}
		w.syncClientSize()
		w.recomputeLayout()
		_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		return 0

	case wmAppRefresh:
		_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		return 0

	case wmPaint:
		w.onPaint(hwnd)
		return 0

	case wmMouseMove:
		w.onMouseMove(hwnd, lParam)
		return 0

	case wmMouseLeave:
		w.trackingMouse = false
		if w.hoveredID != hitNone {
			w.hoveredID = hitNone
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0

	case wmSetCursor:
		if loWord(lParam) == htClient {
			cursorID := uintptr(idcArrow)
			if w.isCursorHand(w.hoveredID) {
				cursorID = idcHand
			}
			cur, _, _ := procLoadCursorW.Call(0, cursorID)
			if cur != 0 {
				_, _, _ = procSetCursor.Call(cur)
			}
			return 1
		}

	case wmLButtonDown:
		w.onLButtonDown(hwnd, lParam)
		return 0

	case wmLButtonUp:
		w.onLButtonUp(hwnd, lParam)
		return 0

	case wmMouseWheel:
		w.onMouseWheel(hwnd, wParam)
		return 0

	case wmClose:
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		w.hwndAtomic.Store(0)
		if w.fonts != nil {
			w.fonts.Close()
			w.fonts = nil
		}
		w.backBuf.Close()
		activeUIWindow.Store(nil)
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func (w *uiWindow) syncClientSize() {
	if w.hwnd == 0 {
		return
	}
	var rc winRect
	_, _, _ = procGetClientRect.Call(w.hwnd, uintptr(unsafe.Pointer(&rc)))
	scale := dpiScale(w.dpi)
	w.clientW = float32(rc.Right-rc.Left) / scale
	w.clientH = float32(rc.Bottom-rc.Top) / scale
}

func (w *uiWindow) recomputeLayout() {
	w.snapMu.RLock()
	logCount := len(w.logs)
	w.snapMu.RUnlock()
	w.layout = computeUILayout(w.clientW, w.clientH, w.scrollY, w.logScrollY, logCount)
	w.scrollY = w.layout.ScrollY
	w.logScrollY = w.layout.LogScrollY
}

func (w *uiWindow) currentState() (UISnapshot, []LogEntry) {
	w.snapMu.RLock()
	snap := w.snap
	logs := w.logs
	w.snapMu.RUnlock()
	return snap, logs
}

func (w *uiWindow) postRefresh() {
	if hwnd := w.hwndAtomic.Load(); hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmAppRefresh, 0, 0)
	}
}

func (w *uiWindow) applySnapshot(next UISnapshot) {
	w.snapMu.Lock()
	if snapshotsEqual(w.snap, next) {
		w.snapMu.Unlock()
		return
	}
	w.snap = next
	w.snapMu.Unlock()
	w.postRefresh()
}

func snapshotsEqual(a, b UISnapshot) bool {
	return a.TrayRunning == b.TrayRunning &&
		a.FiveHourOK == b.FiveHourOK &&
		floatEqual(a.FiveHourPercent, b.FiveHourPercent) &&
		a.FiveHourValue == b.FiveHourValue &&
		a.FiveHourMeta == b.FiveHourMeta &&
		a.WeekOK == b.WeekOK &&
		floatEqual(a.WeekPercent, b.WeekPercent) &&
		a.WeekValue == b.WeekValue &&
		a.WeekMeta == b.WeekMeta &&
		a.LocalUsageText == b.LocalUsageText &&
		a.NextPingText == b.NextPingText &&
		a.LastPingText == b.LastPingText &&
		a.NoticeText == b.NoticeText &&
		a.NoticeIsError == b.NoticeIsError &&
		a.Autostart == b.Autostart &&
		a.Pinging == b.Pinging &&
		a.Refreshing == b.Refreshing &&
		a.UpdatedAt == b.UpdatedAt &&
		a.AgyAvailable == b.AgyAvailable &&
		a.AgyNoticeText == b.AgyNoticeText &&
		agyGroupSnapshotsEqual(a.AgyGemini, b.AgyGemini) &&
		agyGroupSnapshotsEqual(a.AgyThirdParty, b.AgyThirdParty)
}

func agyGroupSnapshotsEqual(a, b AgyGroupUISnapshot) bool {
	return a.FiveHourOK == b.FiveHourOK &&
		floatEqual(a.FiveHourPercent, b.FiveHourPercent) &&
		a.FiveHourValue == b.FiveHourValue &&
		a.FiveHourMeta == b.FiveHourMeta &&
		a.WeekOK == b.WeekOK &&
		floatEqual(a.WeekPercent, b.WeekPercent) &&
		a.WeekValue == b.WeekValue &&
		a.WeekMeta == b.WeekMeta &&
		a.NextPingText == b.NextPingText &&
		a.LastPingText == b.LastPingText &&
		a.Pinging == b.Pinging
}

func floatEqual(a, b float64) bool {
	if math.IsNaN(a) && math.IsNaN(b) {
		return true
	}
	return a == b
}

func logEntriesEqual(a, b []LogEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// logFileChanged kiểm tra file log có thay đổi so với lần đọc trước không (theo size và modTime).
func logFileChanged(path string, prev logFileStamp, hasPrev bool) (next logFileStamp, changed bool, exists bool) {
	info, err := os.Stat(path)
	if err != nil {
		return logFileStamp{}, hasPrev, false
	}
	next = logFileStamp{size: info.Size(), modTime: info.ModTime()}
	if hasPrev && next.size == prev.size && next.modTime.Equal(prev.modTime) {
		return next, false, true
	}
	return next, true, true
}

// refreshLogs đọc các dòng nhật ký gần nhất từ file log và chỉ yêu cầu vẽ lại khi dữ liệu thay đổi.
func (w *uiWindow) refreshLogs() {
	path, err := logFilePath()
	if err != nil {
		moduleLog("ui").Warn("không xác định được đường dẫn log để hiển thị", "err", err)
		return
	}

	w.logMu.Lock()
	next, changed, exists := logFileChanged(path, w.logStamp, w.hasLogStat)
	if !changed {
		w.logMu.Unlock()
		return
	}
	w.logStamp = next
	w.hasLogStat = exists
	w.logMu.Unlock()

	var entries []LogEntry
	if exists {
		entries = ReadRecentLogs(path, uiMaxLogEntries)
	}

	w.snapMu.Lock()
	if logEntriesEqual(w.logs, entries) {
		w.snapMu.Unlock()
		return
	}
	w.logs = entries
	w.snapMu.Unlock()
	w.postRefresh()
}

func (w *uiWindow) startBackgroundLoop() {
	go func() {
		w.applySnapshot(w.ctrl.ReloadLocal())
		w.refreshLogs()

		go func() {
			w.applySnapshot(w.ctrl.RefreshServer(w.ctx))
			w.refreshLogs()
		}()

		localTicker := time.NewTicker(uiLocalSyncInterval)
		defer localTicker.Stop()
		logTicker := time.NewTicker(uiLogSyncInterval)
		defer logTicker.Stop()
		serverTicker := time.NewTicker(usageAutoInterval)
		defer serverTicker.Stop()

		for {
			select {
			case <-w.ctx.Done():
				return
			case <-localTicker.C:
				w.applySnapshot(w.ctrl.ReloadLocal())
				w.refreshLogs()
			case <-logTicker.C:
				w.refreshLogs()
			case <-serverTicker.C:
				go func() {
					w.applySnapshot(w.ctrl.RefreshServer(w.ctx))
					w.refreshLogs()
				}()
			}
		}
	}()
}

func (w *uiWindow) isHitDisabled(id uiHitID, snap UISnapshot) bool {
	switch id {
	case hitPingBtn:
		return snap.Pinging
	case hitRefreshBtn:
		return snap.Refreshing
	case hitAgyGeminiPingBtn:
		return !snap.AgyAvailable || snap.AgyGemini.Pinging
	case hitAgy3PPingBtn:
		return !snap.AgyAvailable || snap.AgyThirdParty.Pinging
	default:
		return false
	}
}

func (w *uiWindow) isCursorHand(id uiHitID) bool {
	if !isInteractiveHit(id) {
		return false
	}
	snap, _ := w.currentState()
	return !w.isHitDisabled(id, snap)
}

func (w *uiWindow) onMouseMove(hwnd uintptr, lParam uintptr) {
	scale := dpiScale(w.dpi)
	x := float32(signedLoWord(lParam)) / scale
	y := float32(signedHiWord(lParam)) / scale
	w.lastMouseX = x
	w.lastMouseY = y

	if !w.trackingMouse {
		trackMouseLeave(hwnd)
		w.trackingMouse = true
	}

	if w.dragMainScroll {
		travel := w.layout.MainScrollTrack.H - w.layout.MainScrollThumb.H
		if travel > 0 && w.layout.MaxScrollY > 0 {
			delta := y - w.dragStartY
			next, _ := clampScroll(w.dragStartOff+(delta/travel)*w.layout.MaxScrollY, w.layout.ContentH, w.layout.ClientH)
			if next != w.scrollY {
				w.scrollY = next
				w.recomputeLayout()
				_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
			}
		}
		return
	}

	if w.dragLogScroll {
		travel := w.layout.LogScrollTrack.H - w.layout.LogScrollThumb.H
		if travel > 0 && w.layout.LogMaxScrollY > 0 {
			delta := y - w.dragStartY
			next, _ := clampScroll(w.dragStartOff+(delta/travel)*w.layout.LogMaxScrollY, w.layout.LogContentH, w.layout.LogsViewport.H)
			if next != w.logScrollY {
				w.logScrollY = next
				w.recomputeLayout()
				_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
			}
		}
		return
	}

	hit := hitTestLayout(&w.layout, x, y)
	if hit != w.hoveredID {
		w.hoveredID = hit
		_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
	}
}

func (w *uiWindow) onLButtonDown(hwnd uintptr, lParam uintptr) {
	scale := dpiScale(w.dpi)
	x := float32(signedLoWord(lParam)) / scale
	y := float32(signedHiWord(lParam)) / scale
	w.lastMouseX = x
	w.lastMouseY = y

	hit := hitTestLayout(&w.layout, x, y)
	if hit == hitNone {
		return
	}

	_, _, _ = procSetCapture.Call(hwnd)

	switch hit {
	case hitMainScrollThumb:
		w.dragMainScroll = true
		w.dragStartY = y
		w.dragStartOff = w.scrollY
		w.pressedID = hit
		_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		return

	case hitLogScrollThumb:
		w.dragLogScroll = true
		w.dragStartY = y
		w.dragStartOff = w.logScrollY
		w.pressedID = hit
		_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		return

	case hitMainScrollTrack:
		page := w.layout.ClientH * 0.85
		if y < w.layout.MainScrollThumb.Y {
			w.scrollY, _ = clampScroll(w.scrollY-page, w.layout.ContentH, w.layout.ClientH)
		} else if y > w.layout.MainScrollThumb.Y+w.layout.MainScrollThumb.H {
			w.scrollY, _ = clampScroll(w.scrollY+page, w.layout.ContentH, w.layout.ClientH)
		}
		w.recomputeLayout()
		_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		return
	}

	snap, _ := w.currentState()
	if w.isHitDisabled(hit, snap) {
		return
	}
	w.pressedID = hit
	_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
}

func (w *uiWindow) onLButtonUp(hwnd uintptr, lParam uintptr) {
	_, _, _ = procReleaseCapture.Call()

	wasDragging := w.dragMainScroll || w.dragLogScroll
	w.dragMainScroll = false
	w.dragLogScroll = false

	pressed := w.pressedID
	w.pressedID = hitNone

	scale := dpiScale(w.dpi)
	x := float32(signedLoWord(lParam)) / scale
	y := float32(signedHiWord(lParam)) / scale
	w.lastMouseX = x
	w.lastMouseY = y

	hit := hitTestLayout(&w.layout, x, y)
	w.hoveredID = hit

	if !wasDragging && pressed != hitNone && hit == pressed {
		w.activateHit(hit)
	}
	_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
}

func (w *uiWindow) onMouseWheel(hwnd uintptr, wParam uintptr) {
	delta := int16(hiWord(wParam))
	if delta == 0 {
		return
	}
	step := -float32(delta) / 120.0 * uiWheelStep

	if w.layout.LogsConsole.Contains(w.lastMouseX, w.lastMouseY) && w.layout.LogMaxScrollY > 0 {
		nextLog, _ := clampScroll(w.logScrollY+step, w.layout.LogContentH, w.layout.LogsViewport.H)
		if nextLog != w.logScrollY {
			w.logScrollY = nextLog
			w.recomputeLayout()
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
			return
		}
	}

	if w.layout.MaxScrollY > 0 {
		nextMain, _ := clampScroll(w.scrollY+step, w.layout.ContentH, w.layout.ClientH)
		if nextMain != w.scrollY {
			w.scrollY = nextMain
			w.recomputeLayout()
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 0)
		}
	}
}

func (w *uiWindow) activateHit(id uiHitID) {
	switch id {
	case hitThemeBtn:
		w.toggleTheme()
	case hitPingBtn:
		w.onPingClick()
	case hitRefreshBtn:
		w.onRefreshClick()
	case hitUsagePageBtn:
		w.onOpenUsagePage()
	case hitOpenLogBtn:
		w.onOpenLog()
	case hitAutostartCheck:
		w.onToggleAutostart()
	case hitAgyGeminiPingBtn:
		w.onAgyPingClick(AgyGroupGemini)
	case hitAgy3PPingBtn:
		w.onAgyPingClick(AgyGroupThirdParty)
	}
}

func (w *uiWindow) toggleTheme() {
	nextMode := ToggleThemeMode(w.themeMode)
	w.themeMode = nextMode
	setDarkTitleBar(w.hwnd, nextMode == ThemeDark)

	settingsPath := w.settingsPath
	go func() {
		if err := SaveUISettings(settingsPath, UISettings{Theme: nextMode}); err != nil {
			moduleLog("ui").Warn("không lưu được cài đặt giao diện", "path", settingsPath, "err", err)
		}
	}()
}

func (w *uiWindow) onPingClick() {
	w.snapMu.Lock()
	if w.snap.Pinging {
		w.snapMu.Unlock()
		return
	}
	w.snap.Pinging = true
	w.snapMu.Unlock()

	go func() {
		w.applySnapshot(w.ctrl.PingNow(w.ctx))
		w.refreshLogs()
	}()
}

func (w *uiWindow) onAgyPingClick(group AgyGroup) {
	w.snapMu.Lock()
	if !w.snap.AgyAvailable {
		w.snapMu.Unlock()
		return
	}
	if group == AgyGroupThirdParty {
		if w.snap.AgyThirdParty.Pinging {
			w.snapMu.Unlock()
			return
		}
		w.snap.AgyThirdParty.Pinging = true
	} else {
		if w.snap.AgyGemini.Pinging {
			w.snapMu.Unlock()
			return
		}
		w.snap.AgyGemini.Pinging = true
	}
	w.snapMu.Unlock()

	go func() {
		w.applySnapshot(w.ctrl.PingAgyNow(w.ctx, group))
		w.refreshLogs()
	}()
}

func (w *uiWindow) onRefreshClick() {
	w.snapMu.Lock()
	if w.snap.Refreshing {
		w.snapMu.Unlock()
		return
	}
	w.snap.Refreshing = true
	w.snapMu.Unlock()

	go func() {
		w.applySnapshot(w.ctrl.RefreshServer(w.ctx))
		w.refreshLogs()
	}()
}

func (w *uiWindow) onOpenUsagePage() {
	go func() {
		if err := openWithShell(usageURL); err != nil {
			moduleLog("ui").Error("không mở được trang usage", "url", usageURL, "err", err)
		}
	}()
}

func (w *uiWindow) onOpenLog() {
	go func() {
		path, err := logFilePath()
		if err != nil {
			moduleLog("ui").Error("không xác định được đường dẫn log", "err", err)
			return
		}
		// Dùng notepad để đảm bảo mở được file .log dù máy chưa gán ứng dụng mặc định.
		cmd := exec.Command("notepad.exe", path)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: false}
		if err := cmd.Start(); err != nil {
			moduleLog("ui").Error("không mở được file log", "path", path, "err", err)
		}
	}()
}

func (w *uiWindow) onToggleAutostart() {
	w.snapMu.Lock()
	next := !w.snap.Autostart
	w.snap.Autostart = next
	w.snapMu.Unlock()

	go func() {
		w.applySnapshot(w.ctrl.SetAutostart(next))
		w.refreshLogs()
	}()
}

// onPaint vẽ toàn bộ giao diện lên backBuffer rồi Present ra HDC cửa sổ (0 flicker).
func (w *uiWindow) onPaint(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	var rc winRect
	_, _, _ = procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	physW := rc.Right - rc.Left
	physH := rc.Bottom - rc.Top
	if physW <= 0 || physH <= 0 {
		return
	}

	if err := w.backBuf.Ensure(hdc, physW, physH); err != nil {
		moduleLog("ui").Error("không cấp phát được backBuffer", "err", err)
		return
	}
	if w.fonts == nil {
		w.fonts = newGdipFontSet(w.backBuf.memDC, w.dpi)
	}

	g, err := newGdipGraphics(w.backBuf.memDC)
	if err != nil {
		moduleLog("ui").Error("không tạo được GDI+ Graphics", "err", err)
		return
	}
	defer g.Close()

	snap, logs := w.currentState()
	scale := dpiScale(w.dpi)
	w.clientW = float32(physW) / scale
	w.clientH = float32(physH) / scale
	w.layout = computeUILayout(w.clientW, w.clientH, w.scrollY, w.logScrollY, len(logs))
	w.scrollY = w.layout.ScrollY
	w.logScrollY = w.layout.LogScrollY

	r := &uiRenderer{
		w:     w,
		g:     g,
		fonts: w.fonts,
		p:     paletteFor(w.themeMode),
		scale: scale,
	}

	g.Clear(r.p.Canvas)
	r.drawHeader(snap)
	r.drawNoticeBar(snap)
	r.drawUsagePanel(snap)
	r.drawSessionPanel(snap)
	r.drawAntigravityPanel(snap)
	r.drawActionsPanel(snap)
	r.drawLogsPanel(logs)
	r.drawFooter(snap)
	r.drawMainScrollbar()

	w.backBuf.Present(hdc)
}

type uiBtnVariant int

const (
	btnFilled uiBtnVariant = iota
	btnOutlined
	btnTonal
)

type uiRenderer struct {
	w     *uiWindow
	g     *gdipGraphics
	fonts *gdipFontSet
	p     uiPalette
	scale float32
}

func (r *uiRenderer) s(v float32) float32 {
	return v * r.scale
}

func (r *uiRenderer) fillRect(rc uiRect, c UIColor) {
	if rc.IsEmpty() {
		return
	}
	r.g.FillRect(r.s(rc.X), r.s(rc.Y), r.s(rc.W), r.s(rc.H), c)
}

func (r *uiRenderer) fillRoundRect(rc uiRect, radius float32, c UIColor) {
	if rc.IsEmpty() {
		return
	}
	r.g.FillRoundRect(r.s(rc.X), r.s(rc.Y), r.s(rc.W), r.s(rc.H), r.s(radius), c)
}

func (r *uiRenderer) strokeRoundRect(rc uiRect, radius, strokeW float32, c UIColor) {
	if rc.IsEmpty() {
		return
	}
	sw := r.s(strokeW)
	if sw < 1 {
		sw = 1
	}
	r.g.StrokeRoundRect(r.s(rc.X), r.s(rc.Y), r.s(rc.W), r.s(rc.H), r.s(radius), sw, c)
}

func (r *uiRenderer) drawCard(rc uiRect) {
	r.fillRoundRect(rc, 12, r.p.Surface)
	r.strokeRoundRect(rc, 12, 1, r.p.Border)
}

func (r *uiRenderer) drawText(text string, rc uiRect, style gdipFontStyle, c UIColor, align int, ellipsis bool) {
	if text == "" || rc.IsEmpty() {
		return
	}
	r.g.DrawText(text, r.s(rc.X), r.s(rc.Y), r.s(rc.W), r.s(rc.H), r.fonts.Font(style), c, align, ellipsis)
}

func (r *uiRenderer) measureTextCached(style gdipFontStyle, text string) float32 {
	key := textWidthKey{style: style, text: text}
	if w, ok := r.w.widthCache[key]; ok {
		return w
	}
	if len(r.w.widthCache) >= uiWidthCacheLimit {
		clear(r.w.widthCache)
	}
	width := r.g.MeasureTextWidth(text, r.fonts.Font(style))
	r.w.widthCache[key] = width
	return width
}

func (r *uiRenderer) drawHeader(snap UISnapshot) {
	l := &r.w.layout
	r.drawText(uiWindowTitle, l.Title, fontTitle, r.p.TextPrimary, textAlignLeft, true)

	verText := version
	if verText != "" && !strings.HasPrefix(verText, "v") && verText != "dev" {
		verText = "v" + verText
	}
	if !l.VersionBadge.IsEmpty() {
		r.fillRoundRect(l.VersionBadge, 6, r.p.SurfaceSubtle)
		r.strokeRoundRect(l.VersionBadge, 6, 1, r.p.Border)
		r.drawText(verText, l.VersionBadge, fontSmall, r.p.TextSecondary, textAlignCenter, true)
	}

	statusText := "Chế độ cửa sổ độc lập"
	if snap.TrayRunning {
		statusText = "Khay hệ thống đang chạy"
	}
	r.drawText(statusText, l.StatusLine, fontSmall, r.p.TextSecondary, textAlignLeft, true)

	themeLabel := "Chế độ sáng"
	if r.w.themeMode == ThemeLight {
		themeLabel = "Chế độ tối"
	}
	r.drawButton(l.ThemeBtn, hitThemeBtn, themeLabel, btnOutlined, false, fontSmallBold)
}

func (r *uiRenderer) drawNoticeBar(snap UISnapshot) {
	l := &r.w.layout
	bg := r.p.SurfaceSubtle
	border := r.p.Border
	fg := r.p.TextPrimary
	if snap.NoticeIsError {
		bg = r.p.ErrorBg
		border = r.p.ErrorBorder
		fg = r.p.ErrorText
	}
	r.fillRoundRect(l.NoticeBar, 10, bg)
	r.strokeRoundRect(l.NoticeBar, 10, 1, border)

	text := snap.NoticeText
	if text == "" {
		text = "Sẵn sàng · Tự động theo dõi phiên 5 giờ"
	}
	r.drawText(text, l.NoticeText, fontSmall, fg, textAlignLeft, false)
}

func (r *uiRenderer) drawUsagePanel(snap UISnapshot) {
	l := &r.w.layout
	r.drawCard(l.UsagePanel)
	r.drawText("Claude Code · Giới hạn sử dụng", l.UsageTitle, fontSection, r.p.TextSecondary, textAlignLeft, true)

	r.drawQuotaPie(l.ClaudeFivePie, "Phiên 5 giờ", snap.FiveHourValue, snap.FiveHourPercent, snap.FiveHourOK, snap.FiveHourMeta)
	r.fillRect(l.UsageDivider, r.p.Divider)
	r.drawQuotaPie(l.ClaudeWeekPie, "Hạn mức tuần", snap.WeekValue, snap.WeekPercent, snap.WeekOK, snap.WeekMeta)
}

func (r *uiRenderer) drawQuotaPie(pie uiPieLayout, title, val string, pct float64, ok bool, meta string) {
	cx := r.s(pie.Circle.X + pie.Circle.W/2)
	cy := r.s(pie.Circle.Y + pie.Circle.H/2)
	outerR := r.s(min32(pie.Circle.W, pie.Circle.H) / 2)
	innerR := outerR - r.s(13)
	if innerR < 0 {
		innerR = 0
	}

	r.g.FillDonutArc(cx, cy, outerR, innerR, 0, 360, r.p.Track)
	progress := ClampProgress(pct, ok)
	if progress > 0 {
		arcColor := usageStatusColor(pct, ok, r.p)
		r.g.FillDonutArc(cx, cy, outerR, innerR, -90, float32(progress*360), arcColor)
	}

	if val == "" {
		val = "--"
	}
	valColor := r.p.TextPrimary
	if !ok {
		valColor = r.p.TextMuted
	}
	r.drawText(val, pie.Circle, fontPieVal, valColor, textAlignCenter, true)
	r.drawText(title, pie.Title, fontBodyBold, r.p.TextPrimary, textAlignCenter, true)
	r.drawText(meta, pie.Meta, fontSmall, r.p.TextSecondary, textAlignCenter, false)
}

func (r *uiRenderer) drawSessionPanel(snap UISnapshot) {
	l := &r.w.layout
	r.drawCard(l.SessionPanel)
	r.drawText("Phiên & Lịch tự động", l.SessionTitle, fontSection, r.p.TextSecondary, textAlignLeft, true)
	r.drawKVRow(l.SessionLocalRow, "Token phiên hiện tại", snap.LocalUsageText)
	r.drawKVRow(l.SessionNextRow, "Tự mở phiên tiếp lúc", snap.NextPingText)
	r.drawKVRow(l.SessionLastRow, "Lần mở phiên gần nhất", snap.LastPingText)
}

func (r *uiRenderer) drawKVRow(row uiKVLayout, label, value string) {
	r.drawText(label, row.Label, fontBody, r.p.TextSecondary, textAlignLeft, true)
	if value == "" {
		value = "--"
	}
	r.drawText(value, row.Value, fontBodyBold, r.p.TextPrimary, textAlignRight, true)
}

func (r *uiRenderer) drawAntigravityPanel(snap UISnapshot) {
	l := &r.w.layout
	r.drawCard(l.AgyPanel)
	r.drawText("Antigravity CLI", l.AgyTitle, fontSection, r.p.TextSecondary, textAlignLeft, true)

	agyNotice := snap.AgyNoticeText
	if agyNotice == "" {
		if snap.AgyAvailable {
			agyNotice = "Sẵn sàng · Tự động theo dõi Gemini & Claude/GPT"
		} else {
			agyNotice = noteAgyNotFound
		}
	}
	r.drawText(agyNotice, l.AgyNotice, fontSmall, r.p.TextSecondary, textAlignLeft, false)

	r.drawAgyGroup(l.AgyGemini, "Gemini Models", "Mở phiên Gemini", hitAgyGeminiPingBtn, snap.AgyGemini, snap.AgyAvailable)
	r.fillRect(l.AgySep, r.p.Divider)
	r.drawAgyGroup(l.AgyThirdParty, "Claude & GPT", "Mở phiên Claude/GPT", hitAgy3PPingBtn, snap.AgyThirdParty, snap.AgyAvailable)
}

func (r *uiRenderer) drawAgyGroup(
	gl uiAgyGroupLayout,
	title, defaultBtnLabel string,
	btnID uiHitID,
	gs AgyGroupUISnapshot,
	available bool,
) {
	r.drawText(title, gl.Title, fontBodyBold, r.p.TextPrimary, textAlignLeft, true)

	btnLabel := defaultBtnLabel
	if gs.Pinging {
		btnLabel = "Đang mở phiên..."
	}
	r.drawButton(gl.PingBtn, btnID, btnLabel, btnOutlined, !available || gs.Pinging, fontSmallBold)

	r.drawQuotaPie(gl.FivePie, "Phiên 5 giờ", gs.FiveHourValue, gs.FiveHourPercent, gs.FiveHourOK, gs.FiveHourMeta)
	r.fillRect(gl.Divider, r.p.Divider)
	r.drawQuotaPie(gl.WeekPie, "Hạn mức tuần", gs.WeekValue, gs.WeekPercent, gs.WeekOK, gs.WeekMeta)

	r.drawKVRow(gl.NextRow, "Tự mở phiên tiếp", gs.NextPingText)
	r.drawKVRow(gl.LastRow, "Lần mở gần nhất", gs.LastPingText)
}

func (r *uiRenderer) drawActionsPanel(snap UISnapshot) {
	l := &r.w.layout
	r.drawCard(l.ActionsPanel)

	pingLabel := "Mở phiên ngay"
	if snap.Pinging {
		pingLabel = "Đang mở phiên..."
	}
	r.drawButton(l.PingBtn, hitPingBtn, pingLabel, btnFilled, snap.Pinging, fontBodyBold)

	refreshLabel := "Làm mới"
	if snap.Refreshing {
		refreshLabel = "Đang làm mới..."
	}
	r.drawButton(l.RefreshBtn, hitRefreshBtn, refreshLabel, btnOutlined, snap.Refreshing, fontBodyBold)

	r.drawButton(l.UsagePageBtn, hitUsagePageBtn, "Trang Usage (claude.ai)", btnTonal, false, fontSmallBold)
	r.drawButton(l.OpenLogBtn, hitOpenLogBtn, "Xem log", btnTonal, false, fontSmallBold)

	r.fillRect(l.ActionsSep, r.p.Divider)
	r.drawAutostartCheckbox(l.AutostartBox, l.AutostartLabel, snap.Autostart)
}

func (r *uiRenderer) drawAutostartCheckbox(box, label uiRect, checked bool) {
	hovered := r.w.hoveredID == hitAutostartCheck
	if checked {
		bg := r.p.Accent
		if hovered {
			bg = r.p.AccentHover
		}
		r.fillRoundRect(box, 4, bg)
		r.g.FillCheckmark(r.s(box.X), r.s(box.Y), r.s(min32(box.W, box.H)), r.p.AccentText)
	} else {
		bg := r.p.Surface
		if hovered {
			bg = r.p.SurfaceHover
		}
		r.fillRoundRect(box, 4, bg)
		border := r.p.Border
		if hovered {
			border = r.p.Accent
		}
		r.strokeRoundRect(box, 4, 1.5, border)
	}
	r.drawText("Tự chạy khi bật máy", label, fontBody, r.p.TextPrimary, textAlignLeft, true)
}

func (r *uiRenderer) drawButton(rc uiRect, id uiHitID, label string, variant uiBtnVariant, disabled bool, style gdipFontStyle) {
	if rc.IsEmpty() {
		return
	}
	hovered := !disabled && r.w.hoveredID == id
	pressed := !disabled && r.w.pressedID == id

	var bg, border, fg UIColor
	hasBorder := false

	switch variant {
	case btnFilled:
		if disabled {
			bg = r.p.Accent.WithAlpha(115)
			fg = r.p.AccentText.WithAlpha(190)
		} else if pressed {
			bg = r.p.AccentHover.WithAlpha(220)
			fg = r.p.AccentText
		} else if hovered {
			bg = r.p.AccentHover
			fg = r.p.AccentText
		} else {
			bg = r.p.Accent
			fg = r.p.AccentText
		}

	case btnOutlined:
		hasBorder = true
		if disabled {
			bg = r.p.SurfaceSubtle
			border = r.p.Border
			fg = r.p.TextMuted
		} else if pressed {
			bg = r.p.SurfaceSubtle
			border = r.p.Accent
			fg = r.p.TextPrimary
		} else if hovered {
			bg = r.p.SurfaceHover
			border = r.p.Border
			fg = r.p.TextPrimary
		} else {
			bg = r.p.Surface
			border = r.p.Border
			fg = r.p.TextPrimary
		}

	case btnTonal:
		if disabled {
			bg = r.p.SurfaceSubtle
			fg = r.p.TextMuted
		} else if pressed {
			bg = r.p.SurfaceHover
			fg = r.p.TextPrimary
		} else if hovered {
			bg = r.p.ButtonTonalHover
			fg = r.p.TextPrimary
		} else {
			bg = r.p.ButtonTonalBg
			fg = r.p.TextPrimary
		}
	}

	r.fillRoundRect(rc, 8, bg)
	if hasBorder {
		r.strokeRoundRect(rc, 8, 1, border)
	}
	r.drawText(label, rc, style, fg, textAlignCenter, true)
}

func (r *uiRenderer) drawLogsPanel(logs []LogEntry) {
	l := &r.w.layout
	r.drawCard(l.LogsPanel)
	r.drawText("Nhật ký hoạt động", l.LogsTitle, fontSection, r.p.TextSecondary, textAlignLeft, true)
	r.drawText("Mới nhất ở trên", l.LogsHint, fontSmall, r.p.TextMuted, textAlignRight, true)

	r.fillRoundRect(l.LogsConsole, 8, r.p.SurfaceSubtle)
	r.strokeRoundRect(l.LogsConsole, 8, 1, r.p.Border)

	vp := l.LogsViewport
	if !vp.IsEmpty() {
		r.g.SetClip(
			int32(math.Floor(float64(r.s(vp.X)))),
			int32(math.Floor(float64(r.s(vp.Y)))),
			int32(math.Ceil(float64(r.s(vp.W)))),
			int32(math.Ceil(float64(r.s(vp.H)))),
		)

		if len(logs) == 0 {
			r.drawText("Chưa có nhật ký nào", vp, fontSmall, r.p.TextMuted, textAlignCenter, true)
		} else {
			start, end := visibleLogRange(len(logs), l.LogScrollY, vp.H)
			gapPhys := r.s(logColGap)
			rightEdgePhys := r.s(vp.X + vp.W)
			rowHPhys := r.s(uiLogsRowH)
			monoFont := r.fonts.Font(fontMono)
			monoBoldFont := r.fonts.Font(fontMonoBold)

			for i := start; i < end; i++ {
				entry := logs[i]
				rowYPhys := r.s(vp.Y + float32(i)*uiLogsRowH - l.LogScrollY)
				curX := r.s(vp.X)

				if entry.Time != "" && curX < rightEdgePhys {
					wPhys := r.measureTextCached(fontMono, entry.Time)
					r.g.DrawText(entry.Time, curX, rowYPhys, wPhys+4, rowHPhys, monoFont, r.p.TextMuted, textAlignLeft, true)
					curX += wPhys + gapPhys
				}

				lvlText := string(entry.Level)
				if lvlText != "" && curX < rightEdgePhys {
					wPhys := r.measureTextCached(fontMonoBold, lvlText)
					r.g.DrawText(lvlText, curX, rowYPhys, wPhys+4, rowHPhys, monoBoldFont, logLevelColor(entry.Level, r.p), textAlignLeft, true)
					curX += wPhys + gapPhys
				}

				if entry.Module != "" && curX < rightEdgePhys {
					modText := "[" + entry.Module + "]"
					wPhys := r.measureTextCached(fontMono, modText)
					r.g.DrawText(modText, curX, rowYPhys, wPhys+4, rowHPhys, monoFont, r.p.Accent, textAlignLeft, true)
					curX += wPhys + gapPhys
				}

				remW := rightEdgePhys - curX
				if entry.Message != "" && remW > 4 {
					r.g.DrawText(entry.Message, curX, rowYPhys, remW, rowHPhys, monoFont, logMessageColor(entry.Level, r.p), textAlignLeft, true)
				}
			}
		}

		r.g.ResetClip()
	}

	if !l.LogScrollThumb.IsEmpty() {
		thumbColor := r.p.ScrollThumb
		if r.w.dragLogScroll || r.w.hoveredID == hitLogScrollThumb {
			thumbColor = r.p.ScrollThumbHover
		}
		r.fillRoundRect(l.LogScrollThumb, l.LogScrollThumb.W/2, thumbColor)
	}
}

func (r *uiRenderer) drawFooter(snap UISnapshot) {
	l := &r.w.layout
	updated := snap.UpdatedAt
	if updated == "" {
		updated = "Chưa cập nhật"
	}
	r.drawText(updated, l.FooterUpdated, fontSmall, r.p.TextMuted, textAlignLeft, true)
	r.drawText("Đóng cửa sổ vẫn giữ khay hệ thống", l.FooterHint, fontSmall, r.p.TextMuted, textAlignRight, true)
}

func (r *uiRenderer) drawMainScrollbar() {
	l := &r.w.layout
	if l.MainScrollThumb.IsEmpty() {
		return
	}
	thumbColor := r.p.ScrollThumb
	if r.w.dragMainScroll || r.w.hoveredID == hitMainScrollThumb {
		thumbColor = r.p.ScrollThumbHover
	}
	r.fillRoundRect(l.MainScrollThumb, l.MainScrollThumb.W/2, thumbColor)
}
