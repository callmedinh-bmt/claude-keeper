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
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/quick"
	"time"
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
			want  any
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

func TestConfigureUIRuntime(t *testing.T) {
	restoreEnv := func(t *testing.T, key string) {
		t.Helper()
		orig, ok := os.LookupEnv(key)
		t.Cleanup(func() {
			if ok {
				_ = os.Setenv(key, orig)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}

	t.Run("defaults_when_env_empty", func(t *testing.T) {
		t.Setenv("GOGPU_GRAPHICS_API", "")
		t.Setenv("GOGPU_RENDER_MODE", "")
		t.Setenv("GOGPU_TEXT_MODE", "")
		t.Setenv("GOGC", "")

		origGC := debug.SetGCPercent(100)
		t.Cleanup(func() { debug.SetGCPercent(origGC) })

		configureUIRuntime()

		if got := os.Getenv("GOGPU_GRAPHICS_API"); got != "dx12" {
			t.Errorf("GOGPU_GRAPHICS_API = %q, muốn %q", got, "dx12")
		}
		if got := os.Getenv("GOGPU_RENDER_MODE"); got != "cpu" {
			t.Errorf("GOGPU_RENDER_MODE = %q, muốn %q", got, "cpu")
		}
		if got := os.Getenv("GOGPU_TEXT_MODE"); got != "vector" {
			t.Errorf("GOGPU_TEXT_MODE = %q, muốn %q", got, "vector")
		}
		if gotGC := debug.SetGCPercent(origGC); gotGC != 100 {
			t.Errorf("GC percent = %d, muốn 100 (không được siết GOGC)", gotGC)
		}
	})

	t.Run("preserves_existing_env", func(t *testing.T) {
		t.Setenv("GOGPU_GRAPHICS_API", "vulkan")
		t.Setenv("GOGPU_RENDER_MODE", "gpu")
		t.Setenv("GOGPU_TEXT_MODE", "bitmap")
		t.Setenv("GOGC", "80")

		origGC := debug.SetGCPercent(80)
		t.Cleanup(func() { debug.SetGCPercent(origGC) })

		configureUIRuntime()

		if got := os.Getenv("GOGPU_GRAPHICS_API"); got != "vulkan" {
			t.Errorf("GOGPU_GRAPHICS_API = %q, muốn %q", got, "vulkan")
		}
		if got := os.Getenv("GOGPU_RENDER_MODE"); got != "gpu" {
			t.Errorf("GOGPU_RENDER_MODE = %q, muốn %q", got, "gpu")
		}
		if got := os.Getenv("GOGPU_TEXT_MODE"); got != "bitmap" {
			t.Errorf("GOGPU_TEXT_MODE = %q, muốn %q", got, "bitmap")
		}
		if got := os.Getenv("GOGC"); got != "80" {
			t.Errorf("GOGC = %q, muốn %q", got, "80")
		}
		if gotGC := debug.SetGCPercent(origGC); gotGC != 80 {
			t.Errorf("GC percent = %d, muốn 80 (không được ghi đè khi GOGC đã đặt)", gotGC)
		}
	})

	t.Run("property_partial_env_overrides", func(t *testing.T) {
		for _, k := range []string{"GOGPU_GRAPHICS_API", "GOGPU_RENDER_MODE", "GOGPU_TEXT_MODE", "GOGC"} {
			restoreEnv(t, k)
		}
		origGC := debug.SetGCPercent(100)
		t.Cleanup(func() { debug.SetGCPercent(origGC) })

		cleanVal := func(s string, empty bool) string {
			if empty {
				return ""
			}
			s = strings.ReplaceAll(s, "\x00", "")
			if s == "" {
				return "custom"
			}
			return s
		}

		prop := func(e1, e2, e3, e4 bool, v1, v2, v3, v4 string) bool {
			a1 := cleanVal(v1, e1)
			a2 := cleanVal(v2, e2)
			a3 := cleanVal(v3, e3)
			a4 := cleanVal(v4, e4)

			_ = os.Setenv("GOGPU_GRAPHICS_API", a1)
			_ = os.Setenv("GOGPU_RENDER_MODE", a2)
			_ = os.Setenv("GOGPU_TEXT_MODE", a3)
			_ = os.Setenv("GOGC", a4)
			debug.SetGCPercent(100)

			configureUIRuntime()

			want1 := a1
			if want1 == "" {
				want1 = "dx12"
			}
			want2 := a2
			if want2 == "" {
				want2 = "cpu"
			}
			want3 := a3
			if want3 == "" {
				want3 = "vector"
			}
			wantGC := 100
			gotGC := debug.SetGCPercent(origGC)

			return os.Getenv("GOGPU_GRAPHICS_API") == want1 &&
				os.Getenv("GOGPU_RENDER_MODE") == want2 &&
				os.Getenv("GOGPU_TEXT_MODE") == want3 &&
				os.Getenv("GOGC") == a4 &&
				gotGC == wantGC
		}
		if err := quick.Check(prop, &quick.Config{MaxCount: 100}); err != nil {
			t.Fatalf("configureUIRuntime vi phạm invariant: %v", err)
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
