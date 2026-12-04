package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	agyUsageTimeout = 20 * time.Second
	noteAgyNotFound = "Chưa cài Antigravity CLI (agy)"
)

var errAgyNotFound = errors.New("không tìm thấy lệnh agy trong PATH")

// AgyGroup đại diện cho 1 nhóm quota trong Antigravity CLI.
type AgyGroup string

const (
	AgyGroupGemini     AgyGroup = "gemini"
	AgyGroupThirdParty AgyGroup = "third_party"
)

// AgyServerUsage lưu usage của cả 2 nhóm quota Antigravity và cũng là định dạng file cache.
type AgyServerUsage struct {
	Gemini     ServerUsage `json:"gemini"`
	ThirdParty ServerUsage `json:"third_party"`
	FetchedAt  time.Time   `json:"fetched_at"`
}

// AgyUsageSnapshot chứa trạng thái usage Antigravity để hiển thị trên tray và UI.
type AgyUsageSnapshot struct {
	Usage     AgyServerUsage
	Stale     bool
	Note      string
	Available bool
}

// GroupSnapshot trích UsageSnapshot cho 1 nhóm quota cụ thể để dùng chung các helper hiển thị.
func (s AgyUsageSnapshot) GroupSnapshot(group AgyGroup) UsageSnapshot {
	u := s.Usage.ThirdParty
	if group == AgyGroupGemini {
		u = s.Usage.Gemini
	}
	if u.FetchedAt.IsZero() {
		u.FetchedAt = s.Usage.FetchedAt
	}
	return UsageSnapshot{Usage: u, Stale: s.Stale, Note: s.Note}
}

type agyUsageResponse struct {
	Status  string `json:"status"`
	Command *struct {
		Data *struct {
			Groups []agyUsageGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type agyUsageGroup struct {
	Name    string           `json:"name"`
	Buckets []agyUsageBucket `json:"buckets"`
}

type agyUsageBucket struct {
	ID                string   `json:"id"`
	Window            string   `json:"window"`
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time"`
}

// ParseAgyUsage đọc JSON từ `agy usage --json`; bucket hỏng hoặc thiếu được bỏ qua,
// chỉ trả lỗi khi status không hợp lệ hoặc không đọc được cửa sổ nào.
func ParseAgyUsage(data []byte) (AgyServerUsage, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil || top == nil {
		return AgyServerUsage{}, errors.New("response agy usage không phải JSON object")
	}
	var resp agyUsageResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return AgyServerUsage{}, fmt.Errorf("không đọc được JSON agy usage: %w", err)
	}
	if resp.Status != "" && resp.Status != "SUCCESS" {
		return AgyServerUsage{}, fmt.Errorf("agy usage trả trạng thái %q", resp.Status)
	}
	if resp.Command == nil || resp.Command.Data == nil {
		return AgyServerUsage{}, errors.New("response agy usage thiếu command.data")
	}

	var usage AgyServerUsage
	for _, g := range resp.Command.Data.Groups {
		for _, b := range g.Buckets {
			group, ok := classifyAgyGroup(b.ID, g.Name)
			if !ok {
				continue
			}
			win := parseAgyBucketWindow(b)
			if win == nil {
				continue
			}
			dst := &usage.ThirdParty
			if group == AgyGroupGemini {
				dst = &usage.Gemini
			}
			switch {
			case b.Window == "5h" || strings.HasSuffix(b.ID, "-5h"):
				if dst.FiveHour == nil {
					dst.FiveHour = win
				}
			case b.Window == "weekly" || strings.HasSuffix(b.ID, "-weekly"):
				if dst.SevenDay == nil {
					dst.SevenDay = win
				}
			}
		}
	}

	if usage.Gemini.FiveHour == nil && usage.Gemini.SevenDay == nil &&
		usage.ThirdParty.FiveHour == nil && usage.ThirdParty.SevenDay == nil {
		return AgyServerUsage{}, errors.New("response agy usage không có cửa sổ hợp lệ")
	}
	return usage, nil
}

func classifyAgyGroup(bucketID, groupName string) (AgyGroup, bool) {
	if strings.HasPrefix(bucketID, "gemini-") {
		return AgyGroupGemini, true
	}
	if strings.HasPrefix(bucketID, "3p-") {
		return AgyGroupThirdParty, true
	}
	lower := strings.ToLower(groupName)
	if strings.Contains(lower, "gemini") {
		return AgyGroupGemini, true
	}
	if strings.Contains(lower, "claude") || strings.Contains(lower, "gpt") {
		return AgyGroupThirdParty, true
	}
	return "", false
}

func parseAgyBucketWindow(b agyUsageBucket) *UsageWindow {
	if b.RemainingFraction == nil {
		return nil
	}
	rem := *b.RemainingFraction
	if math.IsNaN(rem) || math.IsInf(rem, 0) || rem < 0 || rem > 1 {
		return nil
	}
	pct := (1 - rem) * 100
	if pct <= 0 {
		pct = 0 // tránh -0 và sai số dấu phẩy động âm
	} else if pct > 100 {
		pct = 100
	}
	w := &UsageWindow{Percent: pct}
	if b.ResetTime != "" {
		if t, err := time.Parse(time.RFC3339Nano, b.ResetTime); err == nil && t.Year() > 1970 {
			w.ResetsAt = t
		}
	}
	return w
}

// AgyAvailable kiểm tra lệnh `agy` có trong PATH hay không.
func AgyAvailable() bool {
	_, err := exec.LookPath("agy")
	return err == nil
}

// AgyUsageClient lấy và cache usage của Antigravity CLI, giữ tối thiểu usageMinGap giữa 2 lần gọi.
type AgyUsageClient struct {
	cachePath string
	fetch     func(ctx context.Context) (AgyServerUsage, error)
	now       func() time.Time

	mu          sync.Mutex
	snap        AgyUsageSnapshot
	lastAttempt time.Time
}

// NewAgyUsageClient nạp cache (nếu có) và kiểm tra sẵn khả năng chạy lệnh `agy`.
func NewAgyUsageClient(cachePath string) *AgyUsageClient {
	c := &AgyUsageClient{
		cachePath: cachePath,
		fetch:     fetchAgyUsage,
		now:       nowFunc,
	}
	avail := AgyAvailable()
	if cachePath != "" {
		if data, err := os.ReadFile(cachePath); err == nil {
			var u AgyServerUsage
			if err := json.Unmarshal(data, &u); err == nil && !u.FetchedAt.IsZero() {
				c.snap = AgyUsageSnapshot{Usage: u, Stale: true}
			} else {
				moduleLog("agy-usage").Warn("cache usage Antigravity hỏng, bỏ qua", "path", cachePath)
			}
		}
	}
	c.snap.Available = avail
	if !avail {
		c.snap.Note = noteAgyNotFound
	}
	return c
}

// NewDefaultAgyUsageClient dùng file cache agy_usage.json trong appDir.
func NewDefaultAgyUsageClient(appDir string) *AgyUsageClient {
	return NewAgyUsageClient(filepath.Join(appDir, "agy_usage.json"))
}

// Snapshot trả về ảnh chụp usage hiện có, không gọi CLI.
func (c *AgyUsageClient) Snapshot() AgyUsageSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snap
}

// Refresh gọi `agy usage --json` nếu qua usageMinGap; không giữ mutex khi chạy lệnh ngoài.
func (c *AgyUsageClient) Refresh(ctx context.Context) AgyUsageSnapshot {
	log := moduleLog("agy-usage")
	c.mu.Lock()
	now := c.now()
	if !c.lastAttempt.IsZero() && now.Sub(c.lastAttempt) < usageMinGap {
		log.Info("bỏ qua lần gọi (gọi quá sát)", "last_attempt", c.lastAttempt.Format(time.RFC3339))
		s := c.snap
		c.mu.Unlock()
		return s
	}
	c.lastAttempt = now // đặt trước khi nhả khoá để chặn các lần gọi song song
	fetchFn := c.fetch
	c.mu.Unlock()

	if fetchFn == nil {
		fetchFn = fetchAgyUsage
	}
	log.Info("bắt đầu lấy usage Antigravity")
	usage, err := fetchFn(ctx)

	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.snap.Stale = !c.snap.Usage.FetchedAt.IsZero()
		if errors.Is(err, errAgyNotFound) {
			c.snap.Available = false
			c.snap.Note = noteAgyNotFound
		} else if c.snap.Usage.FetchedAt.IsZero() {
			c.snap.Note = "Không lấy được usage Antigravity (xem log)"
		} else {
			c.snap.Note = ""
		}
		log.Warn("lấy usage Antigravity thất bại, giữ số cũ", "err", err)
		return c.snap
	}

	usage.FetchedAt = now
	c.snap = AgyUsageSnapshot{
		Usage:     usage,
		Available: true,
	}
	if err := c.saveCache(usage); err != nil {
		log.Warn("không ghi được cache usage Antigravity", "err", err)
	}
	log.Info("đã lấy usage Antigravity")
	return c.snap
}

