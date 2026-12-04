package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/gogpu/gogpu"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/core/button"
	"github.com/gogpu/ui/core/checkbox"
	"github.com/gogpu/ui/core/progress"
	"github.com/gogpu/ui/core/scrollview"
	"github.com/gogpu/ui/desktop"
	"github.com/gogpu/ui/geometry"
	"github.com/gogpu/ui/primitives"
	"github.com/gogpu/ui/state"
	"github.com/gogpu/ui/theme/material3"
	"github.com/gogpu/ui/widget"
	"golang.org/x/sys/windows"
)

const (
	uiWindowTitle       = "Claude Keeper"
	uiInstanceMutexName = "Local\\claude-keeper-ui-instance"
	uiSettingsFileName  = "ui_settings.json"
	uiWindowWidth       = 540
	uiWindowHeight      = 820
	uiLocalSyncInterval = 15 * time.Second
	uiLogSyncInterval   = 5 * time.Second
	uiMaxLogEntries     = 40
	swRestore           = 9
)

var (
	user32DLL               = windows.NewLazySystemDLL("user32.dll")
	procFindWindowW         = user32DLL.NewProc("FindWindowW")
	procShowWindow          = user32DLL.NewProc("ShowWindow")
	procSetForegroundWindow = user32DLL.NewProc("SetForegroundWindow")
)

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

// bringExistingUIToFront khôi phục và đưa cửa sổ UI đang mở lên trước.
func bringExistingUIToFront(title string) {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	hwnd, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(titlePtr)))
	if hwnd == 0 {
		return
	}
	_, _, _ = procShowWindow.Call(hwnd, swRestore)
	_, _, _ = procSetForegroundWindow.Call(hwnd)
}

// thresholdPiePainter vẽ biểu đồ tròn (donut/pie chart) đổi màu cung theo ngưỡng sử dụng
// và hiển thị % đậm ngay chính giữa tâm.
type thresholdPiePainter struct {
	valSig  state.Signal[string]
	okSig   state.Signal[bool]
	palette uiPalette
}

func (p thresholdPiePainter) PaintProgress(canvas widget.Canvas, ps progress.PaintState) {
	if ps.Bounds.IsEmpty() {
		return
	}
	ok := p.okSig.Get()
	arcColor := usageStatusColor(ps.Value*100, ok, p.palette)
	ps.ColorScheme = progress.ProgressColorScheme{
		Indicator:         arcColor,
		Track:             p.palette.Track,
		Label:             p.palette.TextPrimary,
		DisabledIndicator: p.palette.TextMuted,
		DisabledTrack:     p.palette.Track,
	}
	ps.ShowLabel = false
	progress.DefaultPainter{}.PaintProgress(canvas, ps)

	label := p.valSig.Get()
	if label == "" {
		label = "--"
	}
	labelColor := p.palette.TextPrimary
	if !ok {
		labelColor = p.palette.TextMuted
	}
	center := ps.Center
	if ps.Radius <= 0 {
		center, _ = progress.ComputeCenterRadius(ps)
	}
	box := geometry.NewRect(
		center.X-ps.Diameter/2,
		center.Y-ps.Diameter/2,
		ps.Diameter,
		ps.Diameter,
	)
	canvas.DrawText(label, box, 18, labelColor, true, widget.TextAlignCenter)
}

type agyGroupSignals struct {
	fiveVal      state.Signal[string]
	fivePct      state.Signal[float64]
	fiveOK       state.Signal[bool]
	fiveMeta     state.Signal[string]
	weekVal      state.Signal[string]
	weekPct      state.Signal[float64]
	weekOK       state.Signal[bool]
	weekMeta     state.Signal[string]
	nextPing     state.Signal[string]
	lastPing     state.Signal[string]
	pingLabel    state.Signal[string]
	pingDisabled state.Signal[bool]
	defaultLabel string
}

func newAgyGroupSignals(defaultLabel string) agyGroupSignals {
	return agyGroupSignals{
		fiveVal:      state.NewSignal("--"),
		fivePct:      state.NewSignal(0.0),
		fiveOK:       state.NewSignal(false),
		fiveMeta:     state.NewSignal(""),
		weekVal:      state.NewSignal("--"),
		weekPct:      state.NewSignal(0.0),
		weekOK:       state.NewSignal(false),
		weekMeta:     state.NewSignal(""),
		nextPing:     state.NewSignal("--:--"),
		lastPing:     state.NewSignal("--"),
		pingLabel:    state.NewSignal(defaultLabel),
		pingDisabled: state.NewSignal(false),
		defaultLabel: defaultLabel,
	}
}

