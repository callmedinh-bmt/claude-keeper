package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// UISnapshot chứa toàn bộ dữ liệu đã định dạng sẵn để lớp giao diện vẽ trực tiếp.
type UISnapshot struct {
	TrayRunning     bool
	FiveHourOK      bool
	FiveHourPercent float64
	FiveHourValue   string
	FiveHourMeta    string
	WeekOK          bool
	WeekPercent     float64
	WeekValue       string
	WeekMeta        string
	LocalUsageText  string
	NextPingText    string
	LastPingText    string
	NoticeText      string
	NoticeIsError   bool
	Autostart       bool
	Pinging         bool
	Refreshing      bool
	UpdatedAt       string
}

// ClampProgress chuẩn hoá phần trăm sử dụng về khoảng [0, 1] cho thanh tiến độ.
func ClampProgress(percent float64, ok bool) float64 {
	if !ok || math.IsNaN(percent) || percent <= 0 {
		return 0
	}
	if percent >= 100 {
		return 1
	}
	return percent / 100
}

// BuildUISnapshot chuyển đổi dữ liệu thô thành UISnapshot thuần (không gọi I/O hay time.Now).
func BuildUISnapshot(
	server UsageSnapshot,
	local SessionUsage,
	localErr error,
	lastPing, nextPing, now time.Time,
	trayRunning, autostart, pinging, refreshing bool,
	actionErr string,
) UISnapshot {
	fiveOK, fivePct, fiveVal, fiveMeta := formatUsageWindow(server.Usage.FiveHour, false, server.Stale, server.Usage.FetchedAt)
	weekOK, weekPct, weekVal, weekMeta := formatUsageWindow(server.Usage.SevenDay, true, server.Stale, server.Usage.FetchedAt)

	snap := UISnapshot{
		TrayRunning:     trayRunning,
		FiveHourOK:      fiveOK,
		FiveHourPercent: fivePct,
		FiveHourValue:   fiveVal,
		FiveHourMeta:    fiveMeta,
		WeekOK:          weekOK,
		WeekPercent:     weekPct,
		WeekValue:       weekVal,
		WeekMeta:        weekMeta,
		LocalUsageText:  formatLocalUsage(server, local, localErr, now),
		NextPingText:    formatNextPing(nextPing, now),
		LastPingText:    formatLastPing(lastPing),
		Autostart:       autostart,
		Pinging:         pinging,
		Refreshing:      refreshing,
		UpdatedAt:       "Cập nhật lúc " + now.Local().Format("15:04:05"),
	}
	if actionErr != "" {
		snap.NoticeText = actionErr
		snap.NoticeIsError = true
	} else if server.Note != "" {
		snap.NoticeText = server.Note
		snap.NoticeIsError = false
	}
	return snap
}

// RemainingPercent tính % còn lại từ % đã sử dụng, luôn kẹp trong [0, 100].
func RemainingPercent(used float64) float64 {
	if math.IsNaN(used) || used <= 0 {
		return 100
	}
	if used >= 100 {
		return 0
	}
	return 100 - used
}

func formatUsageWindow(w *UsageWindow, withWeekday, stale bool, fetchedAt time.Time) (ok bool, pct float64, value, meta string) {
	if w == nil {
		return false, 0, "--", "Chưa có dữ liệu từ server"
	}
	value = fmt.Sprintf("%.0f%%", w.Percent)
	rem := fmt.Sprintf("Còn %.0f%%", RemainingPercent(w.Percent))
	if !w.ResetsAt.IsZero() {
		r := w.ResetsAt.Local()
		if withWeekday {
			meta = rem + " · Reset " + viWeekday(r.Weekday()) + " " + r.Format("15:04")
		} else {
			meta = rem + " · Reset lúc " + r.Format("15:04")
		}
	} else {
		meta = rem + " · Chưa có thời điểm reset"
	}
	if stale && !fetchedAt.IsZero() {
		meta += " · cũ lúc " + fetchedAt.Local().Format("15:04")
	}
	return true, w.Percent, value, meta
}

func formatLocalUsage(server UsageSnapshot, local SessionUsage, localErr error, now time.Time) string {
	if localErr != nil {
		return "Lỗi đọc dữ liệu local (xem log)"
	}
	if !local.Active {
		return "Chưa có phiên đang mở"
	}
	end := local.End.Local()
	prefix := "~"
	if server.Usage.FiveHour != nil && server.Usage.FiveHour.ResetsAt.After(now) {
		end = server.Usage.FiveHour.ResetsAt.Local()
		prefix = ""
	}
	return fmt.Sprintf("%s · hết phiên lúc %s%s", formatTokens(local.Tokens), prefix, end.Format("15:04"))
}

