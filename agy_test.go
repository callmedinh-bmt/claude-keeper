package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/quick"
	"time"
)

// --- Property-based tests (testing/quick): ParseAgyUsage ---

func TestPropParseAgyUsageInvariants(t *testing.T) {
	// Invariant 1: Mọi remaining_fraction hợp lệ trong [0, 1] đều cho
	// 0 <= Percent <= 100, không NaN/Inf, không -0, và khớp (1 - rem) * 100 (sai số < 1e-9).
	propValidFraction := func(u uint64) bool {
		rem := float64(u) / float64(math.MaxUint64)
		payload := fmt.Sprintf(`{
			"status":"SUCCESS",
			"command":{"data":{"groups":[
				{"name":"Gemini","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":%.17g}]}
			]}}
		}`, rem)
		got, err := ParseAgyUsage([]byte(payload))
		if err != nil || got.Gemini.FiveHour == nil {
			return false
		}
		pct := got.Gemini.FiveHour.Percent
		if math.IsNaN(pct) || math.IsInf(pct, 0) || pct < 0 || pct > 100 {
			return false
		}
		if pct == 0 && math.Signbit(pct) {
			return false // không được là -0
		}
		want := (1 - rem) * 100
		return math.Abs(pct-want) < 1e-9
	}
	if err := quick.Check(propValidFraction, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("ParseAgyUsage vi phạm invariant 1 (remaining_fraction trong [0,1]): %v", err)
	}

	// Kiểm tra tường minh các điểm biên của [0, 1] (đặc biệt rem=1 -> pct=+0, rem=0 -> pct=100).
	for _, rem := range []float64{0, 1e-16, 0.25, 0.5, 0.75, 1 - 1e-16, 1} {
		payload := fmt.Sprintf(`{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":%.17g}]}]}}}`, rem)
		got, err := ParseAgyUsage([]byte(payload))
		if err != nil || got.Gemini.FiveHour == nil {
			t.Fatalf("rem=%v: lỗi không mong đợi: %v", rem, err)
		}
		pct := got.Gemini.FiveHour.Percent
		if math.IsNaN(pct) || math.IsInf(pct, 0) || pct < 0 || pct > 100 || (pct == 0 && math.Signbit(pct)) {
			t.Fatalf("rem=%v: pct=%v (signbit=%v) không hợp lệ", rem, pct, math.Signbit(pct))
		}
		if diff := math.Abs(pct - (1-rem)*100); diff >= 1e-9 {
			t.Fatalf("rem=%v: pct=%v lệch (1-rem)*100=%v (diff=%v)", rem, pct, (1-rem)*100, diff)
		}
	}

	// Invariant 2: Mọi remaining_fraction ngoài [0, 1] (< 0 hoặc > 1) không bao giờ được chấp nhận thành window hợp lệ.
	propInvalidFraction := func(raw float64, sign bool) bool {
		if math.IsNaN(raw) || math.IsInf(raw, 0) {
			return true
		}
		// Đưa về giá trị hữu hạn chắc chắn ngoài [0, 1] và format được qua JSON.
		abs := math.Abs(raw)
		if abs > 1e100 {
			abs = math.Mod(abs, 1e12)
		}
		var bad float64
		if sign {
			bad = -1e-9 - abs
		} else {
			bad = 1 + 1e-9 + abs
		}
		payload := fmt.Sprintf(`{
			"status":"SUCCESS",
			"command":{"data":{"groups":[
				{"name":"Gemini","buckets":[
					{"id":"gemini-5h","window":"5h","remaining_fraction":%.17g},
					{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.5}
				]}
			]}}
		}`, bad)
		got, err := ParseAgyUsage([]byte(payload))
		if err != nil {
			return false
		}
		return got.Gemini.FiveHour == nil && got.Gemini.SevenDay != nil
	}
	if err := quick.Check(propInvalidFraction, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("ParseAgyUsage vi phạm invariant 2 (remaining_fraction ngoài [0,1]): %v", err)
	}

	// Khi chỉ có bucket remaining_fraction ngoài [0, 1], ParseAgyUsage phải trả lỗi.
	for _, bad := range []float64{-1e-12, -0.01, -100, 1 + 1e-12, 1.01, 2, 100} {
		payload := fmt.Sprintf(`{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":%.17g}]}]}}}`, bad)
		if _, err := ParseAgyUsage([]byte(payload)); err == nil {
			t.Fatalf("remaining_fraction=%v ngoài [0,1] phải trả lỗi", bad)
		}
	}

	// Invariant 3: Mọi reset_time có năm <= 1970 luôn cho ResetsAt.IsZero() == true;
	// mọi reset_time có năm > 1970 được parse đúng về UTC/epoch tương đương.
	propResetTime := func(yearRaw uint16, monthRaw, dayRaw, hourRaw, minRaw, secRaw uint8, nsecRaw uint32, offsetMin int8) bool {
		year := int(yearRaw%2500) + 1 // 1..2500
		month := time.Month(int(monthRaw%12) + 1)
		day := int(dayRaw%28) + 1
		hour := int(hourRaw % 24)
		min := int(minRaw % 60)
		sec := int(secRaw % 60)
		nsec := int(nsecRaw % 1_000_000_000)

		loc := time.FixedZone("TZ", int(offsetMin)*60)
		ts := time.Date(year, month, day, hour, min, sec, nsec, loc)
		resetStr := ts.Format(time.RFC3339Nano)

		payload := fmt.Sprintf(`{
			"status":"SUCCESS",
			"command":{"data":{"groups":[
				{"name":"Gemini","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.5,"reset_time":%q}]}
			]}}
		}`, resetStr)
		got, err := ParseAgyUsage([]byte(payload))
		if err != nil || got.Gemini.FiveHour == nil {
			return false
		}
		parsed := got.Gemini.FiveHour.ResetsAt
		if year <= 1970 {
			return parsed.IsZero()
		}
		return !parsed.IsZero() && parsed.Equal(ts) && parsed.UTC().Equal(ts.UTC()) && parsed.UnixNano() == ts.UnixNano()
	}
	if err := quick.Check(propResetTime, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatalf("ParseAgyUsage vi phạm invariant 3 (reset_time theo năm <= 1970 / > 1970): %v", err)
	}

	// Trường hợp biên ngay ranh giới năm 1970 và 1971.
	boundaryTimes := []struct {
		raw      string
		wantZero bool
	}{
		{"0001-01-01T00:00:00Z", true},
		{"1970-01-01T00:00:00Z", true},
		{"1970-12-31T23:59:59.999999999Z", true},
		{"1971-01-01T00:00:00Z", false},
		{"2026-12-04T18:30:00.123456Z", false},
	}
	for _, tc := range boundaryTimes {
		payload := fmt.Sprintf(`{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.5,"reset_time":%q}]}]}}}`, tc.raw)
		got, err := ParseAgyUsage([]byte(payload))
		if err != nil || got.Gemini.FiveHour == nil {
			t.Fatalf("reset_time=%q: lỗi %v", tc.raw, err)
		}
		if got.Gemini.FiveHour.ResetsAt.IsZero() != tc.wantZero {
			t.Fatalf("reset_time=%q: IsZero=%v, want %v", tc.raw, got.Gemini.FiveHour.ResetsAt.IsZero(), tc.wantZero)
		}
		if !tc.wantZero {
			wantT, _ := time.Parse(time.RFC3339Nano, tc.raw)
			if !got.Gemini.FiveHour.ResetsAt.Equal(wantT) {
				t.Fatalf("reset_time=%q: got %v, want %v", tc.raw, got.Gemini.FiveHour.ResetsAt, wantT)
			}
		}
	}
}