func (g *agyGroupSignals) apply(snap AgyGroupUISnapshot, available bool) {
	g.fiveVal.Set(snap.FiveHourValue)
	g.fivePct.Set(ClampProgress(snap.FiveHourPercent, snap.FiveHourOK))
	g.fiveOK.Set(snap.FiveHourOK)
	g.fiveMeta.Set(snap.FiveHourMeta)

	g.weekVal.Set(snap.WeekValue)
	g.weekPct.Set(ClampProgress(snap.WeekPercent, snap.WeekOK))
	g.weekOK.Set(snap.WeekOK)
	g.weekMeta.Set(snap.WeekMeta)

	g.nextPing.Set(snap.NextPingText)
	g.lastPing.Set(snap.LastPingText)

	if snap.Pinging {
		g.pingLabel.Set("Đang mở phiên...")
	} else {
		g.pingLabel.Set(g.defaultLabel)
	}
	g.pingDisabled.Set(snap.Pinging || !available)
}

// uiSignals gom toàn bộ reactive signal của cửa sổ để cập nhật an toàn từ goroutine nền.
type uiSignals struct {
	trayStatus      state.Signal[string]
	notice          state.Signal[string]
	fiveVal         state.Signal[string]
	fivePct         state.Signal[float64]
	fiveOK          state.Signal[bool]
	fiveMeta        state.Signal[string]
	weekVal         state.Signal[string]
	weekPct         state.Signal[float64]
	weekOK          state.Signal[bool]
	weekMeta        state.Signal[string]
	localUsage      state.Signal[string]
	nextPing        state.Signal[string]
	lastPing        state.Signal[string]
	pingLabel       state.Signal[string]
	pingDisabled    state.Signal[bool]
	refreshLabel    state.Signal[string]
	refreshDisabled state.Signal[bool]
	autostart       state.Signal[bool]
	updatedAt       state.Signal[string]
	logs            state.Signal[[]LogEntry]
	agyNotice       state.Signal[string]
	agyGemini       agyGroupSignals
	agyThirdParty   agyGroupSignals
}

func newUISignals(snap UISnapshot) *uiSignals {
	s := &uiSignals{
		trayStatus:      state.NewSignal(""),
		notice:          state.NewSignal(""),
		fiveVal:         state.NewSignal("--"),
		fivePct:         state.NewSignal(0.0),
		fiveOK:          state.NewSignal(false),
		fiveMeta:        state.NewSignal(""),
		weekVal:         state.NewSignal("--"),
		weekPct:         state.NewSignal(0.0),
		weekOK:          state.NewSignal(false),
		weekMeta:        state.NewSignal(""),
		localUsage:      state.NewSignal("--"),
		nextPing:        state.NewSignal("--:--"),
		lastPing:        state.NewSignal("--"),
		pingLabel:       state.NewSignal("Mở phiên ngay"),
		pingDisabled:    state.NewSignal(false),
		refreshLabel:    state.NewSignal("Làm mới"),
		refreshDisabled: state.NewSignal(false),
		autostart:       state.NewSignal(false),
		updatedAt:       state.NewSignal(""),
		logs:            state.NewSignal([]LogEntry(nil)),
		agyNotice:       state.NewSignal(""),
		agyGemini:       newAgyGroupSignals("Mở phiên Gemini"),
		agyThirdParty:   newAgyGroupSignals("Mở phiên Claude/GPT"),
	}
	s.apply(snap)
	return s
}

