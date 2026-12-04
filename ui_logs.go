package main

import (
	"bytes"
	"io"
	"math"
	"os"
	"strings"
	"time"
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
	maxLogTailBytes int64   = 32 * 1024
	logRowHeight    float32 = 22
	logPadX         float32 = 8
	logPadY         float32 = 6
	logColGap       float32 = 6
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
func logLevelColor(level LogLevel, p uiPalette) UIColor {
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

// logMessageColor chọn màu nội dung thông điệp theo mức log.
func logMessageColor(level LogLevel, p uiPalette) UIColor {
	switch level {
	case LogLevelError:
		return p.ErrorText
	case LogLevelWarn:
		return p.NoticeText
	default:
		return p.TextPrimary
	}
}

// visibleLogRange tính nửa khoảng chỉ số [start, end) các dòng log nằm trong vùng nhìn thấy.
func visibleLogRange(total int, scrollY, viewportHeight float32) (start, end int) {
	if total <= 0 {
		return 0, 0
	}
	vp := float64(viewportHeight)
	if viewportHeight <= 0 || math.IsNaN(vp) || math.IsInf(vp, 0) {
		return 0, total
	}
	sy := float64(scrollY)
	if math.IsNaN(sy) || scrollY < 0 {
		scrollY = 0
	} else if math.IsInf(sy, 1) {
		return total, total
	}

	firstF := math.Floor(float64(scrollY) / float64(logRowHeight))
	first := clampLogIndex(firstF, 0, total)

	lastF := math.Ceil((float64(scrollY) + float64(viewportHeight)) / float64(logRowHeight))
	last := clampLogIndex(lastF, first, total)
	return first, last
}

func clampLogIndex(val float64, minVal, maxVal int) int {
	if math.IsNaN(val) || val <= float64(minVal) {
		return minVal
	}
	if val >= float64(maxVal) {
		return maxVal
	}
	return int(val)
}