// --- Edge-case tests: ParseAgyUsage ---

func TestParseAgyUsageEdgeCases(t *testing.T) {
	t.Run("unusable_inputs", func(t *testing.T) {
		cases := map[string]string{
			"empty":           "",
			"null":            "null",
			"malformed_json":  `{"status":"SUCCESS",`,
			"array":           `[]`,
			"empty_object":    `{}`,
			"status_error":    `{"status":"ERROR","command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.5}]}]}}}`,
			"missing_command": `{"status":"SUCCESS"}`,
			"missing_data":    `{"status":"SUCCESS","command":{}}`,
			"missing_groups":  `{"status":"SUCCESS","command":{"data":{}}}`,
			"empty_groups":    `{"status":"SUCCESS","command":{"data":{"groups":[]}}}`,
			"missing_rem":     `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"gemini-5h","window":"5h"}]}]}}}`,
		}
		for name, raw := range cases {
			if _, err := ParseAgyUsage([]byte(raw)); err == nil {
				t.Errorf("%s: phải trả lỗi nhưng nhận nil", name)
			}
		}
	})

	t.Run("real_agy_usage_json_payload_two_groups", func(t *testing.T) {
		payload := `{
			"status": "SUCCESS",
			"command": {
				"name": "usage",
				"data": {
					"groups": [
						{
							"name": "Gemini",
							"buckets": [
								{
									"id": "gemini-5h",
									"window": "5h",
									"remaining_fraction": 0.75,
									"reset_time": "2026-12-04T20:00:00Z"
								},
								{
									"id": "gemini-weekly",
									"window": "weekly",
									"remaining_fraction": 0.4,
									"reset_time": "2026-12-10T00:00:00Z"
								}
							]
						},
						{
							"name": "Claude / GPT",
							"buckets": [
								{
									"id": "3p-5h",
									"window": "5h",
									"remaining_fraction": 0.2,
									"reset_time": "2026-12-04T21:30:00Z"
								},
								{
									"id": "3p-weekly",
									"window": "weekly",
									"remaining_fraction": 0.9,
									"reset_time": "2026-12-11T00:00:00Z"
								}
							]
						}
					]
				}
			}
		}`
		u, err := ParseAgyUsage([]byte(payload))
		if err != nil {
			t.Fatalf("ParseAgyUsage lỗi: %v", err)
		}
		if u.Gemini.FiveHour == nil || math.Abs(u.Gemini.FiveHour.Percent-25) > 1e-9 {
			t.Fatalf("Gemini 5h = %+v, want 25%%", u.Gemini.FiveHour)
		}
		if u.Gemini.SevenDay == nil || math.Abs(u.Gemini.SevenDay.Percent-60) > 1e-9 {
			t.Fatalf("Gemini weekly = %+v, want 60%%", u.Gemini.SevenDay)
		}
		if u.ThirdParty.FiveHour == nil || math.Abs(u.ThirdParty.FiveHour.Percent-80) > 1e-9 {
			t.Fatalf("ThirdParty 5h = %+v, want 80%%", u.ThirdParty.FiveHour)
		}
		if u.ThirdParty.SevenDay == nil || math.Abs(u.ThirdParty.SevenDay.Percent-10) > 1e-9 {
			t.Fatalf("ThirdParty weekly = %+v, want 10%%", u.ThirdParty.SevenDay)
		}
	})

	t.Run("fallback_by_group_name_without_prefix", func(t *testing.T) {
		payload := `{
			"status": "SUCCESS",
			"command": {
				"data": {
					"groups": [
						{
							"name": "Google Gemini Models",
							"buckets": [
								{"id": "quota-5h", "remaining_fraction": 0.5, "reset_time": "2026-12-04T19:00:00Z"},
								{"id": "quota-weekly", "remaining_fraction": 0.8}
							]
						},
						{
							"name": "Anthropic Claude",
							"buckets": [
								{"id": "custom-5h", "remaining_fraction": 0.25}
							]
						},
						{
							"name": "OpenAI GPT",
							"buckets": [
								{"id": "custom-weekly", "remaining_fraction": 0.1}
							]
						},
						{
							"name": "Unknown Group",
							"buckets": [
								{"id": "unknown-5h", "remaining_fraction": 0.0}
							]
						}
					]
				}
			}
		}`
		u, err := ParseAgyUsage([]byte(payload))
		if err != nil {
			t.Fatalf("ParseAgyUsage lỗi: %v", err)
		}
		if u.Gemini.FiveHour == nil || math.Abs(u.Gemini.FiveHour.Percent-50) > 1e-9 {
			t.Fatalf("Gemini 5h fallback = %+v, want 50%%", u.Gemini.FiveHour)
		}
		if u.Gemini.SevenDay == nil || math.Abs(u.Gemini.SevenDay.Percent-20) > 1e-9 {
			t.Fatalf("Gemini weekly fallback = %+v, want 20%%", u.Gemini.SevenDay)
		}
		if u.ThirdParty.FiveHour == nil || math.Abs(u.ThirdParty.FiveHour.Percent-75) > 1e-9 {
			t.Fatalf("Claude 5h fallback = %+v, want 75%%", u.ThirdParty.FiveHour)
		}
		if u.ThirdParty.SevenDay == nil || math.Abs(u.ThirdParty.SevenDay.Percent-90) > 1e-9 {
			t.Fatalf("GPT weekly fallback = %+v, want 90%%", u.ThirdParty.SevenDay)
		}
	})
}

