package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/quick"
	"time"

	"golang.org/x/sys/windows"
)

// --- Property-based tests (testing/quick) ---

func TestPropNormalizeThemeMode(t *testing.T) {
	prop := func(raw string) bool {
		got := NormalizeThemeMode(ThemeMode(raw))
		if got != ThemeDark && got != ThemeLight {
			return false
		}
		return NormalizeThemeMode(got) == got
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatalf("NormalizeThemeMode vi phạm invariant: %v", err)
	}
	// Kiểm tra tường minh các giá trị biên quan trọng.
	for _, in := range []ThemeMode{"", ThemeDark, ThemeLight, "DARK", "LIGHT", " light ", "auto"} {
		got := NormalizeThemeMode(in)
		if got != ThemeDark && got != ThemeLight {
			t.Fatalf("NormalizeThemeMode(%q) = %q, không hợp lệ", in, got)
		}
		if NormalizeThemeMode(got) != got {
			t.Fatalf("NormalizeThemeMode không idempotent với %q", in)
		}
	}
}

func TestPropToggleThemeMode(t *testing.T) {
	prop := func(raw string) bool {
		m := ThemeMode(raw)
		norm := NormalizeThemeMode(m)
		toggled := ToggleThemeMode(m)
		return toggled != norm && ToggleThemeMode(toggled) == norm
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatalf("ToggleThemeMode vi phạm invariant: %v", err)
	}
	for _, in := range []ThemeMode{"", ThemeDark, ThemeLight, "unknown"} {
		norm := NormalizeThemeMode(in)
		toggled := ToggleThemeMode(in)
		if toggled == norm {
			t.Fatalf("ToggleThemeMode(%q) == NormalizeThemeMode(%q) == %q", in, in, norm)
		}
		if ToggleThemeMode(toggled) != norm {
			t.Fatalf("ToggleThemeMode(ToggleThemeMode(%q)) = %q, muốn %q", in, ToggleThemeMode(toggled), norm)
		}
	}
}

func TestPropClampProgress(t *testing.T) {
	// Invariant 1: kết quả luôn nằm trong [0, 1], không NaN, và ok==false luôn trả 0.
	propRange := func(pct float64, ok bool) bool {
		got := ClampProgress(pct, ok)
		if math.IsNaN(got) || got < 0 || got > 1 {
			return false
		}
		if !ok && got != 0 {
			return false
		}
		return true
	}
	if err := quick.Check(propRange, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("ClampProgress vi phạm invariant phạm vi/ok: %v", err)
	}

	// Invariant 2: đơn điệu không giảm theo percent khi ok == true (với mọi a <= b không phải NaN).
	propMonotonic := func(a, b float64) bool {
		if math.IsNaN(a) || math.IsNaN(b) {
			return true
		}
		if a > b {
			a, b = b, a
		}
		return ClampProgress(a, true) <= ClampProgress(b, true)
	}
	if err := quick.Check(propMonotonic, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("ClampProgress vi phạm tính đơn điệu: %v", err)
	}

	// Các trường hợp biên đặc biệt: âm, 0, 50, 100, >100, +Inf, -Inf, NaN.
	cases := []struct {
		name string
		pct  float64
		ok   bool
		want float64
	}{
		{"ok_false_positive", 50, false, 0},
		{"ok_false_nan", math.NaN(), false, 0},
		{"ok_false_inf", math.Inf(1), false, 0},
		{"negative", -12.5, true, 0},
		{"neg_inf", math.Inf(-1), true, 0},
		{"nan", math.NaN(), true, 0},
		{"zero", 0, true, 0},
		{"half", 50, true, 0.5},
		{"full", 100, true, 1},
		{"over_100", 150.5, true, 1},
		{"pos_inf", math.Inf(1), true, 1},
	}
	for _, tc := range cases {
		got := ClampProgress(tc.pct, tc.ok)
		if math.IsNaN(got) || got != tc.want {
			t.Errorf("%s: ClampProgress(%v, %v) = %v, muốn %v", tc.name, tc.pct, tc.ok, got, tc.want)
		}
	}
}

func TestPropRemainingPercent(t *testing.T) {
	// Invariant 1: kết quả luôn nằm trong [0, 100], không bao giờ là NaN, và khi 0 <= used <= 100 thì used + RemainingPercent(used) == 100 (sai số 1e-9).
	propBoundsAndSum := func(used float64) bool {
		got := RemainingPercent(used)
		if math.IsNaN(got) || got < 0 || got > 100 {
			return false
		}
		if !math.IsNaN(used) && used >= 0 && used <= 100 {
			if math.Abs((used+got)-100) > 1e-9 {
				return false
			}
		}
		return true
	}
	if err := quick.Check(propBoundsAndSum, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("RemainingPercent vi phạm invariant phạm vi/tổng 100: %v", err)
	}

	// Invariant 2: kiểm tra thêm phân bố đều trong [0, 100] vì float64 ngẫu nhiên của testing/quick ít rơi vào [0, 100].
	propUnitInterval := func(u uint32) bool {
		used := (float64(u) / float64(math.MaxUint32)) * 100.0
		got := RemainingPercent(used)
		return !math.IsNaN(got) && got >= 0 && got <= 100 && math.Abs((used+got)-100) <= 1e-9
	}
	if err := quick.Check(propUnitInterval, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("RemainingPercent vi phạm invariant tổng 100 trong [0, 100]: %v", err)
	}

	// Invariant 3: đơn điệu không tăng theo used (với mọi a <= b không phải NaN).
	propMonotonic := func(a, b float64) bool {
		if math.IsNaN(a) || math.IsNaN(b) {
			return true
		}
		if a > b {
			a, b = b, a
		}
		return RemainingPercent(a) >= RemainingPercent(b)
	}
	if err := quick.Check(propMonotonic, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("RemainingPercent vi phạm tính đơn điệu không tăng: %v", err)
	}

	// Trường hợp biên đặc biệt: số âm, 0, 50, 100, >100, +Inf, -Inf, NaN.
	cases := []struct {
		name string
		used float64
		want float64
	}{
		{"negative", -15.5, 100},
		{"neg_inf", math.Inf(-1), 100},
		{"nan", math.NaN(), 100},
		{"zero", 0, 100},
		{"half", 50, 50},
		{"full", 100, 0},
		{"over_100", 135.2, 0},
		{"pos_inf", math.Inf(1), 0},
	}
	for _, tc := range cases {
		got := RemainingPercent(tc.used)
		if math.IsNaN(got) || got != tc.want {
			t.Errorf("%s: RemainingPercent(%v) = %v, muốn %v", tc.name, tc.used, got, tc.want)
		}
	}
}

func TestPropUsageStatusColor(t *testing.T) {
	prop := func(pct float64, ok bool, rawMode string) bool {
		if math.IsNaN(pct) {
			return true
		}
		p := paletteFor(ThemeMode(rawMode))
		got := usageStatusColor(pct, ok, p)
		if !ok {
			return got == p.TextMuted
		}
		switch {
		case pct > 80:
			return got == p.Danger
		case pct >= 50:
			return got == p.Warning
		default:
			return got == p.Success
		}
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("usageStatusColor vi phạm invariant: %v", err)
	}

	// Kiểm tra các mốc biên chính xác trên cả Dark và Light.
	for _, mode := range []ThemeMode{ThemeDark, ThemeLight} {
		p := paletteFor(mode)
		if got := usageStatusColor(99, false, p); got != p.TextMuted {
			t.Errorf("mode=%s ok=false: got %v, muốn TextMuted", mode, got)
		}
		if got := usageStatusColor(-1, true, p); got != p.Success {
			t.Errorf("mode=%s pct=-1: got %v, muốn Success", mode, got)
		}
		if got := usageStatusColor(0, true, p); got != p.Success {
			t.Errorf("mode=%s pct=0: got %v, muốn Success", mode, got)
		}
		if got := usageStatusColor(49.999, true, p); got != p.Success {
			t.Errorf("mode=%s pct=49.999: got %v, muốn Success", mode, got)
		}
		if got := usageStatusColor(50, true, p); got != p.Warning {
			t.Errorf("mode=%s pct=50: got %v, muốn Warning", mode, got)
		}
		if got := usageStatusColor(80, true, p); got != p.Warning {
			t.Errorf("mode=%s pct=80: got %v, muốn Warning", mode, got)
		}
		if got := usageStatusColor(80.001, true, p); got != p.Danger {
			t.Errorf("mode=%s pct=80.001: got %v, muốn Danger", mode, got)
		}
		if got := usageStatusColor(100, true, p); got != p.Danger {
			t.Errorf("mode=%s pct=100: got %v, muốn Danger", mode, got)
		}
	}
}

// --- Unit tests: LoadUISettings / SaveUISettings ---