func (s *uiSignals) apply(snap UISnapshot) {
	if snap.TrayRunning {
		s.trayStatus.Set("Khay hệ thống đang chạy")
	} else {
		s.trayStatus.Set("Chế độ cửa sổ độc lập")
	}

	if snap.NoticeText != "" {
		s.notice.Set(snap.NoticeText)
	} else {
		s.notice.Set("Sẵn sàng · Tự động theo dõi phiên 5 giờ")
	}

	s.fiveVal.Set(snap.FiveHourValue)
	s.fivePct.Set(ClampProgress(snap.FiveHourPercent, snap.FiveHourOK))
	s.fiveOK.Set(snap.FiveHourOK)
	s.fiveMeta.Set(snap.FiveHourMeta)

	s.weekVal.Set(snap.WeekValue)
	s.weekPct.Set(ClampProgress(snap.WeekPercent, snap.WeekOK))
	s.weekOK.Set(snap.WeekOK)
	s.weekMeta.Set(snap.WeekMeta)

	s.localUsage.Set(snap.LocalUsageText)
	s.nextPing.Set(snap.NextPingText)
	s.lastPing.Set(snap.LastPingText)

	if snap.Pinging {
		s.pingLabel.Set("Đang mở phiên...")
	} else {
		s.pingLabel.Set("Mở phiên ngay")
	}
	s.pingDisabled.Set(snap.Pinging)

	if snap.Refreshing {
		s.refreshLabel.Set("Đang làm mới...")
	} else {
		s.refreshLabel.Set("Làm mới")
	}
	s.refreshDisabled.Set(snap.Refreshing)

	s.autostart.Set(snap.Autostart)
	if snap.UpdatedAt != "" {
		s.updatedAt.Set(snap.UpdatedAt)
	} else {
		s.updatedAt.Set("Chưa cập nhật")
	}

	if snap.AgyNoticeText != "" {
		s.agyNotice.Set(snap.AgyNoticeText)
	} else if snap.AgyAvailable {
		s.agyNotice.Set("Sẵn sàng · Tự động theo dõi Gemini & Claude/GPT")
	} else {
		s.agyNotice.Set(noteAgyNotFound)
	}
	s.agyGemini.apply(snap.AgyGemini, snap.AgyAvailable)
	s.agyThirdParty.apply(snap.AgyThirdParty, snap.AgyAvailable)
}

// uiWindow giữ trạng thái runtime của cửa sổ desktop gogpu/ui.
type uiWindow struct {
	ctx          context.Context
	settingsPath string
	ctrl         *UIController
	sigs         *uiSignals
	gogpuApp     *gogpu.App
	uiApp        *app.App

	themeMu   sync.Mutex
	themeMode ThemeMode

	logMu      sync.Mutex
	logStamp   logFileStamp
	hasLogStat bool
}

type logFileStamp struct {
	size    int64
	modTime time.Time
}

// configureUIRuntime ưu tiên CPU AnalyticFiller (256-level AA) và vector text.
// Mặc định DX12: đo thực tế ~118MB WS so với ~228MB khi tự chọn (Vulkan) hoặc ~151MB (GLES).
// Không dùng software (present lỗi "wgpu: resource already released") và không siết GOGC
// (không giảm RAM đo được, chỉ gây giật khi thao tác nút).
// Giữ nguyên nếu người dùng đã chủ động đặt biến môi trường.
func configureUIRuntime() {
	if os.Getenv("GOGPU_GRAPHICS_API") == "" {
		_ = os.Setenv("GOGPU_GRAPHICS_API", "dx12")
	}
	if os.Getenv("GOGPU_RENDER_MODE") == "" {
		_ = os.Setenv("GOGPU_RENDER_MODE", "cpu")
	}
	if os.Getenv("GOGPU_TEXT_MODE") == "" {
		_ = os.Setenv("GOGPU_TEXT_MODE", "vector")
	}
}

// runUIApp khởi chạy cửa sổ desktop cho claude-keeper và chặn đến khi cửa sổ đóng.
func runUIApp(dir string, store *StateStore, usage *UsageClient, agyGeminiStore, agy3PStore *StateStore, agyUsage *AgyUsageClient) {
	log := moduleLog("ui")
	configureUIRuntime()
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
	m3, uiTheme := buildMaterialTheme(mode)

	gogpuApp := gogpu.NewApp(gogpu.DefaultConfig().
		WithTitle(uiWindowTitle).
		WithSize(uiWindowWidth, uiWindowHeight))
	uiApp := app.New(
		app.WithWindowProvider(gogpuApp),
		app.WithPlatformProvider(gogpuApp),
		app.WithEventSource(gogpuApp.EventSource()),
		app.WithTheme(uiTheme),
	)

	w := &uiWindow{
		ctx:          ctx,
		settingsPath: settingsPath,
		ctrl:         ctrl,
		sigs:         newUISignals(ctrl.Snapshot()),
		gogpuApp:     gogpuApp,
		uiApp:        uiApp,
		themeMode:    mode,
	}
	uiApp.SetRoot(w.buildRoot(mode, m3))

	w.startBackgroundLoop()
	log.Info("cửa sổ UI khởi động", "theme", mode)

	if err := desktop.Run(gogpuApp, uiApp); err != nil {
		log.Error("cửa sổ UI thoát với lỗi", "err", err)
	}
	cancel()
	log.Info("cửa sổ UI đã đóng")
}

