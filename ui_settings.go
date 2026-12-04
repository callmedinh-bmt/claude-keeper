package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// UIColor lưu màu dạng ARGB 32-bit (0xAARRGGBB) dùng trực tiếp cho GDI+ Flat API.
type UIColor uint32

// HexColor tạo UIColor đục (alpha=255) từ mã màu RGB 24-bit (0xRRGGBB).
func HexColor(rgb uint32) UIColor {
	return UIColor(0xFF000000 | (rgb & 0x00FFFFFF))
}

// ARGBColor tạo UIColor từ 4 kênh a, r, g, b.
func ARGBColor(a, r, g, b uint8) UIColor {
	return UIColor(uint32(a)<<24 | uint32(r)<<16 | uint32(g)<<8 | uint32(b))
}

// WithAlpha trả về màu mới với kênh alpha thay đổi.
func (c UIColor) WithAlpha(a uint8) UIColor {
	return UIColor((uint32(a) << 24) | (uint32(c) & 0x00FFFFFF))
}

// COLORREF chuyển sang định dạng 0x00BBGGRR của Win32 GDI.
func (c UIColor) COLORREF() uint32 {
	r := (uint32(c) >> 16) & 0xFF
	g := (uint32(c) >> 8) & 0xFF
	b := uint32(c) & 0xFF
	return (b << 16) | (g << 8) | r
}

// uiPalette gom toàn bộ token màu cho giao diện theo từng chế độ sáng/tối.
type uiPalette struct {
	Mode             ThemeMode
	Canvas           UIColor
	Surface          UIColor
	SurfaceSubtle    UIColor
	SurfaceHover     UIColor
	Border           UIColor
	Divider          UIColor
	TextPrimary      UIColor
	TextSecondary    UIColor
	TextMuted        UIColor
	Accent           UIColor
	AccentHover      UIColor
	AccentText       UIColor
	ButtonTonalBg    UIColor
	ButtonTonalHover UIColor
	Track            UIColor
	ScrollTrack      UIColor
	ScrollThumb      UIColor
	ScrollThumbHover UIColor
	Success          UIColor
	Warning          UIColor
	Danger           UIColor
	Info             UIColor
	NoticeBg         UIColor
	NoticeBorder     UIColor
	NoticeText       UIColor
	ErrorBg          UIColor
	ErrorBorder      UIColor
	ErrorText        UIColor
}

// paletteFor trả về bảng màu tương ứng với chế độ giao diện (đảm bảo tương phản >= 4.5:1).
func paletteFor(mode ThemeMode) uiPalette {
	if NormalizeThemeMode(mode) == ThemeLight {
		return uiPalette{
			Mode:             ThemeLight,
			Canvas:           HexColor(0xF6F5F1),
			Surface:          HexColor(0xFFFFFF),
			SurfaceSubtle:    HexColor(0xEFECE5),
			SurfaceHover:     HexColor(0xEAE6DD),
			Border:           HexColor(0xE2DFD7),
			Divider:          HexColor(0xEAE7E0),
			TextPrimary:      HexColor(0x1A1918),
			TextSecondary:    HexColor(0x57534E),
			TextMuted:        HexColor(0x78716C),
			Accent:           HexColor(0xC2593A),
			AccentHover:      HexColor(0xA94A2E),
			AccentText:       HexColor(0xFFFFFF),
			ButtonTonalBg:    HexColor(0xECE8E0),
			ButtonTonalHover: HexColor(0xE1DCD2),
			Track:            HexColor(0xE7E5E0),
			ScrollTrack:      HexColor(0xECE9E2),
			ScrollThumb:      HexColor(0xC4BFB6),
			ScrollThumbHover: HexColor(0x9E988E),
			Success:          HexColor(0x059669),
			Warning:          HexColor(0xD97706),
			Danger:           HexColor(0xDC2626),
			Info:             HexColor(0x2563EB),
			NoticeBg:         HexColor(0xFEF3C7),
			NoticeBorder:     HexColor(0xF59E0B),
			NoticeText:       HexColor(0x92400E),
			ErrorBg:          HexColor(0xFEE2E2),
			ErrorBorder:      HexColor(0xEF4444),
			ErrorText:        HexColor(0x991B1B),
		}
	}
	return uiPalette{
		Mode:             ThemeDark,
		Canvas:           HexColor(0x141517),
		Surface:          HexColor(0x1C1E22),
		SurfaceSubtle:    HexColor(0x23262C),
		SurfaceHover:     HexColor(0x2A2E36),
		Border:           HexColor(0x2B2F36),
		Divider:          HexColor(0x262A31),
		TextPrimary:      HexColor(0xF3F4F6),
		TextSecondary:    HexColor(0xA1A7B3),
		TextMuted:        HexColor(0x7B8290),
		Accent:           HexColor(0xD97757),
		AccentHover:      HexColor(0xE58768),
		AccentText:       HexColor(0x141517),
		ButtonTonalBg:    HexColor(0x262A32),
		ButtonTonalHover: HexColor(0x313640),
		Track:            HexColor(0x2A2E37),
		ScrollTrack:      HexColor(0x1C1E22),
		ScrollThumb:      HexColor(0x3D434E),
		ScrollThumbHover: HexColor(0x555D6B),
		Success:          HexColor(0x34D399),
		Warning:          HexColor(0xFBBF24),
		Danger:           HexColor(0xF87171),
		Info:             HexColor(0x60A5FA),
		NoticeBg:         HexColor(0x2B2114),
		NoticeBorder:     HexColor(0x854D0E),
		NoticeText:       HexColor(0xFDE68A),
		ErrorBg:          HexColor(0x2D191B),
		ErrorBorder:      HexColor(0x991B1B),
		ErrorText:        HexColor(0xFCA5A5),
	}
}

// usageStatusColor chọn màu biểu thị mức sử dụng theo ngưỡng phần trăm.
func usageStatusColor(pct float64, ok bool, p uiPalette) UIColor {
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