func TestUISettingsLoadSaveEdgeCases(t *testing.T) {
	t.Run("round_trip_dark_and_light", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ui.json")
		for _, mode := range []ThemeMode{ThemeLight, ThemeDark} {
			if err := SaveUISettings(path, UISettings{Theme: mode}); err != nil {
				t.Fatalf("SaveUISettings(%s) lỗi: %v", mode, err)
			}
			got := LoadUISettings(path)
			if got.Theme != mode {
				t.Fatalf("LoadUISettings = %q, muốn %q", got.Theme, mode)
			}
		}
	})

	t.Run("missing_file_defaults_dark", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "khong-ton-tai.json")
		got := LoadUISettings(path)
		if got.Theme != ThemeDark {
			t.Fatalf("file không tồn tại: got %q, muốn %q", got.Theme, ThemeDark)
		}
	})

	t.Run("corrupt_json_defaults_dark", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ui.json")
		if err := os.WriteFile(path, []byte(`{"theme": `), 0o644); err != nil {
			t.Fatal(err)
		}
		got := LoadUISettings(path)
		if got.Theme != ThemeDark {
			t.Fatalf("JSON hỏng: got %q, muốn %q", got.Theme, ThemeDark)
		}
	})

	t.Run("unknown_theme_normalizes_dark", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ui.json")
		if err := os.WriteFile(path, []byte(`{"theme":"solarized"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		got := LoadUISettings(path)
		if got.Theme != ThemeDark {
			t.Fatalf("theme lạ: got %q, muốn %q", got.Theme, ThemeDark)
		}
	})

	t.Run("save_creates_missing_parent_dirs", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "nested", "sub", "ui.json")
		if err := SaveUISettings(path, UISettings{Theme: ThemeLight}); err != nil {
			t.Fatalf("SaveUISettings với thư mục cha chưa tồn tại lỗi: %v", err)
		}
		got := LoadUISettings(path)
		if got.Theme != ThemeLight {
			t.Fatalf("sau khi tạo thư mục cha: got %q, muốn %q", got.Theme, ThemeLight)
		}
	})
}

// --- Unit tests: BuildUISnapshot ---

func TestBuildUISnapshot(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 30, 45, 0, time.Local)
	fiveReset := now.Add(2 * time.Hour)
	weekReset := now.Add(48 * time.Hour)
	lastPing := now.Add(-1 * time.Hour)
	nextPing := now.Add(2*time.Hour + time.Minute)

	t.Run("full_data", func(t *testing.T) {
		server := UsageSnapshot{
			Usage: ServerUsage{
				FiveHour:  &UsageWindow{Percent: 42.4, ResetsAt: fiveReset},
				SevenDay:  &UsageWindow{Percent: 78.6, ResetsAt: weekReset},
				FetchedAt: now.Add(-2 * time.Minute),
			},
			Stale: false,
		}
		local := SessionUsage{
			Active: true,
			Tokens: 150_000,
			Start:  now.Add(-3 * time.Hour),
			End:    now.Add(2*time.Hour + 15*time.Minute),
		}
		snap := BuildUISnapshot(server, local, nil, lastPing, nextPing, now, true, true, false, false, "")
		if !snap.TrayRunning || !snap.Autostart {
			t.Fatalf("TrayRunning=%v Autostart=%v, muốn true/true", snap.TrayRunning, snap.Autostart)
		}
		if !snap.FiveHourOK || snap.FiveHourPercent != 42.4 || snap.FiveHourValue != "42%" {
			t.Fatalf("FiveHour sai: ok=%v pct=%v val=%q", snap.FiveHourOK, snap.FiveHourPercent, snap.FiveHourValue)
		}
		wantFiveMeta := "Còn 58% · Reset lúc " + fiveReset.Local().Format("15:04")
		if snap.FiveHourMeta != wantFiveMeta {
			t.Fatalf("FiveHourMeta = %q, muốn %q", snap.FiveHourMeta, wantFiveMeta)
		}
		if !snap.WeekOK || snap.WeekPercent != 78.6 || snap.WeekValue != "79%" {
			t.Fatalf("Week sai: ok=%v pct=%v val=%q", snap.WeekOK, snap.WeekPercent, snap.WeekValue)
		}
		wantWeekMeta := "Còn 21% · Reset " + viWeekday(weekReset.Local().Weekday()) + " " + weekReset.Local().Format("15:04")
		if snap.WeekMeta != wantWeekMeta {
			t.Fatalf("WeekMeta = %q, muốn %q", snap.WeekMeta, wantWeekMeta)
		}
		// Vì server reset sau now, LocalUsageText dùng giờ reset của server và không có dấu "~".
		if strings.Contains(snap.LocalUsageText, "~") || !strings.Contains(snap.LocalUsageText, fiveReset.Local().Format("15:04")) {
			t.Fatalf("LocalUsageText = %q, kỳ vọng dùng giờ server không có ~", snap.LocalUsageText)
		}
		if snap.NextPingText != nextPing.Local().Format("15:04") {
			t.Fatalf("NextPingText = %q, muốn %q", snap.NextPingText, nextPing.Local().Format("15:04"))
		}
		if snap.LastPingText != lastPing.Local().Format("15:04 02/01") {
			t.Fatalf("LastPingText = %q, muốn %q", snap.LastPingText, lastPing.Local().Format("15:04 02/01"))
		}
		if snap.UpdatedAt != "Cập nhật lúc "+now.Local().Format("15:04:05") {
			t.Fatalf("UpdatedAt = %q", snap.UpdatedAt)
		}
		if snap.NoticeText != "" || snap.NoticeIsError {
			t.Fatalf("không có lỗi/note nhưng NoticeText=%q NoticeIsError=%v", snap.NoticeText, snap.NoticeIsError)
		}
	})

	t.Run("empty_and_nil_windows", func(t *testing.T) {
		snap := BuildUISnapshot(UsageSnapshot{}, SessionUsage{}, nil, time.Time{}, time.Time{}, now, false, false, false, false, "")
		if snap.FiveHourOK || snap.FiveHourValue != "--" || snap.FiveHourMeta != "Chưa có dữ liệu từ server" {
			t.Fatalf("FiveHour rỗng sai: ok=%v val=%q meta=%q", snap.FiveHourOK, snap.FiveHourValue, snap.FiveHourMeta)
		}
		if snap.WeekOK || snap.WeekValue != "--" || snap.WeekMeta != "Chưa có dữ liệu từ server" {
			t.Fatalf("Week rỗng sai: ok=%v val=%q meta=%q", snap.WeekOK, snap.WeekValue, snap.WeekMeta)
		}
		if snap.LocalUsageText != "Chưa có phiên đang mở" {
			t.Fatalf("LocalUsageText = %q", snap.LocalUsageText)
		}
		if snap.LastPingText != "Chưa gửi lần nào" {
			t.Fatalf("LastPingText = %q", snap.LastPingText)
		}
		if snap.NextPingText != "Đang đến hạn" {
			t.Fatalf("NextPingText = %q", snap.NextPingText)
		}
	})

	t.Run("stale_marks_meta", func(t *testing.T) {
		fetchedAt := now.Add(-15 * time.Minute)
		server := UsageSnapshot{
			Usage: ServerUsage{
				FiveHour:  &UsageWindow{Percent: 30, ResetsAt: fiveReset},
				SevenDay:  &UsageWindow{Percent: 60, ResetsAt: weekReset},
				FetchedAt: fetchedAt,
			},
			Stale: true,
		}
		snap := BuildUISnapshot(server, SessionUsage{}, nil, lastPing, nextPing, now, true, false, false, false, "")
		staleSuffix := "cũ lúc " + fetchedAt.Local().Format("15:04")
		if !strings.Contains(snap.FiveHourMeta, staleSuffix) {
			t.Fatalf("FiveHourMeta không có dấu cũ: %q", snap.FiveHourMeta)
		}
		if !strings.Contains(snap.WeekMeta, staleSuffix) {
			t.Fatalf("WeekMeta không có dấu cũ: %q", snap.WeekMeta)
		}
	})

	t.Run("local_err_displays_error_text", func(t *testing.T) {
		snap := BuildUISnapshot(UsageSnapshot{}, SessionUsage{Active: true, Tokens: 100}, errors.New("io error"), lastPing, nextPing, now, true, false, false, false, "")
		if snap.LocalUsageText != "Lỗi đọc dữ liệu local (xem log)" {
			t.Fatalf("LocalUsageText = %q, muốn thông báo lỗi đọc local", snap.LocalUsageText)
		}
	})

	t.Run("action_err_takes_precedence_over_server_note", func(t *testing.T) {
		server := UsageSnapshot{Note: "Cảnh báo từ server"}
		snapErr := BuildUISnapshot(server, SessionUsage{}, nil, lastPing, nextPing, now, true, false, false, false, "Mở phiên thất bại")
		if snapErr.NoticeText != "Mở phiên thất bại" || !snapErr.NoticeIsError {
			t.Fatalf("actionErr không được ưu tiên: text=%q isErr=%v", snapErr.NoticeText, snapErr.NoticeIsError)
		}

		snapNote := BuildUISnapshot(server, SessionUsage{}, nil, lastPing, nextPing, now, true, false, false, false, "")
		if snapNote.NoticeText != "Cảnh báo từ server" || snapNote.NoticeIsError {
			t.Fatalf("server.Note sai: text=%q isErr=%v", snapNote.NoticeText, snapNote.NoticeIsError)
		}
	})

	t.Run("next_ping_past_equal_or_zero_is_due", func(t *testing.T) {
		for _, np := range []time.Time{time.Time{}, now.Add(-time.Second), now} {
			snap := BuildUISnapshot(UsageSnapshot{}, SessionUsage{}, nil, lastPing, np, now, true, false, false, false, "")
			if snap.NextPingText != "Đang đến hạn" {
				t.Errorf("nextPing=%v: NextPingText = %q, muốn \"Đang đến hạn\"", np, snap.NextPingText)
			}
		}
	})
}

// --- Unit & concurrency tests: UIController ---

func TestUIControllerReloadLocalSyncsNewerDiskFiles(t *testing.T) {
	appDir := t.TempDir()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.Local)
	oldPing := now.Add(-4 * time.Hour)
	newPing := now.Add(-10 * time.Minute)

	statePath := filepath.Join(appDir, "state.json")
	store := NewStateStore(statePath)
	if err := store.SetLastPing(oldPing); err != nil {
		t.Fatal(err)
	}

	usageCachePath := filepath.Join(appDir, "usage.json")
	oldUsage := ServerUsage{
		FiveHour:  &UsageWindow{Percent: 10, ResetsAt: now.Add(time.Hour)},
		SevenDay:  &UsageWindow{Percent: 20, ResetsAt: now.Add(24 * time.Hour)},
		FetchedAt: now.Add(-30 * time.Minute),
	}
	writeJSONFile(t, usageCachePath, oldUsage)

	usageClient := NewUsageClient(filepath.Join(appDir, "no-cred.json"), usageCachePath)
	ctrl := NewUIController(appDir, store, usageClient, nil, func() bool { return true })
	ctrl.now = func() time.Time { return now }
	ctrl.readLocalFn = func(time.Time) (SessionUsage, error) {
		return SessionUsage{Active: true, Tokens: 5000, Start: now.Add(-time.Hour), End: now.Add(4 * time.Hour)}, nil
	}
	ctrl.autostartGet = func() bool { return true }
	ctrl.autostartSet = func(bool) error { return nil }

	// Mô phỏng tiến trình nền ghi state.json và usage.json mới hơn ra đĩa.
	if err := NewStateStore(statePath).SetLastPing(newPing); err != nil {
		t.Fatal(err)
	}
	newUsage := ServerUsage{
		FiveHour:  &UsageWindow{Percent: 65, ResetsAt: now.Add(4 * time.Hour)},
		SevenDay:  &UsageWindow{Percent: 85, ResetsAt: now.Add(72 * time.Hour)},
		FetchedAt: now.Add(-1 * time.Minute),
	}
	writeJSONFile(t, usageCachePath, newUsage)

	snap := ctrl.ReloadLocal()
	if snap.LastPingText != newPing.Local().Format("15:04 02/01") {
		t.Fatalf("ReloadLocal không đồng bộ state.json mới hơn: got %q, muốn %q", snap.LastPingText, newPing.Local().Format("15:04 02/01"))
	}
	if !snap.FiveHourOK || snap.FiveHourPercent != 65 {
		t.Fatalf("ReloadLocal không đồng bộ usage.json mới hơn (5h): ok=%v pct=%v", snap.FiveHourOK, snap.FiveHourPercent)
	}
	if !snap.WeekOK || snap.WeekPercent != 85 {
		t.Fatalf("ReloadLocal không đồng bộ usage.json mới hơn (7d): ok=%v pct=%v", snap.WeekOK, snap.WeekPercent)
	}
	if !snap.Autostart {
		t.Fatalf("ReloadLocal không cập nhật Autostart")
	}
}

func TestUIControllerConcurrentPingAndRefresh(t *testing.T) {
	appDir := t.TempDir()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.Local)

	// Tạo file credentials hợp lệ để UsageClient gọi tới mock HTTP server.
	credPath := filepath.Join(appDir, "credentials.json")
	credBody := map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken": "test-token",
			"expiresAt":   now.Add(time.Hour).UnixMilli(),
		},
	}
	writeJSONFile(t, credPath, credBody)

	var httpCalls atomic.Int32
	refreshGate := make(chan struct{})
	refreshStarted := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		select {
		case refreshStarted <- struct{}{}:
		default:
		}
		<-refreshGate
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"five_hour":{"utilization":25,"resets_at":"2026-06-15T17:00:00Z"},"seven_day":{"utilization":40,"resets_at":"2026-06-20T00:00:00Z"}}`))
	}))
	defer srv.Close()

	usageClient := NewUsageClient(credPath, filepath.Join(appDir, "usage.json"))
	usageClient.url = srv.URL
	usageClient.now = func() time.Time { return now }

	var pingCalls atomic.Int32
	pingGate := make(chan struct{})
	pingStarted := make(chan struct{}, 1)
	store := NewStateStore(filepath.Join(appDir, "state.json"))
	sched := NewScheduler(store, func(ctx context.Context) error {
		pingCalls.Add(1)
		select {
		case pingStarted <- struct{}{}:
		default:
		}
		<-pingGate
		return nil
	}, nil)
	sched.now = func() time.Time { return now }

	ctrl := NewUIController(appDir, store, usageClient, sched, func() bool { return true })
	ctrl.now = func() time.Time { return now }
	ctrl.readLocalFn = func(time.Time) (SessionUsage, error) { return SessionUsage{}, nil }
	ctrl.autostartGet = func() bool { return false }
	ctrl.autostartSet = func(bool) error { return nil }

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Bắn 1 goroutine đầu tiên cho mỗi hành động để giữ cờ pinging/refreshing.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		ctrl.PingNow(ctx)
	}()
	go func() {
		defer wg.Done()
		ctrl.RefreshServer(ctx)
	}()

	// Đợi cả hai thực sự bước vào phần I/O (đã đặt cờ pinging và refreshing).
	select {
	case <-pingStarted:
	case <-ctx.Done():
		t.Fatal("timeout chờ PingNow bắt đầu")
	}
	select {
	case <-refreshStarted:
	case <-ctx.Done():
		t.Fatal("timeout chờ RefreshServer bắt đầu")
	}

	// Khi đang chạy, bắn hàng loạt lời gọi đồng thời -> phải bị chặn chống gọi trùng lặp.
	const burst = 12
	var burstWG sync.WaitGroup
	for i := 0; i < burst; i++ {
		burstWG.Add(3)
		go func() {
			defer burstWG.Done()
			snap := ctrl.PingNow(ctx)
			if !snap.Pinging {
				// Có thể trả về ngay khi đang pinging.
				t.Errorf("PingNow đồng thời trả về Pinging=false khi đợt đầu chưa xong")
			}
		}()
		go func() {
			defer burstWG.Done()
			snap := ctrl.RefreshServer(ctx)
			if !snap.Refreshing {
				t.Errorf("RefreshServer đồng thời trả về Refreshing=false khi đợt đầu chưa xong")
			}
		}()
		go func() {
			defer burstWG.Done()
			_ = ctrl.Snapshot()
		}()
	}
	burstWG.Wait()

	// Mở cổng cho đợt đầu hoàn tất.
	close(pingGate)
	close(refreshGate)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("deadlock hoặc timeout khi chờ PingNow/RefreshServer kết thúc")
	}

	if got := pingCalls.Load(); got != 1 {
		t.Fatalf("số lần ping thực thi = %d, muốn 1 (chống gọi trùng lặp)", got)
	}
	if got := httpCalls.Load(); got != 1 {
		t.Fatalf("số lần HTTP refresh thực thi = %d, muốn 1 (chống gọi trùng lặp)", got)
	}

	finalSnap := ctrl.Snapshot()
	if finalSnap.Pinging || finalSnap.Refreshing {
		t.Fatalf("sau khi hoàn tất vẫn còn cờ bận: Pinging=%v Refreshing=%v", finalSnap.Pinging, finalSnap.Refreshing)
	}
	if finalSnap.NoticeIsError {
		t.Fatalf("không kỳ vọng lỗi thao tác, nhận: %q", finalSnap.NoticeText)
	}
}

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// --- Property-based & unit tests: ui_logs.go ---