// --- Tests: AgyUsageClient ---

func TestAgyUsageClientCacheAndRefresh(t *testing.T) {
	t.Run("loads_valid_cache_from_disk_as_stale_and_ignores_corrupt", func(t *testing.T) {
		dir := t.TempDir()
		cachePath := filepath.Join(dir, "agy_usage.json")
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

		cached := AgyServerUsage{
			Gemini:     ServerUsage{FiveHour: &UsageWindow{Percent: 35, ResetsAt: now.Add(2 * time.Hour)}},
			ThirdParty: ServerUsage{FiveHour: &UsageWindow{Percent: 70, ResetsAt: now.Add(3 * time.Hour)}},
			FetchedAt:  now.Add(-5 * time.Minute),
		}
		writeJSONFile(t, cachePath, cached)

		c := NewAgyUsageClient(cachePath)
		snap := c.Snapshot()
		if !snap.Stale {
			t.Fatalf("cache nạp từ đĩa phải có Stale=true")
		}
		if snap.Usage.Gemini.FiveHour == nil || snap.Usage.Gemini.FiveHour.Percent != 35 {
			t.Fatalf("Gemini cache = %+v", snap.Usage.Gemini.FiveHour)
		}
		if snap.Usage.ThirdParty.FiveHour == nil || snap.Usage.ThirdParty.FiveHour.Percent != 70 {
			t.Fatalf("ThirdParty cache = %+v", snap.Usage.ThirdParty.FiveHour)
		}

		// Cache hỏng phải bị bỏ qua không panic.
		corruptPath := filepath.Join(dir, "corrupt.json")
		if err := os.WriteFile(corruptPath, []byte("{bad-json"), 0o644); err != nil {
			t.Fatal(err)
		}
		corruptClient := NewAgyUsageClient(corruptPath)
		if !corruptClient.Snapshot().Usage.FetchedAt.IsZero() {
			t.Fatalf("cache hỏng phải có FetchedAt zero")
		}
	})

	t.Run("refresh_success_saves_atomic_cache_and_respects_min_gap", func(t *testing.T) {
		cachePath := filepath.Join(t.TempDir(), "agy_usage.json")
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		var calls atomic.Int32

		c := NewAgyUsageClient(cachePath)
		c.now = func() time.Time { return now }
		c.fetch = func(ctx context.Context) (AgyServerUsage, error) {
			calls.Add(1)
			return AgyServerUsage{
				Gemini:     ServerUsage{FiveHour: &UsageWindow{Percent: 25, ResetsAt: now.Add(4 * time.Hour)}},
				ThirdParty: ServerUsage{SevenDay: &UsageWindow{Percent: 15, ResetsAt: now.Add(48 * time.Hour)}},
			}, nil
		}

		snap := c.Refresh(context.Background())
		if snap.Stale || !snap.Available || snap.Note != "" {
			t.Fatalf("Refresh thành công trả snapshot sai: %+v", snap)
		}
		if !snap.Usage.FetchedAt.Equal(now) {
			t.Fatalf("FetchedAt = %v, want %v", snap.Usage.FetchedAt, now)
		}
		if _, err := os.Stat(cachePath + ".tmp"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("file tạm .tmp phải được rename xong, err=%v", err)
		}
		reloaded := NewAgyUsageClient(cachePath).Snapshot()
		if !reloaded.Stale || reloaded.Usage.Gemini.FiveHour == nil || reloaded.Usage.Gemini.FiveHour.Percent != 25 {
			t.Fatalf("reloaded cache = %+v", reloaded)
		}

		// Gọi lại trong khoảng usageMinGap (60s) phải bị chặn.
		now = now.Add(usageMinGap - time.Second)
		c.Refresh(context.Background())
		if calls.Load() != 1 {
			t.Fatalf("gọi sát nhau trong usageMinGap vẫn gọi fetch %d lần", calls.Load())
		}

		// Đủ usageMinGap phải gọi lại.
		now = now.Add(time.Second)
		c.Refresh(context.Background())
		if calls.Load() != 2 {
			t.Fatalf("sau usageMinGap phải gọi lại, tổng calls=%d", calls.Load())
		}
	})

	t.Run("concurrent_refresh_only_executes_once", func(t *testing.T) {
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		var calls atomic.Int32
		started := make(chan struct{}, 1)
		gate := make(chan struct{})

		c := NewAgyUsageClient("")
		c.now = func() time.Time { return now }
		c.fetch = func(ctx context.Context) (AgyServerUsage, error) {
			calls.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			<-gate
			return AgyServerUsage{
				Gemini: ServerUsage{FiveHour: &UsageWindow{Percent: 40, ResetsAt: now.Add(3 * time.Hour)}},
			}, nil
		}

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Refresh(context.Background())
		}()

		<-started
		const burst = 10
		for i := 0; i < burst; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = c.Refresh(context.Background())
			}()
		}
		close(gate)
		wg.Wait()

		if calls.Load() != 1 {
			t.Fatalf("gọi Refresh đồng thời phải chỉ chạy fetch 1 lần, chạy %d lần", calls.Load())
		}
	})

	t.Run("errAgyNotFound_keeps_old_data_and_marks_stale_unavailable", func(t *testing.T) {
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		failNotFound := false

		c := NewAgyUsageClient(filepath.Join(t.TempDir(), "agy_usage.json"))
		c.now = func() time.Time { return now }
		c.fetch = func(ctx context.Context) (AgyServerUsage, error) {
			if failNotFound {
				return AgyServerUsage{}, fmt.Errorf("%w: not in PATH", errAgyNotFound)
			}
			return AgyServerUsage{
				Gemini:     ServerUsage{FiveHour: &UsageWindow{Percent: 55, ResetsAt: now.Add(2 * time.Hour)}},
				ThirdParty: ServerUsage{FiveHour: &UsageWindow{Percent: 88, ResetsAt: now.Add(3 * time.Hour)}},
			}, nil
		}

		// Lần 1 thành công để có số cũ.
		first := c.Refresh(context.Background())
		if first.Stale || !first.Available {
			t.Fatalf("lần đầu phải thành công và Available=true: %+v", first)
		}

		// Lần 2 gặp errAgyNotFound sau usageMinGap.
		failNotFound = true
		now = now.Add(usageMinGap + time.Second)
		second := c.Refresh(context.Background())
		if !second.Stale || second.Available || second.Note != noteAgyNotFound {
			t.Fatalf("khi errAgyNotFound phải giữ Stale=true, Available=false, Note=%q; got %+v", noteAgyNotFound, second)
		}
		if second.Usage.Gemini.FiveHour == nil || second.Usage.Gemini.FiveHour.Percent != 55 {
			t.Fatalf("phải giữ lại số cũ của Gemini, got %+v", second.Usage.Gemini.FiveHour)
		}
		if second.Usage.ThirdParty.FiveHour == nil || second.Usage.ThirdParty.FiveHour.Percent != 88 {
			t.Fatalf("phải giữ lại số cũ của ThirdParty, got %+v", second.Usage.ThirdParty.FiveHour)
		}
	})
}

