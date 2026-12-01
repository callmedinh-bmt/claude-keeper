package main

import (
	"bytes"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"github.com/gogpu/ui/event"
	"github.com/gogpu/ui/geometry"
	"github.com/gogpu/ui/state"
	"github.com/gogpu/ui/widget"
)

// LogLevel biểu diễn mức độ của một dòng nhật ký slog.
type LogLevel string

const (
	LogLevelDebug LogLevel = "DEBUG"
	LogLevelInfo  LogLevel = "INFO"
	LogLevelWarn  LogLevel = "WARN"
	LogLevelError LogLevel = "ERROR"
)

// LogEntry lưu thông tin đã tách từ một dòng log để hiển thị lên giao diện.
type LogEntry struct {
	Time    string
	Level   LogLevel
	Module  string
	Message string
	Raw     string
}

type logKV struct {
	key string
	val string
}

const (
	maxLogTailBytes  int64   = 32 * 1024
	logRowHeight     float32 = 22
	logPadX          float32 = 8
	logPadY          float32 = 6
	logMinHeight     float32 = 60
	logDefaultWidth  float32 = 440
	logFontSize      float32 = 12
	logEmptyFontSize float32 = 12
	logColGap        float32 = 6
)

var (
	_ widget.Widget    = (*logViewWidget)(nil)
	_ widget.Lifecycle = (*logViewWidget)(nil)
)

// ParseLogLine tách một dòng log định dạng slog.NewTextHandler thành LogEntry.
func ParseLogLine(line string) LogEntry {
	pairs := parseSlogPairs(line)
	if len(pairs) == 0 {
		return fallbackLogEntry(line)
	}

	var (
		entry    LogEntry
		hasLevel bool
		hasMsg   bool
		msg      string
		extras   []string
	)
	for _, kv := range pairs {
		switch kv.key {
		case "time":
			entry.Time = formatLogTime(kv.val)
		case "level":
			hasLevel = true
			entry.Level = normalizeLogLevel(kv.val)
		case "module":
			entry.Module = kv.val
		case "msg":
			hasMsg = true
			msg = kv.val
		default:
			extras = append(extras, kv.key+"="+kv.val)
		}
	}

	if !hasLevel && !hasMsg {
		return fallbackLogEntry(line)
	}
	if !hasLevel {
		entry.Level = LogLevelInfo
	}
	entry.Message = buildLogMessage(msg, extras)
	entry.Raw = line
	return entry
}

func fallbackLogEntry(line string) LogEntry {
	return LogEntry{
		Level:   LogLevelInfo,
		Message: strings.TrimSpace(line),
		Raw:     line,
	}
}

func buildLogMessage(msg string, extras []string) string {
	if msg != "" && len(extras) > 0 {
		return msg + " (" + strings.Join(extras, ", ") + ")"
	}
	if msg != "" {
		return msg
	}
	return strings.Join(extras, " ")
}

func formatLogTime(raw string) string {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.Local().Format("15:04:05")
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.Local().Format("15:04:05")
	}
	runes := []rune(raw)
	if len(runes) > 8 {
		return string(runes[:8])
	}
	return raw
}

func normalizeLogLevel(raw string) LogLevel {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case string(LogLevelDebug):
		return LogLevelDebug
	case string(LogLevelInfo):
		return LogLevelInfo
	case string(LogLevelWarn):
		return LogLevelWarn
	case string(LogLevelError):
		return LogLevelError
	default:
		return LogLevelInfo
	}
}

// parseSlogPairs đọc lần lượt các cặp key=value (có hoặc không có dấu nháy kép).
func parseSlogPairs(line string) []logKV {
	var pairs []logKV
	n := len(line)
	i := 0
	for i < n {
		for i < n && isLogSpace(line[i]) {
			i++
		}
		if i >= n {
			break
		}
		keyStart := i
		for i < n && line[i] != '=' && !isLogSpace(line[i]) {
			i++
		}
		if i >= n || line[i] != '=' {
			continue
		}
		key := line[keyStart:i]
		i++ // bỏ qua '='
		val, next := readLogValue(line, i)
		i = next
		if key != "" {
			pairs = append(pairs, logKV{key: key, val: val})
		}
	}
	return pairs
}

func readLogValue(line string, start int) (string, int) {
	n := len(line)
	if start >= n {
		return "", n
	}
	if line[start] != '"' {
		end := start
		for end < n && !isLogSpace(line[end]) {
			end++
		}
		return line[start:end], end
	}

	var b strings.Builder
	i := start + 1
	for i < n {
		ch := line[i]
		if ch == '\\' && i+1 < n {
			b.WriteByte(unescapeLogByte(line[i+1]))
			i += 2
			continue
		}
		if ch == '"' {
			return b.String(), i + 1
		}
		b.WriteByte(ch)
		i++
	}
	return b.String(), n
}

func unescapeLogByte(b byte) byte {
	switch b {
	case '"', '\\':
		return b
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 't':
		return '\t'
	default:
		return b
	}
}

func isLogSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