func isValidLogLevel(lvl LogLevel) bool {
	switch lvl {
	case LogLevelDebug, LogLevelInfo, LogLevelWarn, LogLevelError:
		return true
	default:
		return false
	}
}

func TestPropParseLogLineNeverPanicsAndValidLevel(t *testing.T) {
	prop := func(raw string) (ok bool) {
		defer func() {
			if recover() != nil {
				ok = false
			}
		}()
		entry := ParseLogLine(raw)
		return isValidLogLevel(entry.Level)
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("ParseLogLine vi phạm invariant: %v", err)
	}

	// Các trường hợp biên đặc biệt: rỗng, nhiều dấu '=', dấu nháy không đóng, escape ở cuối, ký tự lạ.
	edgeLines := []string{
		"",
		"   \t\r\n  ",
		"======",
		`=foo bar="unterminated`,
		`level=ERROR msg="trailing escape\`,
		`time=invalid level=??? msg="a\"b\\c" extra=1=2=3`,
		"\x00\xff\xfelevel=WARN msg=\"unicode Tiếng Việt 🚀",
	}
	for _, line := range edgeLines {
		entry := ParseLogLine(line)
		if !isValidLogLevel(entry.Level) {
			t.Fatalf("ParseLogLine(%q) trả Level không hợp lệ: %q", line, entry.Level)
		}
	}
}

func TestPropLogLevelColor(t *testing.T) {
	prop := func(rawLevel, rawMode string) bool {
		lvl := LogLevel(rawLevel)
		p := paletteFor(ThemeMode(rawMode))
		got := logLevelColor(lvl, p)
		switch lvl {
		case LogLevelError:
			return got == p.Danger
		case LogLevelWarn:
			return got == p.Warning
		case LogLevelInfo:
			return got == p.Info
		case LogLevelDebug:
			return got == p.TextMuted
		default:
			return got == p.Info
		}
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("logLevelColor vi phạm invariant: %v", err)
	}

	for _, mode := range []ThemeMode{ThemeDark, ThemeLight} {
		p := paletteFor(mode)
		cases := []struct {
			level LogLevel
			want  UIColor
		}{
			{LogLevelError, p.Danger},
			{LogLevelWarn, p.Warning},
			{LogLevelInfo, p.Info},
			{LogLevelDebug, p.TextMuted},
			{"", p.Info},
			{"UNKNOWN", p.Info},
		}
		for _, tc := range cases {
			if got := logLevelColor(tc.level, p); got != tc.want {
				t.Errorf("mode=%s level=%q: got %v, muốn %v", mode, tc.level, got, tc.want)
			}
		}
	}
}

func TestParseLogLineEdgeCases(t *testing.T) {
	t.Run("slog_standard_with_escaped_extra", func(t *testing.T) {
		ts := time.Date(2026, 6, 15, 14, 25, 36, 0, time.Local)
		line := fmt.Sprintf(`time=%s level=INFO msg="đã mở phiên mới" module=scheduler err="lỗi \"nháy\" kết nối" attempt=2`, ts.Format(time.RFC3339Nano))
		got := ParseLogLine(line)
		if got.Time != "14:25:36" {
			t.Fatalf("Time = %q, muốn %q", got.Time, "14:25:36")
		}
		if got.Level != LogLevelInfo {
			t.Fatalf("Level = %q, muốn %q", got.Level, LogLevelInfo)
		}
		if got.Module != "scheduler" {
			t.Fatalf("Module = %q, muốn %q", got.Module, "scheduler")
		}
		wantMsg := `đã mở phiên mới (err=lỗi "nháy" kết nối, attempt=2)`
		if got.Message != wantMsg {
			t.Fatalf("Message = %q, muốn %q", got.Message, wantMsg)
		}
		if got.Raw != line {
			t.Fatalf("Raw không giữ nguyên dòng gốc")
		}
	})

	t.Run("levels_warn_error_debug", func(t *testing.T) {
		cases := []struct {
			raw  string
			want LogLevel
		}{
			{`time=2026-06-15T10:00:00Z level=WARN msg="cảnh báo" module=ui`, LogLevelWarn},
			{`time=2026-06-15T10:00:00Z level=ERROR msg="thất bại" module=pinger`, LogLevelError},
			{`time=2026-06-15T10:00:00Z level=DEBUG msg="chi tiết" module=usage`, LogLevelDebug},
		}
		for _, tc := range cases {
			got := ParseLogLine(tc.raw)
			if got.Level != tc.want {
				t.Errorf("ParseLogLine(%q).Level = %q, muốn %q", tc.raw, got.Level, tc.want)
			}
		}
	})

	t.Run("plain_text_empty_and_unclosed_quote", func(t *testing.T) {
		plain := ParseLogLine("  chỉ là dòng văn bản thường  ")
		if plain.Level != LogLevelInfo || plain.Message != "chỉ là dòng văn bản thường" {
			t.Fatalf("plain text sai: level=%q msg=%q", plain.Level, plain.Message)
		}

		empty := ParseLogLine("   ")
		if empty.Level != LogLevelInfo || empty.Message != "" {
			t.Fatalf("dòng rỗng sai: level=%q msg=%q", empty.Level, empty.Message)
		}

		unclosed := ParseLogLine(`level=ERROR module=ui msg="không đóng nháy`)
		if unclosed.Level != LogLevelError || unclosed.Module != "ui" || unclosed.Message != "không đóng nháy" {
			t.Fatalf("dấu nháy không đóng sai: level=%q module=%q msg=%q", unclosed.Level, unclosed.Module, unclosed.Message)
		}
	})
}