// --- Tests: AgyUsageClient.ResetSource + Scheduler ---

func TestAgyResetSourceAndSchedulerVerifyStopsOnNotFound(t *testing.T) {
	now := base
	gemReset := base.Add(4 * time.Hour)
	tpReset := base.Add(2 * time.Hour)

	c := NewAgyUsageClient("")
	c.now = func() time.Time { return now }
	returnNotFound := false
	c.fetch = func(ctx context.Context) (AgyServerUsage, error) {
		if returnNotFound {
			return AgyServerUsage{}, errAgyNotFound
		}
		return AgyServerUsage{
			Gemini:     ServerUsage{FiveHour: &UsageWindow{Percent: 10, ResetsAt: gemReset}},
			ThirdParty: ServerUsage{FiveHour: &UsageWindow{Percent: 20, ResetsAt: tpReset}},
		}, nil
	}

	gemSrc := c.ResetSource(AgyGroupGemini)
	tpSrc := c.ResetSource(AgyGroupThirdParty)

	if !gemSrc.FiveHourReset().IsZero() || !tpSrc.FiveHourReset().IsZero() {
		t.Fatalf("chưa refresh thì FiveHourReset phải zero")
	}

	gemSnap := gemSrc.Refresh(context.Background())
	if !gemSrc.FiveHourReset().Equal(gemReset) {
		t.Fatalf("Gemini FiveHourReset = %v, want %v", gemSrc.FiveHourReset(), gemReset)
	}
	if !tpSrc.FiveHourReset().Equal(tpReset) {
		t.Fatalf("ThirdParty FiveHourReset = %v, want %v", tpSrc.FiveHourReset(), tpReset)
	}
	if gemSnap.Usage.FiveHour == nil || gemSnap.Usage.FiveHour.Percent != 10 || !gemSnap.Usage.FetchedAt.Equal(now) {
		t.Fatalf("gemSrc.Refresh trả về sai: %+v", gemSnap)
	}

	// Scheduler.verifyStep phải dừng re-ping ngay khi ResetSource trả Note == noteAgyNotFound.
	now = now.Add(usageMinGap + time.Second)
	store := NewStateStore(filepath.Join(t.TempDir(), "agy_gemini_state.json"))
	pings := 0
	sched := NewScheduler(store, func(context.Context) error { pings++; return nil }, nil)
	sched.now = func() time.Time { return now }
	sched.SetResetSource(gemSrc)

	if err := sched.PingNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pings != 1 || sched.verifySince.IsZero() {
		t.Fatalf("sau PingNow: pings=%d verifySince=%v", pings, sched.verifySince)
	}

	// Qua verifyGrace và vượt usageMinGap, fetch trả errAgyNotFound -> verifyStep phải dừng xác minh và không re-ping.
	returnNotFound = true
	now = now.Add(verifyGrace)
	sched.verifyStep(context.Background())
	if pings != 1 || !sched.verifySince.IsZero() {
		t.Fatalf("khi Note == noteAgyNotFound phải dừng xác minh và không re-ping: pings=%d verifySince=%v", pings, sched.verifySince)
	}
}

