package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gogpu/ui/theme"
	"github.com/gogpu/ui/theme/material3"
	"github.com/gogpu/ui/widget"
)

// ThemeMode là chế độ giao diện sáng hoặc tối.
type ThemeMode string

const (
	ThemeDark  ThemeMode = "dark"
	ThemeLight ThemeMode = "light"
)

// UISettings lưu cấu hình giao diện người dùng xuống đĩa.
type UISettings struct {
	Theme ThemeMode `json:"theme"`
}

// NormalizeThemeMode chuẩn hoá chế độ giao diện; giá trị rỗng hoặc lạ mặc định về ThemeDark.
func NormalizeThemeMode(m ThemeMode) ThemeMode {
	if m == ThemeLight {
		return ThemeLight
	}
	return ThemeDark
}

// ToggleThemeMode đảo qua lại giữa ThemeDark và ThemeLight.
func ToggleThemeMode(m ThemeMode) ThemeMode {
	if NormalizeThemeMode(m) == ThemeDark {
		return ThemeLight
	}
	return ThemeDark
}

// LoadUISettings đọc cấu hình UI từ file JSON; nếu chưa có hoặc lỗi thì dùng mặc định ThemeDark.
func LoadUISettings(path string) UISettings {
	defaults := UISettings{Theme: ThemeDark}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			moduleLog("ui").Warn("không đọc được cấu hình giao diện, dùng mặc định", "path", path, "err", err)
		}
		return defaults
	}
	var s UISettings
	if err := json.Unmarshal(data, &s); err != nil {
		moduleLog("ui").Warn("file cấu hình giao diện hỏng, dùng mặc định", "path", path, "err", err)
		return defaults
	}
	s.Theme = NormalizeThemeMode(s.Theme)
	return s
}

// SaveUISettings chuẩn hoá và ghi cấu hình UI theo kiểu atomic (ghi file tạm rồi rename).
func SaveUISettings(path string, s UISettings) error {
	s.Theme = NormalizeThemeMode(s.Theme)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("tạo thư mục cấu hình UI: %w", err)
	}
	data, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("marshal cấu hình UI: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("ghi %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename cấu hình UI: %w", err)
	}
	return nil
}

// uiPalette gom toàn bộ token màu cho giao diện theo từng chế độ sáng/tối.
type uiPalette struct {
	Mode          ThemeMode
	Canvas        widget.Color
	Surface       widget.Color
	SurfaceSubtle widget.Color
	Border        widget.Color
	Divider       widget.Color
	TextPrimary   widget.Color
	TextSecondary widget.Color
	TextMuted     widget.Color
	Accent        widget.Color
	Track         widget.Color
	Success       widget.Color
	Warning       widget.Color
	Danger        widget.Color
	Info          widget.Color
	NoticeBg      widget.Color
	NoticeBorder  widget.Color
	NoticeText    widget.Color
	ErrorBg       widget.Color
	ErrorBorder   widget.Color
	ErrorText     widget.Color
}

// paletteFor trả về bảng màu tương ứng với chế độ giao diện (đảm bảo tương phản >= 4.5:1).
func paletteFor(mode ThemeMode) uiPalette {
	if NormalizeThemeMode(mode) == ThemeLight {
		return uiPalette{
			Mode:          ThemeLight,
			Canvas:        widget.Hex(0xF6F5F1),
			Surface:       widget.Hex(0xFFFFFF),
			SurfaceSubtle: widget.Hex(0xEFECE5),
			Border:        widget.Hex(0xE2DFD7),
			Divider:       widget.Hex(0xEAE7E0),
			TextPrimary:   widget.Hex(0x1A1918),
			TextSecondary: widget.Hex(0x57534E),
			TextMuted:     widget.Hex(0x78716C),
			Accent:        widget.Hex(0xC2593A),
			Track:         widget.Hex(0xE7E5E0),
			Success:       widget.Hex(0x059669),
			Warning:       widget.Hex(0xD97706),
			Danger:        widget.Hex(0xDC2626),
			Info:          widget.Hex(0x2563EB),
			NoticeBg:      widget.Hex(0xFEF3C7),
			NoticeBorder:  widget.Hex(0xF59E0B),
			NoticeText:    widget.Hex(0x92400E),
			ErrorBg:       widget.Hex(0xFEE2E2),
			ErrorBorder:   widget.Hex(0xEF4444),
			ErrorText:     widget.Hex(0x991B1B),
		}
	}
	return uiPalette{
		Mode:          ThemeDark,
		Canvas:        widget.Hex(0x141517),
		Surface:       widget.Hex(0x1C1E22),
		SurfaceSubtle: widget.Hex(0x23262C),
		Border:        widget.Hex(0x2B2F36),
		Divider:       widget.Hex(0x262A31),
		TextPrimary:   widget.Hex(0xF3F4F6),
		TextSecondary: widget.Hex(0xA1A7B3),
		TextMuted:     widget.Hex(0x7B8290),
		Accent:        widget.Hex(0xD97757),
		Track:         widget.Hex(0x2A2E37),
		Success:       widget.Hex(0x34D399),
		Warning:       widget.Hex(0xFBBF24),
		Danger:        widget.Hex(0xF87171),
		Info:          widget.Hex(0x60A5FA),
		NoticeBg:      widget.Hex(0x2B2114),
		NoticeBorder:  widget.Hex(0x854D0E),
		NoticeText:    widget.Hex(0xFDE68A),
		ErrorBg:       widget.Hex(0x2D191B),
		ErrorBorder:   widget.Hex(0x991B1B),
		ErrorText:     widget.Hex(0xFCA5A5),
	}
}

// usageStatusColor chọn màu biểu thị mức sử dụng theo ngưỡng phần trăm.
func usageStatusColor(pct float64, ok bool, p uiPalette) widget.Color {
	if !ok {
		return p.TextMuted
	}
	if pct > 80 {
		return p.Danger
	}
	if pct >= 50 {
		return p.Warning
	}
	return p.Success
}

// buildMaterialTheme tạo bộ Material 3 theme và generic theme từ màu nhấn của palette.
func buildMaterialTheme(mode ThemeMode) (*material3.Theme, *theme.Theme) {
	p := paletteFor(mode)
	var m3 *material3.Theme
	if p.Mode == ThemeLight {
		m3 = material3.New(p.Accent)
	} else {
		m3 = material3.NewDark(p.Accent)
	}
	return m3, m3.AsTheme()
}