func TestReadRecentLogs(t *testing.T) {
	t.Run("missing_file_and_invalid_max_lines", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "khong-ton-tai.log")
		if got := ReadRecentLogs(missing, 10); got != nil {
			t.Fatalf("file không tồn tại: got %v, muốn nil", got)
		}
		if got := ReadRecentLogs("", 10); got != nil {
			t.Fatalf("path rỗng: got %v, muốn nil", got)
		}

		valid := filepath.Join(t.TempDir(), "app.log")
		if err := os.WriteFile(valid, []byte("level=INFO msg=ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, n := range []int{0, -1, -100} {
			if got := ReadRecentLogs(valid, n); got != nil {
				t.Fatalf("maxLines=%d: got %v, muốn nil", n, got)
			}
		}
	})

	t.Run("normal_file_limits_and_reverses_order", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.log")
		var b strings.Builder
		for i := 1; i <= 5; i++ {
			fmt.Fprintf(&b, "time=2026-06-15T10:00:0%dZ level=INFO module=test msg=\"line-%d\"\n", i, i)
		}
		// Thêm dòng trống để kiểm tra lọc bỏ.
		b.WriteString("\n   \r\n")
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}

		got := ReadRecentLogs(path, 3)
		if len(got) != 3 {
			t.Fatalf("len(got) = %d, muốn 3", len(got))
		}
		wantMsgs := []string{"line-5", "line-4", "line-3"}
		for i, want := range wantMsgs {
			if got[i].Message != want {
				t.Errorf("got[%d].Message = %q, muốn %q", i, got[i].Message, want)
			}
		}
	})

	t.Run("file_larger_than_32kb_reads_tail_and_drops_partial_head", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "large.log")
		var b strings.Builder
		const totalLines = 800
		padding := strings.Repeat("x", 60)
		for i := 1; i <= totalLines; i++ {
			fmt.Fprintf(&b, "time=2026-06-15T10:00:00Z level=INFO module=bulk msg=\"entry-%04d-%s\"\n", i, padding)
		}
		content := b.String()
		if int64(len(content)) <= maxLogTailBytes {
			t.Fatalf("dữ liệu test chưa lớn hơn 32KB: %d bytes", len(content))
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}

		got := ReadRecentLogs(path, 5)
		if len(got) != 5 {
			t.Fatalf("len(got) = %d, muốn 5", len(got))
		}
		for i := 0; i < 5; i++ {
			wantPrefix := fmt.Sprintf("entry-%04d-", totalLines-i)
			if !strings.HasPrefix(got[i].Message, wantPrefix) {
				t.Errorf("got[%d].Message = %q, muốn bắt đầu bằng %q", i, got[i].Message, wantPrefix)
			}
		}

		// Đọc tất cả dòng trong cửa sổ đuôi 32KB: dòng đầu tiên sau khi bỏ phần bị cắt dở phải hoàn chỉnh (có module=bulk).
		allTail := ReadRecentLogs(path, 1000)
		if len(allTail) == 0 {
			t.Fatal("allTail rỗng")
		}
		oldest := allTail[len(allTail)-1]
		if oldest.Module != "bulk" || !strings.HasPrefix(oldest.Message, "entry-") {
			t.Fatalf("dòng cũ nhất trong đuôi 32KB bị cắt dở: module=%q msg=%q raw=%q", oldest.Module, oldest.Message, oldest.Raw)
		}
	})
}