// --- Tests: agyModelForGroup ---

func TestAgyModelForGroup(t *testing.T) {
	t.Setenv("AGY_GEMINI_MODEL", "")
	t.Setenv("AGY_CLAUDE_MODEL", "")

	if got := agyModelForGroup(AgyGroupGemini); got != defaultAgyGeminiModel {
		t.Fatalf("default Gemini model = %q, want %q", got, defaultAgyGeminiModel)
	}
	if got := agyModelForGroup(AgyGroupThirdParty); got != defaultAgyThirdPartyModel {
		t.Fatalf("default ThirdParty model = %q, want %q", got, defaultAgyThirdPartyModel)
	}

	// Whitespace-only phải quay về mặc định.
	t.Setenv("AGY_GEMINI_MODEL", "   \t  ")
	t.Setenv("AGY_CLAUDE_MODEL", "   ")
	if got := agyModelForGroup(AgyGroupGemini); got != defaultAgyGeminiModel {
		t.Fatalf("whitespace Gemini model = %q, want default %q", got, defaultAgyGeminiModel)
	}
	if got := agyModelForGroup(AgyGroupThirdParty); got != defaultAgyThirdPartyModel {
		t.Fatalf("whitespace ThirdParty model = %q, want default %q", got, defaultAgyThirdPartyModel)
	}

	// Override có khoảng trắng bao quanh phải được TrimSpace.
	t.Setenv("AGY_GEMINI_MODEL", "  gemini-custom-pro  ")
	t.Setenv("AGY_CLAUDE_MODEL", "\tclaude-opus-custom\n")
	if got := agyModelForGroup(AgyGroupGemini); got != "gemini-custom-pro" {
		t.Fatalf("override Gemini model = %q, want %q", got, "gemini-custom-pro")
	}
	if got := agyModelForGroup(AgyGroupThirdParty); got != "claude-opus-custom" {
		t.Fatalf("override ThirdParty model = %q, want %q", got, "claude-opus-custom")
	}
}

// --- Tests: BuildAgyGroupUISnapshot & UIController Antigravity integration ---