// ReadRecentLogs đọc tối đa maxLines dòng log mới nhất từ phần cuối file (tối đa 32KB),
// trả về theo thứ tự đảo ngược (dòng mới nhất ở index 0).
func ReadRecentLogs(path string, maxLines int) []LogEntry {
	if path == "" || maxLines <= 0 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil
	}

	trimmedHead := false
	if info.Size() > maxLogTailBytes {
		if _, err := f.Seek(info.Size()-maxLogTailBytes, io.SeekStart); err != nil {
			return nil
		}
		trimmedHead = true
	}

	data, err := io.ReadAll(io.LimitReader(f, maxLogTailBytes))
	if err != nil || len(data) == 0 {
		return nil
	}
	if trimmedHead {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			return nil
		}
		data = data[idx+1:]
	}

	rawLines := strings.Split(string(data), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, raw := range rawLines {
		if strings.TrimSpace(raw) != "" {
			lines = append(lines, strings.TrimRight(raw, "\r"))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}

	entries := make([]LogEntry, len(lines))
	for i := range lines {
		entries[i] = ParseLogLine(lines[len(lines)-1-i])
	}
	return entries
}

// logLevelColor chọn màu hiển thị tương ứng với mức log trên palette hiện tại.
func logLevelColor(level LogLevel, p uiPalette) widget.Color {
	switch level {
	case LogLevelError:
		return p.Danger
	case LogLevelWarn:
		return p.Warning
	case LogLevelInfo:
		return p.Info
	case LogLevelDebug:
		return p.TextMuted
	default:
		return p.Info
	}
}

// logViewWidget vẽ danh sách LogEntry có màu theo mức độ, tự cập nhật khi signal thay đổi.
type logViewWidget struct {
	widget.WidgetBase
	entriesSig state.Signal[[]LogEntry]
	palette    uiPalette
}

func newLogViewWidget(entriesSig state.Signal[[]LogEntry], p uiPalette) *logViewWidget {
	w := &logViewWidget{
		entriesSig: entriesSig,
		palette:    p,
	}
	w.SetVisible(true)
	w.SetEnabled(true)
	return w
}

func (w *logViewWidget) Mount(ctx widget.Context) {
	if w.entriesSig == nil || ctx == nil {
		return
	}
	sched := ctx.Scheduler()
	if sched == nil {
		return
	}
	b := state.BindToScheduler(w.entriesSig, w, sched)
	w.AddBinding(b)
}

func (w *logViewWidget) Unmount() {}

func (w *logViewWidget) Event(_ widget.Context, _ event.Event) bool {
	return false
}

func (w *logViewWidget) Children() []widget.Widget {
	return nil
}

func (w *logViewWidget) Layout(_ widget.Context, constraints geometry.Constraints) geometry.Size {
	width := logDefaultWidth
	if !math.IsInf(float64(constraints.MaxWidth), 0) && !math.IsNaN(float64(constraints.MaxWidth)) && constraints.MaxWidth > 0 {
		width = constraints.MaxWidth
	}
	var count int
	if w.entriesSig != nil {
		count = len(w.entriesSig.Get())
	}
	height := float32(count)*logRowHeight + logPadY*2
	if height < logMinHeight {
		height = logMinHeight
	}
	return constraints.Constrain(geometry.Sz(width, height))
}

func (w *logViewWidget) Draw(_ widget.Context, canvas widget.Canvas) {
	if !w.IsVisible() {
		return
	}
	bounds := w.Bounds()
	if bounds.IsEmpty() {
		return
	}
	canvas.PushClip(bounds)
	defer canvas.PopClip()

	var entries []LogEntry
	if w.entriesSig != nil {
		entries = w.entriesSig.Get()
	}
	if len(entries) == 0 {
		emptyRect := geometry.NewRect(bounds.Min.X+logPadX, bounds.Min.Y+logPadY, max(bounds.Width()-logPadX*2, 0), logRowHeight)
		canvas.DrawText("Chưa có nhật ký hoạt động", emptyRect, logEmptyFontSize, w.palette.TextMuted, false, widget.TextAlignLeft)
		return
	}

	startX := bounds.Min.X + logPadX
	maxX := bounds.Max.X - logPadX
	for i, e := range entries {
		y := bounds.Min.Y + logPadY + float32(i)*logRowHeight
		if y+logRowHeight < bounds.Min.Y || y > bounds.Max.Y {
			continue
		}
		w.drawLogRow(canvas, e, startX, y, maxX)
	}
}

func (w *logViewWidget) drawLogRow(canvas widget.Canvas, e LogEntry, startX, y, maxX float32) {
	x := startX
	if e.Time != "" {
		tw := canvas.MeasureText(e.Time, logFontSize, false)
		canvas.DrawText(e.Time, geometry.NewRect(x, y, tw+2, logRowHeight), logFontSize, w.palette.TextMuted, false, widget.TextAlignLeft)
		x += tw + logColGap
	}

	lvl := string(e.Level)
	if lvl == "" {
		lvl = string(LogLevelInfo)
	}
	lw := canvas.MeasureText(lvl, logFontSize, true)
	canvas.DrawText(lvl, geometry.NewRect(x, y, lw+2, logRowHeight), logFontSize, logLevelColor(e.Level, w.palette), true, widget.TextAlignLeft)
	x += lw + logColGap

	if e.Module != "" {
		mod := "[" + e.Module + "]"
		mw := canvas.MeasureText(mod, logFontSize, false)
		canvas.DrawText(mod, geometry.NewRect(x, y, mw+2, logRowHeight), logFontSize, w.palette.Accent, false, widget.TextAlignLeft)
		x += mw + logColGap
	}

	rem := maxX - x
	if rem > 0 && e.Message != "" {
		canvas.DrawText(e.Message, geometry.NewRect(x, y, rem, logRowHeight), logFontSize, w.messageColor(e.Level), false, widget.TextAlignLeft)
	}
}

func (w *logViewWidget) messageColor(level LogLevel) widget.Color {
	switch level {
	case LogLevelError:
		return w.palette.ErrorText
	case LogLevelWarn:
		return w.palette.NoticeText
	default:
		return w.palette.TextPrimary
	}
}