func TestLogFileChanged(t *testing.T) {
	t.Run("empty_path", func(t *testing.T) {
		for _, hasPrev := range []bool{false, true} {
			next, changed, exists := logFileChanged("", logFileStamp{size: 10, modTime: time.Now()}, hasPrev)
			if exists {
				t.Fatalf("path rỗng (hasPrev=%v): exists = true, muốn false", hasPrev)
			}
			if changed != hasPrev {
				t.Fatalf("path rỗng (hasPrev=%v): changed = %v, muốn %v", hasPrev, changed, hasPrev)
			}
			if next != (logFileStamp{}) {
				t.Fatalf("path rỗng (hasPrev=%v): next = %+v, muốn zero", hasPrev, next)
			}
		}
	})

	t.Run("missing_file_hasPrev_false_and_true", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.log")

		next, changed, exists := logFileChanged(missing, logFileStamp{}, false)
		if exists || changed || next != (logFileStamp{}) {
			t.Fatalf("missing với hasPrev=false: got (%+v, %v, %v), muốn (zero, false, false)", next, changed, exists)
		}

		prev := logFileStamp{size: 42, modTime: time.Now()}
		next, changed, exists = logFileChanged(missing, prev, true)
		if exists || !changed || next != (logFileStamp{}) {
			t.Fatalf("missing với hasPrev=true: got (%+v, %v, %v), muốn (zero, true, false)", next, changed, exists)
		}
	})

	t.Run("lifecycle_create_unchanged_size_modtime_delete", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.log")
		if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
			t.Fatal(err)
		}
		baseTime := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
		if err := os.Chtimes(path, baseTime, baseTime); err != nil {
			t.Fatal(err)
		}

		// 1. File mới tạo (hasPrev=false).
		s1, changed, exists := logFileChanged(path, logFileStamp{}, false)
		if !exists || !changed || s1.size != 5 || !s1.modTime.Equal(baseTime) {
			t.Fatalf("file mới tạo: got (%+v, %v, %v)", s1, changed, exists)
		}

		// 2. File không đổi size và modTime.
		s2, changed, exists := logFileChanged(path, s1, true)
		if !exists || changed || s2.size != s1.size || !s2.modTime.Equal(s1.modTime) {
			t.Fatalf("file không đổi: got (%+v, %v, %v), muốn changed=false, exists=true", s2, changed, exists)
		}

		// 3. File đổi size (giữ nguyên modTime bằng Chtimes để cô lập kiểm tra size).
		if err := os.WriteFile(path, []byte("hello world"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, baseTime, baseTime); err != nil {
			t.Fatal(err)
		}
		s3, changed, exists := logFileChanged(path, s2, true)
		if !exists || !changed || s3.size != 11 {
			t.Fatalf("file đổi size: got (%+v, %v, %v), muốn size=11, changed=true, exists=true", s3, changed, exists)
		}

		// 4. File đổi modTime nhưng giữ nguyên size.
		if err := os.WriteFile(path, []byte("WORLD hello"), 0o644); err != nil {
			t.Fatal(err)
		}
		laterTime := baseTime.Add(2 * time.Second)
		if err := os.Chtimes(path, laterTime, laterTime); err != nil {
			t.Fatal(err)
		}
		s4, changed, exists := logFileChanged(path, s3, true)
		if !exists || !changed || s4.size != s3.size || !s4.modTime.Equal(laterTime) {
			t.Fatalf("file đổi modTime cùng size: got (%+v, %v, %v), muốn changed=true, exists=true", s4, changed, exists)
		}

		// 5. File bị xóa sau khi đã đọc.
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		s5, changed, exists := logFileChanged(path, s4, true)
		if exists || !changed || s5 != (logFileStamp{}) {
			t.Fatalf("file bị xóa: got (%+v, %v, %v), muốn (zero, true, false)", s5, changed, exists)
		}

		// Lần kiểm tra tiếp theo sau khi đã ghi nhận file mất: không báo changed nữa.
		s6, changed, exists := logFileChanged(path, s5, exists)
		if exists || changed || s6 != (logFileStamp{}) {
			t.Fatalf("sau khi đã xóa: got (%+v, %v, %v), muốn (zero, false, false)", s6, changed, exists)
		}
	})

	t.Run("property_stamp_comparison_and_idempotence", func(t *testing.T) {
		dir := t.TempDir()
		existing := filepath.Join(dir, "prop.log")
		if err := os.WriteFile(existing, []byte("sample-log-entry"), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(existing)
		if err != nil {
			t.Fatal(err)
		}
		missing := filepath.Join(dir, "absent.log")

		propExisting := func(prevSize int64, deltaNs int64, hasPrev bool) bool {
			prev := logFileStamp{
				size:    prevSize,
				modTime: info.ModTime().Add(time.Duration(deltaNs)),
			}
			next, changed, exists := logFileChanged(existing, prev, hasPrev)
			if !exists || next.size != info.Size() || !next.modTime.Equal(info.ModTime()) {
				return false
			}
			wantChanged := !(hasPrev && prevSize == info.Size() && next.modTime.Equal(prev.modTime))
			if changed != wantChanged {
				return false
			}
			// Trạng thái ổn định: gọi lại ngay với (next, exists) phải cho changed == false.
			next2, changed2, exists2 := logFileChanged(existing, next, exists)
			return exists2 && !changed2 && next2.size == next.size && next2.modTime.Equal(next.modTime)
		}
		if err := quick.Check(propExisting, &quick.Config{MaxCount: 300}); err != nil {
			t.Fatalf("logFileChanged (file tồn tại) vi phạm invariant: %v", err)
		}

		propMissing := func(prevSize int64, unixSec int64, hasPrev bool) bool {
			prev := logFileStamp{size: prevSize, modTime: time.Unix(unixSec, 0)}
			next, changed, exists := logFileChanged(missing, prev, hasPrev)
			return !exists && changed == hasPrev && next == (logFileStamp{})
		}
		if err := quick.Check(propMissing, &quick.Config{MaxCount: 300}); err != nil {
			t.Fatalf("logFileChanged (file không tồn tại) vi phạm invariant: %v", err)
		}
	})
}

// --- Property-based & edge-case tests: Win32 GDI/GDI+ UI ---

func TestPropUIColor(t *testing.T) {
	prop := func(a, r, g, b, a2 uint8, rawRGB uint32) bool {
		// ARGBColor phải bảo toàn chính xác 4 kênh a, r, g, b.
		c := ARGBColor(a, r, g, b)
		gotA := uint8(uint32(c) >> 24)
		gotR := uint8((uint32(c) >> 16) & 0xFF)
		gotG := uint8((uint32(c) >> 8) & 0xFF)
		gotB := uint8(uint32(c) & 0xFF)
		if gotA != a || gotR != r || gotG != g || gotB != b {
			return false
		}

		// WithAlpha chỉ đổi kênh alpha, giữ nguyên RGB.
		c2 := c.WithAlpha(a2)
		if uint8(uint32(c2)>>24) != a2 || (uint32(c2)&0x00FFFFFF) != (uint32(c)&0x00FFFFFF) {
			return false
		}

		// COLORREF phải ở định dạng 0x00BBGGRR và độc lập với kênh alpha.
		wantRef := (uint32(b) << 16) | (uint32(g) << 8) | uint32(r)
		if c.COLORREF() != wantRef || c2.COLORREF() != wantRef || (c.COLORREF()&0xFF000000) != 0 {
			return false
		}

		// HexColor luôn đặt alpha=0xFF và chỉ lấy 24-bit thấp của rawRGB.
		hx := HexColor(rawRGB)
		if uint8(uint32(hx)>>24) != 0xFF || (uint32(hx)&0x00FFFFFF) != (rawRGB&0x00FFFFFF) {
			return false
		}
		return true
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("UIColor vi phạm invariant: %v", err)
	}

	// Kiểm tra trường hợp biên tường minh (đen, trắng, kênh màu riêng lẻ, bit thừa trên 24-bit).
	if got := HexColor(0x12345678); got != UIColor(0xFF345678) {
		t.Fatalf("HexColor(0x12345678) = 0x%08X, muốn 0xFF345678", uint32(got))
	}
	if got := ARGBColor(0x80, 0x11, 0x22, 0x33).COLORREF(); got != 0x00332211 {
		t.Fatalf("COLORREF = 0x%08X, muốn 0x00332211", got)
	}
	if got := HexColor(0xABCDEF).WithAlpha(0); got != UIColor(0x00ABCDEF) {
		t.Fatalf("WithAlpha(0) = 0x%08X, muốn 0x00ABCDEF", uint32(got))
	}
}