func TestBuildAgyGroupUISnapshot(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local)
	fiveReset := now.Add(3 * time.Hour)
	weekReset := now.Add(48 * time.Hour)
	lastPing := now.Add(-2 * time.Hour)
	nextPing := now.Add(3*time.Hour + time.Minute)
	fetchedAt := now.Add(-10 * time.Minute)

	t.Run("full_stale_and_pinging", func(t *testing.T) {
		srv := UsageSnapshot{
			Usage: ServerUsage{
				FiveHour:  &UsageWindow{Percent: 32.4, ResetsAt: fiveReset},
				SevenDay:  &UsageWindow{Percent: 77.6, ResetsAt: weekReset},
				FetchedAt: fetchedAt,
			},
			Stale: true,
		}
		got := BuildAgyGroupUISnapshot(srv, lastPing, nextPing, now, true)
		if !got.FiveHourOK || got.FiveHourPercent != 32.4 || got.FiveHourValue != "32%" {
			t.Fatalf("FiveHour sai: %+v", got)
		}
		if !strings.Contains(got.FiveHourMeta, "Còn 68%") || !strings.Contains(got.FiveHourMeta, "cũ lúc "+fetchedAt.Local().Format("15:04")) {
			t.Fatalf("FiveHourMeta = %q", got.FiveHourMeta)
		}
		if !got.WeekOK || got.WeekPercent != 77.6 || got.WeekValue != "78%" {
			t.Fatalf("Week sai: %+v", got)
		}
		if !strings.Contains(got.WeekMeta, "Còn 22%") || !strings.Contains(got.WeekMeta, viWeekday(weekReset.Local().Weekday())) {
			t.Fatalf("WeekMeta = %q", got.WeekMeta)
		}
		if got.NextPingText != nextPing.Local().Format("15:04") {
			t.Fatalf("NextPingText = %q, want %q", got.NextPingText, nextPing.Local().Format("15:04"))
		}
		if got.LastPingText != lastPing.Local().Format("15:04 02/01") {
			t.Fatalf("LastPingText = %q, want %q", got.LastPingText, lastPing.Local().Format("15:04 02/01"))
		}
		if !got.Pinging {
			t.Fatalf("Pinging phải là true")
		}
	})

	t.Run("empty_windows_and_due_next_ping", func(t *testing.T) {
		got := BuildAgyGroupUISnapshot(UsageSnapshot{}, time.Time{}, time.Time{}, now, false)
		if got.FiveHourOK || got.FiveHourValue != "--" || got.FiveHourMeta != "Chưa có dữ liệu từ server" {
			t.Fatalf("FiveHour rỗng sai: %+v", got)
		}
		if got.WeekOK || got.WeekValue != "--" || got.WeekMeta != "Chưa có dữ liệu từ server" {
			t.Fatalf("Week rỗng sai: %+v", got)
		}
		if got.NextPingText != "Đang đến hạn" {
			t.Fatalf("NextPingText = %q, want Đang đến hạn", got.NextPingText)
		}
		if got.LastPingText != "Chưa gửi lần nào" {
			t.Fatalf("LastPingText = %q, want Chưa gửi lần nào", got.LastPingText)
		}
		if got.Pinging {
			t.Fatalf("Pinging phải là false")
		}
	})
}

func newTestUIControllerWithAgy(
	t *testing.T,
	appDir string,
	now *time.Time,
	claudeUsage *UsageClient,
	claudeSched *Scheduler,
	agyUsage *AgyUsageClient,
	gemStore, tpStore *StateStore,
	gemSched, tpSched *Scheduler,
) *UIController {
	t.Helper()
	store := NewStateStore(filepath.Join(appDir, "state.json"))
	ctrl := NewUIController(appDir, store, claudeUsage, claudeSched, func() bool { return true })
	ctrl.now = func() time.Time { return *now }
	ctrl.agyAvailableFn = func() bool { return true }
	ctrl.readLocalFn = func(time.Time) (SessionUsage, error) { return SessionUsage{}, nil }
	ctrl.autostartGet = func() bool { return false }
	ctrl.autostartSet = func(bool) error { return nil }
	ctrl.AttachAntigravity(gemStore, tpStore, agyUsage, gemSched, tpSched)
	return ctrl
}