func (c *AgyUsageClient) saveCache(u AgyServerUsage) error {
	if c.cachePath == "" {
		return nil
	}
	data, err := json.Marshal(u)
	if err != nil {
		return fmt.Errorf("marshal cache: %w", err)
	}
	tmp := c.cachePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("ghi %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, c.cachePath); err != nil {
		return fmt.Errorf("rename cache: %w", err)
	}
	return nil
}

// ResetSource trả về adapter ResetSource cho 1 nhóm quota Antigravity.
func (c *AgyUsageClient) ResetSource(group AgyGroup) ResetSource {
	return &agyResetSource{client: c, group: group}
}

type agyResetSource struct {
	client *AgyUsageClient
	group  AgyGroup
}

func (r *agyResetSource) FiveHourReset() time.Time {
	snap := r.client.Snapshot().GroupSnapshot(r.group)
	if w := snap.Usage.FiveHour; w != nil {
		return w.ResetsAt
	}
	return time.Time{}
}

func (r *agyResetSource) Refresh(ctx context.Context) UsageSnapshot {
	return r.client.Refresh(ctx).GroupSnapshot(r.group)
}

func fetchAgyUsage(ctx context.Context) (AgyServerUsage, error) {
	agyPath, err := exec.LookPath("agy")
	if err != nil {
		return AgyServerUsage{}, fmt.Errorf("%w: %v", errAgyNotFound, err)
	}

	workDir := filepath.Join(os.TempDir(), "claude-keeper-agy")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return AgyServerUsage{}, fmt.Errorf("không tạo được thư mục tạm %s: %w", workDir, err)
	}

	ctx, cancel := context.WithTimeout(ctx, agyUsageTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, agyPath, "usage", "--json")
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		errOut := strings.TrimSpace(stderr.String())
		if errOut == "" {
			errOut = strings.TrimSpace(string(out))
		}
		if len(errOut) > maxLoggedOutput {
			errOut = errOut[:maxLoggedOutput] + "..."
		}
		if ctx.Err() != nil {
			return AgyServerUsage{}, fmt.Errorf("agy usage quá thời gian %s: %w (output: %q)", agyUsageTimeout, ctx.Err(), errOut)
		}
		return AgyServerUsage{}, fmt.Errorf("agy usage lỗi: %w (output: %q)", err, errOut)
	}
	return ParseAgyUsage(out)
}