func TestPropVisibleLogRange(t *testing.T) {
	// Invariant 1: 0 <= start <= end <= total với mọi đầu vào (kể cả số âm, lớn, NaN, ±Inf).
	propBounds := func(total int16, scrollY, viewportH float32) bool {
		n := int(total)
		start, end := visibleLogRange(n, scrollY, viewportH)
		if n <= 0 {
			return start == 0 && end == 0
		}
		return start >= 0 && start <= end && end <= n
	}
	if err := quick.Check(propBounds, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("visibleLogRange vi phạm invariant phạm vi: %v", err)
	}

	// Trường hợp biên đặc biệt cho Invariant 1.
	nan32 := float32(math.NaN())
	posInf32 := float32(math.Inf(1))
	negInf32 := float32(math.Inf(-1))
	for _, total := range []int{-10, 0, 1, 40} {
		for _, sy := range []float32{-500, -1, 0, 50, 1e9, nan32, posInf32, negInf32} {
			for _, vp := range []float32{-100, 0, 1, 22, 200, 1e9, nan32, posInf32, negInf32} {
				start, end := visibleLogRange(total, sy, vp)
				if total <= 0 {
					if start != 0 || end != 0 {
						t.Fatalf("total=%d sy=%v vp=%v: got (%d, %d), muốn (0, 0)", total, sy, vp, start, end)
					}
				} else if start < 0 || start > end || end > total {
					t.Fatalf("total=%d sy=%v vp=%v: got (%d, %d) ngoài [0, %d]", total, sy, vp, start, end, total)
				}
			}
		}
	}

	// Invariant 2: khi total > 0, viewportHeight > 0 hữu hạn, scrollY >= 0 hữu hạn,
	// mọi dòng i cắt vùng (scrollY, scrollY+viewportHeight) đều nằm trong [start, end), không bỏ sót.
	propCoverage := func(rawTotal uint8, rawScroll, rawVP uint16) bool {
		total := int(rawTotal)%100 + 1
		scrollY := float32(rawScroll%4000) * 0.5
		viewportH := float32(rawVP%1000)*0.5 + 0.5
		start, end := visibleLogRange(total, scrollY, viewportH)
		if start < 0 || start > end || end > total {
			return false
		}
		viewTop := float64(scrollY)
		viewBot := float64(scrollY) + float64(viewportH)
		for i := 0; i < total; i++ {
			rowTop := float64(i) * float64(logRowHeight)
			rowBot := float64(i+1) * float64(logRowHeight)
			if rowBot > viewTop && rowTop < viewBot {
				if i < start || i >= end {
					return false
				}
			}
		}
		return true
	}
	if err := quick.Check(propCoverage, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("visibleLogRange bỏ sót dòng đang hiển thị (Invariant 2): %v", err)
	}
}

func TestPropClampScrollAndThumb(t *testing.T) {
	// Property 1: clampScroll luôn trả về 0 <= clamped <= maxScroll hữu hạn;
	// khi đầu vào hữu hạn không âm thì maxScroll == max(0, contentH - viewportH).
	propClamp := func(scrollY, contentH, viewportH float32) bool {
		clamped, maxScroll := clampScroll(scrollY, contentH, viewportH)
		if !isFinite32(clamped) || !isFinite32(maxScroll) {
			return false
		}
		if maxScroll < 0 || clamped < 0 || clamped > maxScroll {
			return false
		}
		if isFinite32(contentH) && isFinite32(viewportH) && contentH >= 0 && viewportH >= 0 {
			wantMax := contentH - viewportH
			if wantMax < 0 {
				wantMax = 0
			}
			if math.Abs(float64(maxScroll-wantMax)) > 1e-4 {
				return false
			}
		}
		return true
	}
	if err := quick.Check(propClamp, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("clampScroll vi phạm invariant: %v", err)
	}

	// Edge cases cho clampScroll (NaN, ±Inf, âm).
	nan32 := float32(math.NaN())
	posInf32 := float32(math.Inf(1))
	negInf32 := float32(math.Inf(-1))
	for _, sy := range []float32{nan32, negInf32, -50, 0, 100, 1000, posInf32} {
		for _, ch := range []float32{nan32, negInf32, -10, 0, 500, posInf32} {
			for _, vh := range []float32{nan32, negInf32, -10, 0, 200, 600, posInf32} {
				clamped, maxScroll := clampScroll(sy, ch, vh)
				if !isFinite32(clamped) || !isFinite32(maxScroll) || clamped < 0 || clamped > maxScroll {
					t.Fatalf("clampScroll(%v, %v, %v) = (%v, %v) không hợp lệ", sy, ch, vh, clamped, maxScroll)
				}
			}
		}
	}

	// Property 2: computeScrollThumb.
	propThumb := func(tx, ty, tw, th, rawScroll, rawContent, rawVP uint16) bool {
		track := uiRect{
			X: float32(tx % 2000),
			Y: float32(ty % 2000),
			W: float32(tw%40) + 1,
			H: float32(th%2000) + 1,
		}
		contentH := float32(rawContent % 10000)
		viewportH := float32(rawVP % 10000)
		scrollY := float32(rawScroll%12000) - 500

		thumb := computeScrollThumb(track, scrollY, contentH, viewportH)
		if contentH <= viewportH {
			return thumb.IsEmpty()
		}
		if thumb.IsEmpty() || !isFinite32(thumb.X) || !isFinite32(thumb.Y) || !isFinite32(thumb.W) || !isFinite32(thumb.H) {
			return false
		}
		if thumb.H <= 0 || thumb.X != track.X || thumb.W != track.W {
			return false
		}
		if thumb.Y < track.Y || thumb.Y+thumb.H > track.Y+track.H+0.01 {
			return false
		}
		return true
	}
	if err := quick.Check(propThumb, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("computeScrollThumb vi phạm invariant: %v", err)
	}

	// Edge cases cho computeScrollThumb: track rỗng/non-finite hoặc contentH/viewportH non-finite.
	badTracks := []uiRect{
		{},
		{X: 0, Y: 0, W: 0, H: 100},
		{X: 0, Y: 0, W: 8, H: -10},
		{X: nan32, Y: 0, W: 8, H: 100},
		{X: 0, Y: posInf32, W: 8, H: 100},
	}
	for _, tr := range badTracks {
		if got := computeScrollThumb(tr, 50, 1000, 200); !got.IsEmpty() {
			t.Fatalf("track không hợp lệ %+v nhưng thumb = %+v", tr, got)
		}
	}
	validTrack := uiRect{X: 10, Y: 10, W: 8, H: 200}
	if got := computeScrollThumb(validTrack, 0, nan32, 200); !got.IsEmpty() {
		t.Fatalf("contentH=NaN nhưng thumb = %+v", got)
	}
	if got := computeScrollThumb(validTrack, 0, 1000, posInf32); !got.IsEmpty() {
		t.Fatalf("viewportH=+Inf nhưng thumb = %+v", got)
	}
}

func assertRectFinite(t *testing.T, name string, r uiRect) {
	t.Helper()
	if !isFinite32(r.X) || !isFinite32(r.Y) || !isFinite32(r.W) || !isFinite32(r.H) {
		t.Fatalf("rect %s chứa NaN/Inf: %+v", name, r)
	}
	if r.W < 0 || r.H < 0 {
		t.Fatalf("rect %s có kích thước âm: %+v", name, r)
	}
}

func assertLayoutFinite(t *testing.T, l uiLayout) {
	t.Helper()
	for name, v := range map[string]float32{
		"ClientW":       l.ClientW,
		"ClientH":       l.ClientH,
		"ContentH":      l.ContentH,
		"ScrollY":       l.ScrollY,
		"MaxScrollY":    l.MaxScrollY,
		"LogContentH":   l.LogContentH,
		"LogScrollY":    l.LogScrollY,
		"LogMaxScrollY": l.LogMaxScrollY,
	} {
		if !isFinite32(v) {
			t.Fatalf("trường %s chứa NaN/Inf: %v", name, v)
		}
	}
	rects := map[string]uiRect{
		"MainScrollTrack":       l.MainScrollTrack,
		"MainScrollThumb":       l.MainScrollThumb,
		"Header":                l.Header,
		"Title":                 l.Title,
		"VersionBadge":          l.VersionBadge,
		"StatusLine":            l.StatusLine,
		"ThemeBtn":              l.ThemeBtn,
		"NoticeBar":             l.NoticeBar,
		"NoticeText":            l.NoticeText,
		"UsagePanel":            l.UsagePanel,
		"ClaudeFivePie.Circle":  l.ClaudeFivePie.Circle,
		"ClaudeWeekPie.Circle":  l.ClaudeWeekPie.Circle,
		"SessionPanel":          l.SessionPanel,
		"AgyPanel":              l.AgyPanel,
		"AgyGemini.PingBtn":     l.AgyGemini.PingBtn,
		"AgyThirdParty.PingBtn": l.AgyThirdParty.PingBtn,
		"ActionsPanel":          l.ActionsPanel,
		"PingBtn":               l.PingBtn,
		"RefreshBtn":            l.RefreshBtn,
		"UsagePageBtn":          l.UsagePageBtn,
		"OpenLogBtn":            l.OpenLogBtn,
		"AutostartRow":          l.AutostartRow,
		"AutostartBox":          l.AutostartBox,
		"LogsPanel":             l.LogsPanel,
		"LogsConsole":           l.LogsConsole,
		"LogsViewport":          l.LogsViewport,
		"LogScrollTrack":        l.LogScrollTrack,
		"LogScrollThumb":        l.LogScrollThumb,
		"Footer":                l.Footer,
	}
	for name, r := range rects {
		assertRectFinite(t, name, r)
	}
}