func TestUIControllerAttachAntigravityAndReloadLocal(t *testing.T) {
	appDir := t.TempDir()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	oldPing := now.Add(-3 * time.Hour)
	newGemPing := now.Add(-15 * time.Minute)
	newTPPing := now.Add(-5 * time.Minute)

	gemStore := NewStateStore(filepath.Join(appDir, "agy_gemini_state.json"))
	tpStore := NewStateStore(filepath.Join(appDir, "agy_3p_state.json"))
	if err := gemStore.SetLastPing(oldPing); err != nil {
		t.Fatal(err)
	}
	if err := tpStore.SetLastPing(oldPing); err != nil {
		t.Fatal(err)
	}

	agyCachePath := filepath.Join(appDir, "agy_usage.json")
	writeJSONFile(t, agyCachePath, AgyServerUsage{
		Gemini:     ServerUsage{FiveHour: &UsageWindow{Percent: 12, ResetsAt: now.Add(time.Hour)}},
		ThirdParty: ServerUsage{FiveHour: &UsageWindow{Percent: 22, ResetsAt: now.Add(time.Hour)}},
		FetchedAt:  now.Add(-30 * time.Minute),
	})
	agyUsage := NewAgyUsageClient(agyCachePath)

	ctrl := newTestUIControllerWithAgy(t, appDir, &now, nil, nil, agyUsage, gemStore, tpStore, nil, nil)
	initSnap := ctrl.Snapshot()
	if !initSnap.AgyAvailable {
		t.Fatalf("AgyAvailable phải true")
	}
	if initSnap.AgyGemini.FiveHourPercent != 12 || initSnap.AgyThirdParty.FiveHourPercent != 22 {
		t.Fatalf("AttachAntigravity không nạp agyServer ban đầu: gem=%v tp=%v", initSnap.AgyGemini.FiveHourPercent, initSnap.AgyThirdParty.FiveHourPercent)
	}

	// Mô phỏng tiến trình tray nền ghi các file mới hơn ra đĩa.
	if err := NewStateStore(filepath.Join(appDir, "agy_gemini_state.json")).SetLastPing(newGemPing); err != nil {
		t.Fatal(err)
	}
	if err := NewStateStore(filepath.Join(appDir, "agy_3p_state.json")).SetLastPing(newTPPing); err != nil {
		t.Fatal(err)
	}
	writeJSONFile(t, agyCachePath, AgyServerUsage{
		Gemini:     ServerUsage{FiveHour: &UsageWindow{Percent: 66, ResetsAt: now.Add(4 * time.Hour)}},
		ThirdParty: ServerUsage{FiveHour: &UsageWindow{Percent: 84, ResetsAt: now.Add(4 * time.Hour)}},
		FetchedAt:  now.Add(-1 * time.Minute),
	})

	snap := ctrl.ReloadLocal()
	if snap.AgyGemini.LastPingText != newGemPing.Local().Format("15:04 02/01") {
		t.Fatalf("ReloadLocal không đồng bộ agy_gemini_state.json: got %q", snap.AgyGemini.LastPingText)
	}
	if snap.AgyThirdParty.LastPingText != newTPPing.Local().Format("15:04 02/01") {
		t.Fatalf("ReloadLocal không đồng bộ agy_3p_state.json: got %q", snap.AgyThirdParty.LastPingText)
	}
	if !snap.AgyGemini.FiveHourOK || snap.AgyGemini.FiveHourPercent != 66 {
		t.Fatalf("ReloadLocal không đồng bộ agy_usage.json cho Gemini: %+v", snap.AgyGemini)
	}
	if !snap.AgyThirdParty.FiveHourOK || snap.AgyThirdParty.FiveHourPercent != 84 {
		t.Fatalf("ReloadLocal không đồng bộ agy_usage.json cho ThirdParty: %+v", snap.AgyThirdParty)
	}
}