func formatNextPing(nextPing, now time.Time) string {
	if nextPing.IsZero() || !nextPing.After(now) {
		return "Đang đến hạn"
	}
	return nextPing.Local().Format("15:04")
}

func formatLastPing(lastPing time.Time) string {
	if lastPing.IsZero() {
		return "Chưa gửi lần nào"
	}
	return lastPing.Local().Format("15:04 02/01")
}

// UIController điều phối dữ liệu và hành động giữa giao diện và các dịch vụ nền.
// Toàn bộ trạng thái thay đổi được bảo vệ bằng mu; tuyệt đối không giữ mu khi gọi mạng hay I/O nặng.
type UIController struct {
	appDir        string
	store         *StateStore
	usage         *UsageClient
	sched         *Scheduler
	trayRunningFn func() bool
	now           func() time.Time
	readLocalFn   func(now time.Time) (SessionUsage, error)
	autostartGet  func() bool
	autostartSet  func(bool) error

	mu         sync.Mutex
	server     UsageSnapshot
	local      SessionUsage
	localErr   error
	lastPing   time.Time
	autostart  bool
	pinging    bool
	refreshing bool
	actionErr  string
}

// NewUIController khởi tạo controller gắn với store, usage client và scheduler hiện có.
func NewUIController(
	appDir string,
	store *StateStore,
	usage *UsageClient,
	sched *Scheduler,
	trayRunningFn func() bool,
) *UIController {
	c := &UIController{
		appDir:        appDir,
		store:         store,
		usage:         usage,
		sched:         sched,
		trayRunningFn: trayRunningFn,
		now:           nowFunc,
		readLocalFn:   readLocalSessionUsage,
		autostartGet:  AutostartEnabled,
		autostartSet:  SetAutostart,
	}
	if store != nil {
		c.lastPing = store.LastPing()
	}
	if usage != nil {
		c.server = usage.Snapshot()
	}
	return c
}

func readLocalSessionUsage(now time.Time) (SessionUsage, error) {
	root, err := claudeProjectsDir()
	if err != nil {
		return SessionUsage{}, err
	}
	return ReadUsage(root, now)
}

// Snapshot trả về ảnh chụp trạng thái hiện tại để UI hiển thị, không thực hiện gọi mạng.
func (c *UIController) Snapshot() UISnapshot {
	c.mu.Lock()
	server := c.server
	local := c.local
	localErr := c.localErr
	lastPing := c.lastPing
	autostart := c.autostart
	pinging := c.pinging
	refreshing := c.refreshing
	actionErr := c.actionErr
	c.mu.Unlock()

	now := c.now()
	trayRunning := false
	if c.trayRunningFn != nil {
		trayRunning = c.trayRunningFn()
	}
	nextPing := c.computeNextPing(lastPing, server)
	return BuildUISnapshot(
		server, local, localErr, lastPing, nextPing, now,
		trayRunning, autostart, pinging, refreshing, actionErr,
	)
}

func (c *UIController) computeNextPing(lastPing time.Time, server UsageSnapshot) time.Time {
	var serverReset time.Time
	if server.Usage.FiveHour != nil {
		serverReset = server.Usage.FiveHour.ResetsAt
	}
	computed := nextPingFrom(lastPing, serverReset)
	if c.sched == nil {
		return computed
	}
	schedNext := c.sched.NextPing()
	// Ưu tiên mốc mới hơn để vừa giữ retryAt của scheduler vừa phản ánh phiên mới do tiến trình tray nền ghi ra đĩa.
	if computed.After(schedNext) {
		return computed
	}
	return schedNext
}

// ReloadLocal đọc lại dữ liệu phiên local, state.json, cache usage.json và trạng thái autostart từ đĩa.
func (c *UIController) ReloadLocal() UISnapshot {
	log := moduleLog("ui")
	now := c.now()

	local, localErr := c.readLocalFn(now)
	if localErr != nil {
		log.Warn("không đọc được usage local", "err", localErr)
	}
	lastPing := mergeLastPing(c.store, c.appDir)
	var memSnap UsageSnapshot
	if c.usage != nil {
		memSnap = c.usage.Snapshot()
	}
	serverSnap := mergeServerSnapshot(memSnap, c.appDir)
	autostart := c.autostartGet()

	c.mu.Lock()
	c.local = local
	c.localErr = localErr
	c.lastPing = lastPing
	if shouldReplaceServer(c.server, serverSnap) {
		c.server = serverSnap
	}
	c.autostart = autostart
	c.mu.Unlock()

	return c.Snapshot()
}