func TestComputeUILayoutAndHitTest(t *testing.T) {
	sizes := []struct {
		w, h float32
	}{
		{420, 520},
		{540, 820},
		{900, 1000},
	}
	logCounts := []int{0, 5, 40}

	for _, sz := range sizes {
		for _, lc := range logCounts {
			t.Run(fmt.Sprintf("%dx%d_logs%d", int(sz.w), int(sz.h), lc), func(t *testing.T) {
				base := computeUILayout(sz.w, sz.h, 0, 0, lc)
				assertLayoutFinite(t, base)

				// Kiểm tra điểm ngoài cửa sổ luôn trả về hitNone.
				outsidePts := [][2]float32{
					{-1, 10},
					{10, -1},
					{sz.w, 10},
					{10, sz.h},
					{sz.w + 50, sz.h + 50},
					{float32(math.NaN()), 10},
					{10, float32(math.Inf(1))},
				}
				for _, pt := range outsidePts {
					if got := hitTestLayout(&base, pt[0], pt[1]); got != hitNone {
						t.Fatalf("điểm ngoài cửa sổ (%v, %v): got hit=%v, muốn hitNone", pt[0], pt[1], got)
					}
				}
				if got := hitTestLayout(nil, 10, 10); got != hitNone {
					t.Fatalf("hitTestLayout(nil) = %v, muốn hitNone", got)
				}

				// Với mỗi nút bấm tương tác, cuộn cho tâm nút nằm trong viewport rồi kiểm tra hitTestLayout.
				buttonSpecs := []struct {
					name string
					id   uiHitID
					pick func(uiLayout) uiRect
				}{
					{"ThemeBtn", hitThemeBtn, func(l uiLayout) uiRect { return l.ThemeBtn }},
					{"AgyGeminiPingBtn", hitAgyGeminiPingBtn, func(l uiLayout) uiRect { return l.AgyGemini.PingBtn }},
					{"Agy3PPingBtn", hitAgy3PPingBtn, func(l uiLayout) uiRect { return l.AgyThirdParty.PingBtn }},
					{"PingBtn", hitPingBtn, func(l uiLayout) uiRect { return l.PingBtn }},
					{"RefreshBtn", hitRefreshBtn, func(l uiLayout) uiRect { return l.RefreshBtn }},
					{"UsagePageBtn", hitUsagePageBtn, func(l uiLayout) uiRect { return l.UsagePageBtn }},
					{"OpenLogBtn", hitOpenLogBtn, func(l uiLayout) uiRect { return l.OpenLogBtn }},
					{"AutostartRow", hitAutostartCheck, func(l uiLayout) uiRect { return l.AutostartRow }},
				}

				for _, bs := range buttonSpecs {
					r0 := bs.pick(base)
					if r0.IsEmpty() {
						t.Fatalf("nút %s có rect rỗng ở %dx%d", bs.name, int(sz.w), int(sz.h))
					}
					// Cuộn để đưa nút vào giữa viewport (nếu cần).
					targetScroll := r0.Y + r0.H/2 - sz.h/2
					scrolled := computeUILayout(sz.w, sz.h, targetScroll, 0, lc)
					assertLayoutFinite(t, scrolled)
					r := bs.pick(scrolled)
					cx := r.X + r.W/2
					cy := r.Y + r.H/2
					if got := hitTestLayout(&scrolled, cx, cy); got != bs.id {
						t.Fatalf("hit-test %s tại tâm (%.1f, %.1f): got %v, muốn %v (rect=%+v)", bs.name, cx, cy, got, bs.id, r)
					}
					if !isInteractiveHit(bs.id) {
						t.Fatalf("isInteractiveHit(%v) = false, muốn true", bs.id)
					}
				}

				// Khi có nhiều log (40), thanh cuộn log phải xuất hiện và hit-test đúng khi cuộn tới vùng log.
				if lc == 40 {
					logScrollTarget := base.LogsConsole.Y + base.LogsConsole.H/2 - sz.h/2
					scrolled := computeUILayout(sz.w, sz.h, logScrollTarget, 0, lc)
					if scrolled.LogScrollThumb.IsEmpty() {
						t.Fatalf("logCount=40 nhưng LogScrollThumb rỗng")
					}
					cx := scrolled.LogScrollThumb.X + scrolled.LogScrollThumb.W/2
					cy := scrolled.LogScrollThumb.Y + scrolled.LogScrollThumb.H/2
					if got := hitTestLayout(&scrolled, cx, cy); got != hitLogScrollThumb {
						t.Fatalf("hit-test LogScrollThumb = %v, muốn hitLogScrollThumb", got)
					}
				}
			})
		}
	}

	// Kiểm tra isInteractiveHit cho các ID không tương tác (con trỏ mũi tên thường).
	for _, id := range []uiHitID{hitNone, hitMainScrollTrack, hitLogArea} {
		if isInteractiveHit(id) {
			t.Fatalf("isInteractiveHit(%v) = true, muốn false", id)
		}
	}
}