func (w *uiWindow) applySnapshot(snap UISnapshot) {
	w.sigs.apply(snap)
	w.gogpuApp.RequestRedraw()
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

// refreshLogs đọc các dòng nhật ký gần nhất từ file log và chỉ cập nhật/redraw khi file thay đổi.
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
	w.sigs.logs.Set(entries)
	if w.gogpuApp != nil {
		w.gogpuApp.RequestRedraw()
	}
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

// toggleTheme đổi Dark/Light trên UI thread, lưu cấu hình và dựng lại widget tree.
func (w *uiWindow) toggleTheme() {
	w.themeMu.Lock()
	nextMode := ToggleThemeMode(w.themeMode)
	w.themeMode = nextMode
	w.themeMu.Unlock()

	if err := SaveUISettings(w.settingsPath, UISettings{Theme: nextMode}); err != nil {
		moduleLog("ui").Warn("không lưu được cài đặt giao diện", "path", w.settingsPath, "err", err)
	}

	m3, uiTheme := buildMaterialTheme(nextMode)
	w.uiApp.SetTheme(uiTheme)
	w.uiApp.SetRoot(w.buildRoot(nextMode, m3))
	w.gogpuApp.RequestRedraw()
}

func (w *uiWindow) onPingClick() {
	if w.sigs.pingDisabled.Get() {
		return
	}
	w.sigs.pingDisabled.Set(true)
	w.sigs.pingLabel.Set("Đang mở phiên...")
	w.gogpuApp.RequestRedraw()

	go func() {
		w.applySnapshot(w.ctrl.PingNow(w.ctx))
		w.refreshLogs()
	}()
}

func (w *uiWindow) onAgyPingClick(group AgyGroup) {
	sigs := &w.sigs.agyGemini
	if group == AgyGroupThirdParty {
		sigs = &w.sigs.agyThirdParty
	}
	if sigs.pingDisabled.Get() {
		return
	}
	sigs.pingDisabled.Set(true)
	sigs.pingLabel.Set("Đang mở phiên...")
	w.gogpuApp.RequestRedraw()

	go func() {
		w.applySnapshot(w.ctrl.PingAgyNow(w.ctx, group))
		w.refreshLogs()
	}()
}

func (w *uiWindow) onRefreshClick() {
	if w.sigs.refreshDisabled.Get() {
		return
	}
	w.sigs.refreshDisabled.Set(true)
	w.sigs.refreshLabel.Set("Đang làm mới...")
	w.gogpuApp.RequestRedraw()

	go func() {
		w.applySnapshot(w.ctrl.RefreshServer(w.ctx))
		w.refreshLogs()
	}()
}

func (w *uiWindow) onOpenUsagePage() {
	if err := openWithShell(usageURL); err != nil {
		moduleLog("ui").Error("không mở được trang usage", "url", usageURL, "err", err)
	}
}

func (w *uiWindow) onOpenLog() {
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
}

// onToggleAutostart ghi registry ở goroutine nền để checkbox phản hồi ngay, không chặn UI thread.
func (w *uiWindow) onToggleAutostart(checked bool) {
	go func() {
		w.applySnapshot(w.ctrl.SetAutostart(checked))
		w.refreshLogs()
	}()
}

func (w *uiWindow) buildRoot(mode ThemeMode, m3 *material3.Theme) widget.Widget {
	p := paletteFor(mode)
	content := primitives.VBox(
		w.buildHeader(mode, p, m3),
		w.buildNoticeBar(p),
		w.buildUsagePanel(p),
		w.buildSessionPanel(p),
		w.buildAntigravityPanel(p, m3),
		w.buildActionsPanel(p, m3),
		w.buildLogsPanel(p, m3),
		w.buildFooter(p),
	).Padding(20).Gap(16).CrossAlign(primitives.CrossAxisStretch).Background(p.Canvas)

	scroll := scrollview.New(
		content,
		scrollview.DirectionOpt(scrollview.Vertical),
		scrollview.ScrollbarOpt(scrollview.ScrollbarAuto),
		scrollview.PainterOpt(material3.ScrollbarPainter{Theme: m3}),
	)
	return primitives.Box(scroll).Background(p.Canvas)
}

func (w *uiWindow) buildHeader(mode ThemeMode, p uiPalette, m3 *material3.Theme) widget.Widget {
	verText := version
	if verText != "" && !strings.HasPrefix(verText, "v") && verText != "dev" {
		verText = "v" + verText
	}
	badge := primitives.Box(
		primitives.Text(verText).FontSize(11).Color(p.TextSecondary),
	).PaddingXY(8, 2).Background(p.SurfaceSubtle).Rounded(6).BorderStyle(1, p.Border)

	titleRow := primitives.HBox(
		primitives.Text(uiWindowTitle).FontSize(20).Bold().Color(p.TextPrimary),
		badge,
	).Gap(8).CrossAlign(primitives.CrossAxisCenter)

	statusLine := primitives.Text("").
		ContentSignal(w.sigs.trayStatus).
		FontSize(12).
		Color(p.TextSecondary)

	leftCol := primitives.VBox(titleRow, statusLine).Gap(4).CrossAlign(primitives.CrossAxisStart)

	themeLabel := "Chế độ sáng"
	if mode == ThemeLight {
		themeLabel = "Chế độ tối"
	}
	themeBtn := button.New(
		button.TextOpt(themeLabel),
		button.OnClick(w.toggleTheme),
		button.VariantOpt(button.Outlined),
		button.SizeOpt(button.Small),
		button.PainterOpt(material3.ButtonPainter{Theme: m3}),
	)

	return primitives.HBox(
		primitives.Expanded(leftCol),
		themeBtn,
	).Gap(12).CrossAlign(primitives.CrossAxisCenter)
}

func (w *uiWindow) buildNoticeBar(p uiPalette) widget.Widget {
	return primitives.Box(
		primitives.Text("").
			ContentSignal(w.sigs.notice).
			FontSize(12).
			Color(p.TextPrimary).
			MaxLines(2).
			Ellipsis(),
	).PaddingXY(12, 10).Background(p.SurfaceSubtle).Rounded(10).BorderStyle(1, p.Border)
}

func (w *uiWindow) buildUsagePanel(p uiPalette) widget.Widget {
	title := primitives.Text("Claude Code · Giới hạn sử dụng").FontSize(13).Bold().Color(p.TextSecondary)
	divider := primitives.Box().Width(1).Height(138).Background(p.Divider)

	charts := primitives.HBox(
		primitives.Expanded(w.buildQuotaPie("Phiên 5 giờ", w.sigs.fiveVal, w.sigs.fivePct, w.sigs.fiveOK, w.sigs.fiveMeta, p)),
		divider,
		primitives.Expanded(w.buildQuotaPie("Hạn mức tuần", w.sigs.weekVal, w.sigs.weekPct, w.sigs.weekOK, w.sigs.weekMeta, p)),
	).Gap(12).CrossAlign(primitives.CrossAxisCenter)

	return primitives.VBox(
		title,
		charts,
	).Padding(16).Gap(14).Background(p.Surface).Rounded(12).BorderStyle(1, p.Border).CrossAlign(primitives.CrossAxisStretch)
}

func (w *uiWindow) buildQuotaPie(
	label string,
	valSig state.Signal[string],
	pctSig state.Signal[float64],
	okSig state.Signal[bool],
	metaSig state.Signal[string],
	p uiPalette,
) widget.Widget {
	pie := progress.New(
		progress.ValueSignal(pctSig),
		progress.Size(96),
		progress.StrokeWidth(14),
		progress.PainterOpt(thresholdPiePainter{valSig: valSig, okSig: okSig, palette: p}),
	)

	title := primitives.Text(label).
		FontSize(14).
		Bold().
		Color(p.TextPrimary).
		Align(widget.TextAlignCenter)

	meta := primitives.Text("").
		ContentSignal(metaSig).
		FontSize(12).
		Color(p.TextSecondary).
		Align(widget.TextAlignCenter).
		MaxLines(2).
		Ellipsis()

	return primitives.VBox(pie, title, meta).Gap(8).CrossAlign(primitives.CrossAxisCenter)
}

func (w *uiWindow) buildSessionPanel(p uiPalette) widget.Widget {
	title := primitives.Text("Phiên & Lịch tự động").FontSize(13).Bold().Color(p.TextSecondary)

	return primitives.VBox(
		title,
		buildKVRow("Token phiên hiện tại", w.sigs.localUsage, p),
		buildKVRow("Tự mở phiên tiếp lúc", w.sigs.nextPing, p),
		buildKVRow("Lần mở phiên gần nhất", w.sigs.lastPing, p),
	).Padding(16).Gap(10).Background(p.Surface).Rounded(12).BorderStyle(1, p.Border).CrossAlign(primitives.CrossAxisStretch)
}

func (w *uiWindow) buildAntigravityPanel(p uiPalette, m3 *material3.Theme) widget.Widget {
	header := primitives.VBox(
		primitives.Text("Antigravity CLI").FontSize(13).Bold().Color(p.TextSecondary),
		primitives.Text("").
			ContentSignal(w.sigs.agyNotice).
			FontSize(12).
			Color(p.TextSecondary).
			MaxLines(2).
			Ellipsis(),
	).Gap(4).CrossAlign(primitives.CrossAxisStart)

	divider := primitives.Box().Height(1).Background(p.Divider)

	return primitives.VBox(
		header,
		w.buildAgyGroupSection("Gemini Models", w.sigs.agyGemini, func() { w.onAgyPingClick(AgyGroupGemini) }, p, m3),
		divider,
		w.buildAgyGroupSection("Claude & GPT", w.sigs.agyThirdParty, func() { w.onAgyPingClick(AgyGroupThirdParty) }, p, m3),
	).Padding(16).Gap(14).Background(p.Surface).Rounded(12).BorderStyle(1, p.Border).CrossAlign(primitives.CrossAxisStretch)
}

func (w *uiWindow) buildAgyGroupSection(
	title string,
	sigs agyGroupSignals,
	onPing func(),
	p uiPalette,
	m3 *material3.Theme,
) widget.Widget {
	topRow := primitives.HBox(
		primitives.Expanded(
			primitives.Text(title).FontSize(13).Bold().Color(p.TextPrimary),
		),
		button.New(
			button.TextSignal(sigs.pingLabel),
			button.DisabledSignal(sigs.pingDisabled),
			button.OnClick(onPing),
			button.VariantOpt(button.Outlined),
			button.SizeOpt(button.Small),
			button.PainterOpt(material3.ButtonPainter{Theme: m3}),
		),
	).Gap(10).CrossAlign(primitives.CrossAxisCenter)

	pieDivider := primitives.Box().Width(1).Height(138).Background(p.Divider)
	charts := primitives.HBox(
		primitives.Expanded(w.buildQuotaPie("Phiên 5 giờ", sigs.fiveVal, sigs.fivePct, sigs.fiveOK, sigs.fiveMeta, p)),
		pieDivider,
		primitives.Expanded(w.buildQuotaPie("Hạn mức tuần", sigs.weekVal, sigs.weekPct, sigs.weekOK, sigs.weekMeta, p)),
	).Gap(12).CrossAlign(primitives.CrossAxisCenter)

	return primitives.VBox(
		topRow,
		charts,
		buildKVRow("Tự mở phiên tiếp", sigs.nextPing, p),
		buildKVRow("Lần mở gần nhất", sigs.lastPing, p),
	).Gap(10).CrossAlign(primitives.CrossAxisStretch)
}

func buildKVRow(label string, valSig state.Signal[string], p uiPalette) widget.Widget {
	return primitives.HBox(
		primitives.Text(label).FontSize(13).Color(p.TextSecondary),
		primitives.Expanded(
			primitives.Text("").
				ContentSignal(valSig).
				FontSize(13).
				Bold().
				Color(p.TextPrimary).
				Align(widget.TextAlignRight).
				MaxLines(1).
				Ellipsis(),
		),
	).Gap(12).CrossAlign(primitives.CrossAxisCenter)
}

func (w *uiWindow) buildActionsPanel(p uiPalette, m3 *material3.Theme) widget.Widget {
	btnPainter := material3.ButtonPainter{Theme: m3}

	primaryRow := primitives.HBox(
		primitives.Expanded(button.New(
			button.TextSignal(w.sigs.pingLabel),
			button.DisabledSignal(w.sigs.pingDisabled),
			button.OnClick(w.onPingClick),
			button.VariantOpt(button.Filled),
			button.SizeOpt(button.Medium),
			button.PainterOpt(btnPainter),
		)),
		primitives.Expanded(button.New(
			button.TextSignal(w.sigs.refreshLabel),
			button.DisabledSignal(w.sigs.refreshDisabled),
			button.OnClick(w.onRefreshClick),
			button.VariantOpt(button.Outlined),
			button.SizeOpt(button.Medium),
			button.PainterOpt(btnPainter),
		)),
	).Gap(10)

	secondaryRow := primitives.HBox(
		primitives.Expanded(button.New(
			button.TextOpt("Trang Usage (claude.ai)"),
			button.OnClick(w.onOpenUsagePage),
			button.VariantOpt(button.Tonal),
			button.SizeOpt(button.Small),
			button.PainterOpt(btnPainter),
		)),
		primitives.Expanded(button.New(
			button.TextOpt("Xem log"),
			button.OnClick(w.onOpenLog),
			button.VariantOpt(button.Tonal),
			button.SizeOpt(button.Small),
			button.PainterOpt(btnPainter),
		)),
	).Gap(10)

	divider := primitives.Box().Height(1).Background(p.Divider)

	autostartCheck := checkbox.New(
		checkbox.LabelOpt("Tự chạy khi bật máy"),
		checkbox.CheckedSignal(w.sigs.autostart),
		checkbox.OnToggle(w.onToggleAutostart),
		checkbox.PainterOpt(material3.CheckboxPainter{Theme: m3}),
	)

	return primitives.VBox(
		primaryRow,
		secondaryRow,
		divider,
		autostartCheck,
	).Padding(16).Gap(12).Background(p.Surface).Rounded(12).BorderStyle(1, p.Border).CrossAlign(primitives.CrossAxisStretch)
}

func (w *uiWindow) buildLogsPanel(p uiPalette, m3 *material3.Theme) widget.Widget {
	header := primitives.HBox(
		primitives.Expanded(
			primitives.Text("Nhật ký hoạt động").
				FontSize(13).
				Bold().
				Color(p.TextSecondary),
		),
		primitives.Text("Mới nhất ở trên").
			FontSize(11).
			Color(p.TextMuted).
			Align(widget.TextAlignRight),
	).Gap(8).CrossAlign(primitives.CrossAxisCenter)

	sv := scrollview.New(
		newLogViewWidget(w.sigs.logs, p),
		scrollview.DirectionOpt(scrollview.Vertical),
		scrollview.ScrollbarOpt(scrollview.ScrollbarAuto),
		scrollview.PainterOpt(material3.ScrollbarPainter{Theme: m3}),
	)

	consoleBox := primitives.Box(sv).
		Height(180).
		PaddingXY(8, 6).
		Background(p.SurfaceSubtle).
		Rounded(8).
		BorderStyle(1, p.Border)

	return primitives.VBox(
		header,
		consoleBox,
	).Padding(16).Gap(10).Background(p.Surface).Rounded(12).BorderStyle(1, p.Border).CrossAlign(primitives.CrossAxisStretch)
}

func (w *uiWindow) buildFooter(p uiPalette) widget.Widget {
	return primitives.HBox(
		primitives.Expanded(
			primitives.Text("").
				ContentSignal(w.sigs.updatedAt).
				FontSize(11).
				Color(p.TextMuted).
				MaxLines(1).
				Ellipsis(),
		),
		primitives.Text("Đóng cửa sổ vẫn giữ khay hệ thống").
			FontSize(11).
			Color(p.TextMuted).
			Align(widget.TextAlignRight),
	).Gap(8).CrossAlign(primitives.CrossAxisCenter)
}