// RefreshServer gọi API làm mới usage từ server; bỏ qua nếu đang có một lần làm mới khác chạy.
func (c *UIController) RefreshServer(ctx context.Context) UISnapshot {
	log := moduleLog("ui")
	c.mu.Lock()
	if c.refreshing {
		c.mu.Unlock()
		return c.Snapshot()
	}
	c.refreshing = true
	c.mu.Unlock()

	log.Info("bắt đầu làm mới usage từ server")
	defer func() {
		c.mu.Lock()
		c.refreshing = false
		c.mu.Unlock()
	}()

	var memSnap UsageSnapshot
	if c.usage != nil {
		memSnap = c.usage.Refresh(ctx)
	}
	serverSnap := mergeServerSnapshot(memSnap, c.appDir)
	lastPing := mergeLastPing(c.store, c.appDir)

	c.mu.Lock()
	c.server = serverSnap
	c.lastPing = lastPing
	c.refreshing = false
	c.mu.Unlock()

	log.Info("hoàn tất làm mới usage từ server", "stale", serverSnap.Stale, "note", serverSnap.Note)
	return c.Snapshot()
}

// PingNow kích hoạt mở phiên ngay qua scheduler; chặn gọi đồng thời khi đang gửi.
func (c *UIController) PingNow(ctx context.Context) UISnapshot {
	log := moduleLog("ui")
	c.mu.Lock()
	if c.pinging {
		c.mu.Unlock()
		return c.Snapshot()
	}
	c.pinging = true
	c.mu.Unlock()

	log.Info("bắt đầu mở phiên thủ công từ UI")
	if c.sched == nil {
		c.mu.Lock()
		c.pinging = false
		c.actionErr = "Không khởi tạo được scheduler để mở phiên"
		c.mu.Unlock()
		log.Error("không thể mở phiên vì scheduler nil")
		return c.Snapshot()
	}

	err := c.sched.PingNow(ctx)

	c.mu.Lock()
	c.pinging = false
	if err != nil {
		c.actionErr = fmt.Sprintf("Mở phiên thất bại: %v", err)
		c.mu.Unlock()
		log.Error("mở phiên thủ công thất bại", "err", err)
		return c.Snapshot()
	}
	c.actionErr = ""
	c.mu.Unlock()

	log.Info("mở phiên thủ công thành công")
	return c.ReloadLocal()
}

// SetAutostart bật hoặc tắt tự khởi động cùng Windows và cập nhật lỗi thao tác nếu có.
func (c *UIController) SetAutostart(enable bool) UISnapshot {
	log := moduleLog("ui")
	log.Info("cập nhật tự chạy cùng Windows", "enable", enable)

	err := c.autostartSet(enable)
	enabled := c.autostartGet()

	c.mu.Lock()
	c.autostart = enabled
	if err != nil {
		c.actionErr = fmt.Sprintf("Không đổi được cấu hình tự chạy: %v", err)
		c.mu.Unlock()
		log.Error("cập nhật tự chạy thất bại", "enable", enable, "err", err)
		return c.Snapshot()
	}
	c.actionErr = ""
	c.mu.Unlock()

	return c.Snapshot()
}

// ClearActionError xoá thông báo lỗi thao tác gần nhất trên UI.
func (c *UIController) ClearActionError() UISnapshot {
	c.mu.Lock()
	c.actionErr = ""
	c.mu.Unlock()
	return c.Snapshot()
}

func mergeLastPing(store *StateStore, appDir string) time.Time {
	var latest time.Time
	if store != nil {
		latest = store.LastPing()
	}
	if appDir != "" {
		diskLast := NewStateStore(filepath.Join(appDir, "state.json")).LastPing()
		if diskLast.After(latest) {
			latest = diskLast
		}
	}
	return latest
}

func mergeServerSnapshot(mem UsageSnapshot, appDir string) UsageSnapshot {
	diskUsage, ok := readDiskUsageCache(appDir)
	if ok && diskUsage.FetchedAt.After(mem.Usage.FetchedAt) {
		return UsageSnapshot{Usage: diskUsage}
	}
	return mem
}

func shouldReplaceServer(cur, next UsageSnapshot) bool {
	if next.Usage.FetchedAt.After(cur.Usage.FetchedAt) {
		return true
	}
	if cur.Usage.FetchedAt.IsZero() {
		return true
	}
	if next.Usage.FetchedAt.Equal(cur.Usage.FetchedAt) && (next.Note != cur.Note || next.Stale != cur.Stale) {
		return true
	}
	return false
}

func readDiskUsageCache(appDir string) (ServerUsage, bool) {
	if appDir == "" {
		return ServerUsage{}, false
	}
	path := filepath.Join(appDir, "usage.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			moduleLog("ui").Warn("không đọc được cache usage trên đĩa", "path", path, "err", err)
		}
		return ServerUsage{}, false
	}
	var u ServerUsage
	if err := json.Unmarshal(data, &u); err != nil || u.FetchedAt.IsZero() {
		moduleLog("ui").Warn("cache usage trên đĩa hỏng, bỏ qua", "path", path)
		return ServerUsage{}, false
	}
	return u, true
}