func TestSnapshotsAndLogsEqual(t *testing.T) {
	baseGroup := AgyGroupUISnapshot{
		FiveHourOK:      true,
		FiveHourPercent: 25.5,
		FiveHourValue:   "26%",
		FiveHourMeta:    "Còn 74%",
		WeekOK:          true,
		WeekPercent:     50.0,
		WeekValue:       "50%",
		WeekMeta:        "Còn 50%",
		NextPingText:    "14:00",
		LastPingText:    "09:00 15/06",
		Pinging:         false,
	}
	baseSnap := UISnapshot{
		TrayRunning:     true,
		FiveHourOK:      true,
		FiveHourPercent: 40.0,
		FiveHourValue:   "40%",
		FiveHourMeta:    "Còn 60%",
		WeekOK:          true,
		WeekPercent:     70.0,
		WeekValue:       "70%",
		WeekMeta:        "Còn 30%",
		LocalUsageText:  "120k token",
		NextPingText:    "15:00",
		LastPingText:    "10:00 15/06",
		NoticeText:      "ok",
		NoticeIsError:   false,
		Autostart:       true,
		Pinging:         false,
		Refreshing:      false,
		UpdatedAt:       "10:30:00",
		AgyAvailable:    true,
		AgyNoticeText:   "ready",
		AgyGemini:       baseGroup,
		AgyThirdParty:   baseGroup,
	}

	if !snapshotsEqual(baseSnap, baseSnap) {
		t.Fatal("snapshotsEqual trả false cho 2 snapshot giống hệt nhau")
	}

	// NaN == NaN trong floatEqual để tránh vẽ lại vô hạn khi gặp NaN.
	nanA := baseSnap
	nanB := baseSnap
	nanA.FiveHourPercent = math.NaN()
	nanB.FiveHourPercent = math.NaN()
	if !snapshotsEqual(nanA, nanB) {
		t.Fatal("snapshotsEqual phải coi NaN == NaN")
	}

	// Thay đổi từng field của UISnapshot đều phải trả false.
	mutators := []struct {
		name string
		fn   func(*UISnapshot)
	}{
		{"TrayRunning", func(s *UISnapshot) { s.TrayRunning = !s.TrayRunning }},
		{"FiveHourOK", func(s *UISnapshot) { s.FiveHourOK = !s.FiveHourOK }},
		{"FiveHourPercent", func(s *UISnapshot) { s.FiveHourPercent = 41.0 }},
		{"FiveHourValue", func(s *UISnapshot) { s.FiveHourValue = "41%" }},
		{"FiveHourMeta", func(s *UISnapshot) { s.FiveHourMeta = "khác" }},
		{"WeekOK", func(s *UISnapshot) { s.WeekOK = !s.WeekOK }},
		{"WeekPercent", func(s *UISnapshot) { s.WeekPercent = 71.0 }},
		{"WeekValue", func(s *UISnapshot) { s.WeekValue = "71%" }},
		{"WeekMeta", func(s *UISnapshot) { s.WeekMeta = "khác" }},
		{"LocalUsageText", func(s *UISnapshot) { s.LocalUsageText = "khác" }},
		{"NextPingText", func(s *UISnapshot) { s.NextPingText = "16:00" }},
		{"LastPingText", func(s *UISnapshot) { s.LastPingText = "11:00" }},
		{"NoticeText", func(s *UISnapshot) { s.NoticeText = "lỗi" }},
		{"NoticeIsError", func(s *UISnapshot) { s.NoticeIsError = true }},
		{"Autostart", func(s *UISnapshot) { s.Autostart = false }},
		{"Pinging", func(s *UISnapshot) { s.Pinging = true }},
		{"Refreshing", func(s *UISnapshot) { s.Refreshing = true }},
		{"UpdatedAt", func(s *UISnapshot) { s.UpdatedAt = "10:31:00" }},
		{"AgyAvailable", func(s *UISnapshot) { s.AgyAvailable = false }},
		{"AgyNoticeText", func(s *UISnapshot) { s.AgyNoticeText = "khác" }},
		{"AgyGemini.FiveHourOK", func(s *UISnapshot) { s.AgyGemini.FiveHourOK = false }},
		{"AgyGemini.FiveHourPercent", func(s *UISnapshot) { s.AgyGemini.FiveHourPercent = 99 }},
		{"AgyGemini.FiveHourValue", func(s *UISnapshot) { s.AgyGemini.FiveHourValue = "99%" }},
		{"AgyGemini.FiveHourMeta", func(s *UISnapshot) { s.AgyGemini.FiveHourMeta = "khác" }},
		{"AgyGemini.WeekOK", func(s *UISnapshot) { s.AgyGemini.WeekOK = false }},
		{"AgyGemini.WeekPercent", func(s *UISnapshot) { s.AgyGemini.WeekPercent = 99 }},
		{"AgyGemini.WeekValue", func(s *UISnapshot) { s.AgyGemini.WeekValue = "99%" }},
		{"AgyGemini.WeekMeta", func(s *UISnapshot) { s.AgyGemini.WeekMeta = "khác" }},
		{"AgyGemini.NextPingText", func(s *UISnapshot) { s.AgyGemini.NextPingText = "khác" }},
		{"AgyGemini.LastPingText", func(s *UISnapshot) { s.AgyGemini.LastPingText = "khác" }},
		{"AgyGemini.Pinging", func(s *UISnapshot) { s.AgyGemini.Pinging = true }},
		{"AgyThirdParty.Pinging", func(s *UISnapshot) { s.AgyThirdParty.Pinging = true }},
	}
	for _, m := range mutators {
		other := baseSnap
		m.fn(&other)
		if snapshotsEqual(baseSnap, other) {
			t.Errorf("snapshotsEqual trả true khi field %s đã thay đổi", m.name)
		}
	}

	// Kiểm tra logEntriesEqual.
	baseLogs := []LogEntry{
		{Time: "10:00:01", Level: LogLevelInfo, Module: "ui", Message: "khởi động", Raw: "raw1"},
		{Time: "10:00:02", Level: LogLevelError, Module: "pinger", Message: "lỗi mạng", Raw: "raw2"},
	}
	cloneLogs := append([]LogEntry(nil), baseLogs...)
	if !logEntriesEqual(baseLogs, cloneLogs) {
		t.Fatal("logEntriesEqual trả false cho 2 slice giống nhau")
	}
	if !logEntriesEqual(nil, []LogEntry{}) {
		t.Fatal("logEntriesEqual phải trả true cho nil và slice rỗng")
	}
	if logEntriesEqual(baseLogs, baseLogs[:1]) {
		t.Fatal("logEntriesEqual trả true khi khác độ dài")
	}

	logMutators := []struct {
		name string
		fn   func(*LogEntry)
	}{
		{"Time", func(e *LogEntry) { e.Time = "10:00:09" }},
		{"Level", func(e *LogEntry) { e.Level = LogLevelWarn }},
		{"Module", func(e *LogEntry) { e.Module = "scheduler" }},
		{"Message", func(e *LogEntry) { e.Message = "khác" }},
		{"Raw", func(e *LogEntry) { e.Raw = "raw-diff" }},
	}
	for _, m := range logMutators {
		diff := append([]LogEntry(nil), baseLogs...)
		m.fn(&diff[1])
		if logEntriesEqual(baseLogs, diff) {
			t.Errorf("logEntriesEqual trả true khi LogEntry.%s đã thay đổi", m.name)
		}
	}
}

func TestGdiplusBackBufferNoHandleLeak(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	procGetDC := user32DLL.NewProc("GetDC")
	procReleaseDC := user32DLL.NewProc("ReleaseDC")
	procGetGuiResources := user32DLL.NewProc("GetGuiResources")

	const grGDIObjects = 0
	getGDIHandles := func() uint32 {
		cnt, _, _ := procGetGuiResources.Call(uintptr(windows.CurrentProcess()), grGDIObjects)
		return uint32(cnt)
	}

	dc, _, err := procGetDC.Call(0)
	if dc == 0 {
		t.Fatalf("GetDC(0) thất bại: %v", err)
	}
	defer procReleaseDC.Call(0, dc)

	p := paletteFor(ThemeDark)
	runCycle := func() {
		gdip, err := startGdiplus()
		if err != nil {
			t.Fatalf("startGdiplus thất bại: %v", err)
		}

		var bb backBuffer
		if err := bb.Ensure(dc, 540, 820); err != nil {
			gdip.Close()
			t.Fatalf("backBuffer.Ensure(540, 820) thất bại: %v", err)
		}

		g, err := newGdipGraphics(bb.memDC)
		if err != nil {
			bb.Close()
			gdip.Close()
			t.Fatalf("newGdipGraphics thất bại: %v", err)
		}
		fonts := newGdipFontSet(bb.memDC, 96)

		g.Clear(p.Canvas)
		g.FillRect(10, 10, 100, 40, p.Surface)
		g.FillRoundRect(20, 60, 200, 48, 8, p.Accent)
		g.StrokeRoundRect(20, 60, 200, 48, 8, 1.5, p.Border)
		g.FillDonutArc(120, 180, 44, 34, -90, 360, p.Track)
		g.FillDonutArc(120, 180, 44, 34, -90, 210, p.Success)
		g.FillCheckmark(200, 160, 18, p.AccentText)
		g.DrawText("Claude Keeper — Tiếng Việt", 20, 250, 300, 24, fonts.Font(fontBodyBold), p.TextPrimary, textAlignLeft, true)
		if w := g.MeasureTextWidth("14:25:36", fonts.Font(fontMono)); w <= 0 {
			t.Fatalf("MeasureTextWidth trả về %v, muốn > 0", w)
		}

		// Đóng Graphics gắn với memDC cũ trước khi resize backBuffer, rồi tạo lại để vẽ sau resize.
		g.Close()
		if err := bb.Ensure(dc, 640, 900); err != nil {
			fonts.Close()
			bb.Close()
			gdip.Close()
			t.Fatalf("backBuffer.Ensure(640, 900) thất bại: %v", err)
		}
		g2, err := newGdipGraphics(bb.memDC)
		if err != nil {
			fonts.Close()
			bb.Close()
			gdip.Close()
			t.Fatalf("newGdipGraphics sau resize thất bại: %v", err)
		}
		g2.Clear(p.Canvas)
		g2.Close()

		fonts.Close()
		bb.Close()
		gdip.Close()
	}

	// 1 vòng warmup để GDI+ khởi tạo pool nội bộ.
	runCycle()
	before := getGDIHandles()

	const iterations = 40
	for i := 0; i < iterations; i++ {
		runCycle()
	}

	after := getGDIHandles()
	t.Logf("GDI handle count: before=%d after=%d delta=%d (iterations=%d)", before, after, int(after)-int(before), iterations)
	if int(after)-int(before) > 2 {
		t.Fatalf("phát hiện rò rỉ GDI handle: before=%d, after=%d (tăng %d > 2 sau %d vòng)", before, after, int(after)-int(before), iterations)
	}
}

func TestUILaunchSysProcAttrDoesNotHideWindow(t *testing.T) {
	attr := uiLaunchSysProcAttr()
	if attr == nil {
		t.Fatal("uiLaunchSysProcAttr() trả về nil")
	}
	if attr.HideWindow {
		t.Fatal("uiLaunchSysProcAttr().HideWindow = true, muốn false để tránh ẩn cửa sổ UI ở lần mở đầu tiên")
	}
	if attr.CreationFlags != createNoWindow {
		t.Fatalf("uiLaunchSysProcAttr().CreationFlags = %#x, muốn %#x", attr.CreationFlags, createNoWindow)
	}
}