func TestUIControllerRefreshServerCallsBothClaudeAndAgy(t *testing.T) {
	appDir := t.TempDir()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)

	credPath := filepath.Join(appDir, "credentials.json")
	writeJSONFile(t, credPath, map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken": "test-token",
			"expiresAt":   now.Add(time.Hour).UnixMilli(),
		},
	})

	var claudeCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claudeCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"five_hour":{"utilization":33,"resets_at":"2026-12-04T17:00:00Z"}}`))
	}))
	defer srv.Close()

	claudeUsage := NewUsageClient(credPath, filepath.Join(appDir, "usage.json"))
	claudeUsage.url = srv.URL
	claudeUsage.now = func() time.Time { return now }

	var agyCalls atomic.Int32
	agyUsage := NewAgyUsageClient(filepath.Join(appDir, "agy_usage.json"))
	agyUsage.now = func() time.Time { return now }
	agyUsage.fetch = func(ctx context.Context) (AgyServerUsage, error) {
		agyCalls.Add(1)
		return AgyServerUsage{
			Gemini:     ServerUsage{FiveHour: &UsageWindow{Percent: 45, ResetsAt: now.Add(3 * time.Hour)}},
			ThirdParty: ServerUsage{FiveHour: &UsageWindow{Percent: 90, ResetsAt: now.Add(4 * time.Hour)}},
		}, nil
	}

	ctrl := newTestUIControllerWithAgy(t, appDir, &now, claudeUsage, nil, agyUsage, nil, nil, nil, nil)
	snap := ctrl.RefreshServer(context.Background())

	if claudeCalls.Load() != 1 || agyCalls.Load() != 1 {
		t.Fatalf("RefreshServer phải gọi cả Claude (%d) và AGY (%d)", claudeCalls.Load(), agyCalls.Load())
	}
	if !snap.FiveHourOK || snap.FiveHourPercent != 33 {
		t.Fatalf("Claude snapshot sai: ok=%v pct=%v", snap.FiveHourOK, snap.FiveHourPercent)
	}
	if !snap.AgyGemini.FiveHourOK || snap.AgyGemini.FiveHourPercent != 45 {
		t.Fatalf("AGY Gemini snapshot sai: %+v", snap.AgyGemini)
	}
	if !snap.AgyThirdParty.FiveHourOK || snap.AgyThirdParty.FiveHourPercent != 90 {
		t.Fatalf("AGY ThirdParty snapshot sai: %+v", snap.AgyThirdParty)
	}
}

func TestUIControllerPingAgyNow(t *testing.T) {
	t.Run("nil_scheduler_sets_agy_action_err", func(t *testing.T) {
		appDir := t.TempDir()
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
		ctrl := newTestUIControllerWithAgy(t, appDir, &now, nil, nil, nil, nil, nil, nil, nil)

		gemSnap := ctrl.PingAgyNow(context.Background(), AgyGroupGemini)
		if !strings.Contains(gemSnap.AgyNoticeText, "AGY Gemini") {
			t.Fatalf("nil Gemini scheduler phải báo lỗi AGY Gemini, got %q", gemSnap.AgyNoticeText)
		}
		tpSnap := ctrl.PingAgyNow(context.Background(), AgyGroupThirdParty)
		if !strings.Contains(tpSnap.AgyNoticeText, "AGY Claude/GPT") {
			t.Fatalf("nil ThirdParty scheduler phải báo lỗi AGY Claude/GPT, got %q", tpSnap.AgyNoticeText)
		}
	})

	t.Run("success_and_failure_paths", func(t *testing.T) {
		appDir := t.TempDir()
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
		gemStore := NewStateStore(filepath.Join(appDir, "agy_gemini_state.json"))
		tpStore := NewStateStore(filepath.Join(appDir, "agy_3p_state.json"))

		failTP := true
		gemSched := NewScheduler(gemStore, func(context.Context) error { return nil }, nil)
		gemSched.now = func() time.Time { return now }
		tpSched := NewScheduler(tpStore, func(context.Context) error {
			if failTP {
				return errors.New("agy crashed")
			}
			return nil
		}, nil)
		tpSched.now = func() time.Time { return now }

		ctrl := newTestUIControllerWithAgy(t, appDir, &now, nil, nil, nil, gemStore, tpStore, gemSched, tpSched)

		// Thất bại trước -> đặt AgyNoticeText.
		failSnap := ctrl.PingAgyNow(context.Background(), AgyGroupThirdParty)
		if !strings.Contains(failSnap.AgyNoticeText, "Mở phiên AGY Claude/GPT thất bại") {
			t.Fatalf("lỗi PingAgyNow sai: %q", failSnap.AgyNoticeText)
		}

		// Thành công cho Gemini -> xoá AgyNoticeText và cập nhật LastPingText.
		okSnap := ctrl.PingAgyNow(context.Background(), AgyGroupGemini)
		if okSnap.AgyNoticeText != "" {
			t.Fatalf("sau khi PingAgyNow thành công AgyNoticeText phải rỗng, got %q", okSnap.AgyNoticeText)
		}
		if okSnap.AgyGemini.LastPingText != now.Local().Format("15:04 02/01") {
			t.Fatalf("AgyGemini.LastPingText = %q, want %q", okSnap.AgyGemini.LastPingText, now.Local().Format("15:04 02/01"))
		}
	})

	t.Run("blocks_concurrent_duplicate_calls_per_group", func(t *testing.T) {
		appDir := t.TempDir()
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
		gemStore := NewStateStore(filepath.Join(appDir, "agy_gemini_state.json"))
		tpStore := NewStateStore(filepath.Join(appDir, "agy_3p_state.json"))

		var gemCalls, tpCalls atomic.Int32
		gemStarted := make(chan struct{}, 1)
		gemGate := make(chan struct{})
		gemSched := NewScheduler(gemStore, func(context.Context) error {
			gemCalls.Add(1)
			select {
			case gemStarted <- struct{}{}:
			default:
			}
			<-gemGate
			return nil
		}, nil)
		gemSched.now = func() time.Time { return now }

		tpSched := NewScheduler(tpStore, func(context.Context) error {
			tpCalls.Add(1)
			return nil
		}, nil)
		tpSched.now = func() time.Time { return now }

		ctrl := newTestUIControllerWithAgy(t, appDir, &now, nil, nil, nil, gemStore, tpStore, gemSched, tpSched)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctrl.PingAgyNow(ctx, AgyGroupGemini)
		}()

		select {
		case <-gemStarted:
		case <-ctx.Done():
			t.Fatal("timeout chờ PingAgyNow Gemini bắt đầu")
		}

		// Nhóm Gemini đang chạy -> gọi trùng phải trả AgyGemini.Pinging=true và không chạy thêm;
		// nhóm ThirdParty độc lập vẫn phải chạy bình thường.
		var burstWG sync.WaitGroup
		for i := 0; i < 8; i++ {
			burstWG.Add(1)
			go func() {
				defer burstWG.Done()
				s := ctrl.PingAgyNow(ctx, AgyGroupGemini)
				if !s.AgyGemini.Pinging {
					t.Errorf("PingAgyNow Gemini trùng lặp trả Pinging=false khi đợt đầu chưa xong")
				}
			}()
		}
		tpSnap := ctrl.PingAgyNow(ctx, AgyGroupThirdParty)
		if tpSnap.AgyThirdParty.LastPingText != now.Local().Format("15:04 02/01") {
			t.Fatalf("nhóm ThirdParty không được bị chặn khi Gemini đang ping: %q", tpSnap.AgyThirdParty.LastPingText)
		}
		burstWG.Wait()

		close(gemGate)
		wg.Wait()

		if gemCalls.Load() != 1 {
			t.Fatalf("số lần PingAgyNow Gemini thực thi = %d, want 1", gemCalls.Load())
		}
		if tpCalls.Load() != 1 {
			t.Fatalf("số lần PingAgyNow ThirdParty thực thi = %d, want 1", tpCalls.Load())
		}
		if finalSnap := ctrl.Snapshot(); finalSnap.AgyGemini.Pinging || finalSnap.AgyThirdParty.Pinging {
			t.Fatalf("sau khi hoàn tất vẫn còn cờ Pinging: gem=%v tp=%v", finalSnap.AgyGemini.Pinging, finalSnap.AgyThirdParty.Pinging)
		}
	})
}
