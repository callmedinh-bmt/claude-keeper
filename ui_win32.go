package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win32 message, style, cursor và hằng số hiển thị dùng cho cửa sổ native.
const (
	wmCreate        = 0x0001
	wmDestroy       = 0x0002
	wmSize          = 0x0005
	wmPaint         = 0x000F
	wmClose         = 0x0010
	wmEraseBkgnd    = 0x0014
	wmSetCursor     = 0x0020
	wmGetMinMaxInfo = 0x0024
	wmSetIcon       = 0x0080
	wmMouseMove     = 0x0200
	wmLButtonDown   = 0x0201
	wmLButtonUp     = 0x0202
	wmMouseWheel    = 0x020A
	wmMouseLeave    = 0x02A3
	wmDpiChanged    = 0x02E0
	wmAppRefresh    = 0x8000 + 1 // WM_APP + 1

	idcArrow = 32512
	idcHand  = 32649

	wsOverlappedWindow = 0x00CF0000
	wsVisible          = 0x10000000
	csHRedraw          = 0x0002
	csVRedraw          = 0x0001
	swShow             = 5
	swShowDefault      = 10
	swRestore          = 9

	cwUseDefault  = 0x80000000
	iconSmall     = 0
	iconBig       = 1
	smCxScreen    = 0
	smCyScreen    = 1
	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010
	htClient      = 1
	tmeLeave      = 0x00000002
	srcCopy       = 0x00CC0020

	dwmwaUseImmersiveDarkMode   = 20
	dwmwaUseImmersiveDarkMode19 = 19

	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (DPI_AWARENESS_CONTEXT)-4
	dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3)

	// GDI+ constants
	gpSmoothingModeAntiAlias           = 4
	gpTextRenderingHintClearTypeGrid   = 5
	gpCombineModeReplace               = 0
	gpFillModeAlternate                = 0
	gpFillModeWinding                  = 1
	gpStringAlignmentNear              = 0
	gpStringAlignmentCenter            = 1
	gpStringAlignmentFar               = 2
	gpStringTrimmingEllipsisCharacter  = 3
	gpStringFormatFlagsNoWrap          = 0x00001000
	gpStringFormatFlagsMeasureTrailing = 0x00000800

	lfDefaultCharSet   = 1
	lfClearTypeQuality = 5
	fwRegular          = 400
	fwBold             = 700

	// Căn lề ngang cho DrawText.
	textAlignLeft   = 0
	textAlignCenter = 1
	textAlignRight  = 2
)

// DLL bindings Pure Go qua golang.org/x/sys/windows (không dùng cgo).
//
// LƯU Ý QUAN TRỌNG VỀ WINDOWS x64 ABI:
// windows.LazyProc.Call truyền tất cả 4 tham số đầu tiên qua thanh ghi số nguyên
// (RCX, RDX, R8, R9), trong khi Windows x64 C ABI yêu cầu tham số float32/float64
// ở vị trí 1..4 nằm trong XMM0..XMM3. Vì vậy tầng GDI+ ở đây CHỈ gọi các hàm
// biến thể integer/pointer (GdipFillRectangleI, GdipFillPolygon, GdipAddPathPolygon,
// GdipCreateFontFromLogfontW, GdipDrawString/GdipMeasureString với *gpRectF)
// để đảm bảo 0% rủi ro sai lệch XMM register trên amd64.
var (
	user32DLL                         = windows.NewLazySystemDLL("user32.dll")
	procRegisterClassExW              = user32DLL.NewProc("RegisterClassExW")
	procCreateWindowExW               = user32DLL.NewProc("CreateWindowExW")
	procDestroyWindow                 = user32DLL.NewProc("DestroyWindow")
	procDefWindowProcW                = user32DLL.NewProc("DefWindowProcW")
	procGetMessageW                   = user32DLL.NewProc("GetMessageW")
	procTranslateMessage              = user32DLL.NewProc("TranslateMessage")
	procDispatchMessageW              = user32DLL.NewProc("DispatchMessageW")
	procPostQuitMessage               = user32DLL.NewProc("PostQuitMessage")
	procPostMessageW                  = user32DLL.NewProc("PostMessageW")
	procShowWindow                    = user32DLL.NewProc("ShowWindow")
	procIsIconic                      = user32DLL.NewProc("IsIconic")
	procUpdateWindow                  = user32DLL.NewProc("UpdateWindow")
	procInvalidateRect                = user32DLL.NewProc("InvalidateRect")
	procGetClientRect                 = user32DLL.NewProc("GetClientRect")
	procBeginPaint                    = user32DLL.NewProc("BeginPaint")
	procEndPaint                      = user32DLL.NewProc("EndPaint")
	procSetCursor                     = user32DLL.NewProc("SetCursor")
	procLoadCursorW                   = user32DLL.NewProc("LoadCursorW")
	procTrackMouseEvent               = user32DLL.NewProc("TrackMouseEvent")
	procSetCapture                    = user32DLL.NewProc("SetCapture")
	procReleaseCapture                = user32DLL.NewProc("ReleaseCapture")
	procGetDpiForWindow               = user32DLL.NewProc("GetDpiForWindow")
	procSetProcessDpiAwarenessContext = user32DLL.NewProc("SetProcessDpiAwarenessContext")
	procAdjustWindowRectExForDpi      = user32DLL.NewProc("AdjustWindowRectExForDpi")
	procFindWindowW                   = user32DLL.NewProc("FindWindowW")
	procSetForegroundWindow           = user32DLL.NewProc("SetForegroundWindow")
	procAllowSetForegroundWindow      = user32DLL.NewProc("AllowSetForegroundWindow")
	procCreateIconFromResourceEx      = user32DLL.NewProc("CreateIconFromResourceEx")
	procSendMessageW                  = user32DLL.NewProc("SendMessageW")
	procDestroyIcon                   = user32DLL.NewProc("DestroyIcon")
	procGetSystemMetrics              = user32DLL.NewProc("GetSystemMetrics")
	procSetWindowPos                  = user32DLL.NewProc("SetWindowPos")

	gdi32DLL                   = windows.NewLazySystemDLL("gdi32.dll")
	procCreateCompatibleDC     = gdi32DLL.NewProc("CreateCompatibleDC")
	procDeleteDC               = gdi32DLL.NewProc("DeleteDC")
	procCreateCompatibleBitmap = gdi32DLL.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32DLL.NewProc("SelectObject")
	procDeleteObject           = gdi32DLL.NewProc("DeleteObject")
	procBitBlt                 = gdi32DLL.NewProc("BitBlt")

	gdiplusDLL                    = windows.NewLazySystemDLL("gdiplus.dll")
	procGdiplusStartup            = gdiplusDLL.NewProc("GdiplusStartup")
	procGdiplusShutdown           = gdiplusDLL.NewProc("GdiplusShutdown")
	procGdipCreateFromHDC         = gdiplusDLL.NewProc("GdipCreateFromHDC")
	procGdipDeleteGraphics        = gdiplusDLL.NewProc("GdipDeleteGraphics")
	procGdipSetSmoothingMode      = gdiplusDLL.NewProc("GdipSetSmoothingMode")
	procGdipSetTextRenderingHint  = gdiplusDLL.NewProc("GdipSetTextRenderingHint")
	procGdipSetClipRectI          = gdiplusDLL.NewProc("GdipSetClipRectI")
	procGdipResetClip             = gdiplusDLL.NewProc("GdipResetClip")
	procGdipGraphicsClear         = gdiplusDLL.NewProc("GdipGraphicsClear")
	procGdipCreateSolidFill       = gdiplusDLL.NewProc("GdipCreateSolidFill")
	procGdipDeleteBrush           = gdiplusDLL.NewProc("GdipDeleteBrush")
	procGdipFillRectangleI        = gdiplusDLL.NewProc("GdipFillRectangleI")
	procGdipFillPolygon           = gdiplusDLL.NewProc("GdipFillPolygon")
	procGdipCreatePath            = gdiplusDLL.NewProc("GdipCreatePath")
	procGdipDeletePath            = gdiplusDLL.NewProc("GdipDeletePath")
	procGdipStartPathFigure       = gdiplusDLL.NewProc("GdipStartPathFigure")
	procGdipClosePathFigure       = gdiplusDLL.NewProc("GdipClosePathFigure")
	procGdipAddPathPolygon        = gdiplusDLL.NewProc("GdipAddPathPolygon")
	procGdipFillPath              = gdiplusDLL.NewProc("GdipFillPath")
	procGdipCreateFontFromLogfont = gdiplusDLL.NewProc("GdipCreateFontFromLogfontW")
	procGdipDeleteFont            = gdiplusDLL.NewProc("GdipDeleteFont")
	procGdipCreateStringFormat    = gdiplusDLL.NewProc("GdipCreateStringFormat")
	procGdipDeleteStringFormat    = gdiplusDLL.NewProc("GdipDeleteStringFormat")
	procGdipSetStringFormatAlign  = gdiplusDLL.NewProc("GdipSetStringFormatAlign")
	procGdipSetStringFormatLine   = gdiplusDLL.NewProc("GdipSetStringFormatLineAlign")
	procGdipSetStringFormatTrim   = gdiplusDLL.NewProc("GdipSetStringFormatTrimming")
	procGdipSetStringFormatFlags  = gdiplusDLL.NewProc("GdipSetStringFormatFlags")
	procGdipDrawString            = gdiplusDLL.NewProc("GdipDrawString")
	procGdipMeasureString         = gdiplusDLL.NewProc("GdipMeasureString")

	dwmapiDLL                 = windows.NewLazySystemDLL("dwmapi.dll")
	procDwmSetWindowAttribute = dwmapiDLL.NewProc("DwmSetWindowAttribute")

	kernel32DLL          = windows.NewLazySystemDLL("kernel32.dll")
	procGetModuleHandleW = kernel32DLL.NewProc("GetModuleHandleW")
)

// Các struct Win32 & GDI+ khớp chính xác layout bộ nhớ trên Windows x64.
type gdiplusStartupInput struct {
	GdiplusVersion           uint32
	DebugEventCallback       uintptr
	SuppressBackgroundThread int32
	SuppressExternalCodecs   int32
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type winPoint struct {
	X, Y int32
}

type winRect struct {
	Left, Top, Right, Bottom int32
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}

type paintStruct struct {
	Hdc         uintptr
	FErase      int32
	RcPaint     winRect
	FRestore    int32
	FIncUpdate  int32
	RgbReserved [32]byte
}

type trackMouseEventStruct struct {
	CbSize      uint32
	DwFlags     uint32
	HwndTrack   uintptr
	DwHoverTime uint32
}

type minMaxInfo struct {
	PtReserved     winPoint
	PtMaxSize      winPoint
	PtMaxPosition  winPoint
	PtMinTrackSize winPoint
	PtMaxTrackSize winPoint
}

type logFontW struct {
	LfHeight         int32
	LfWidth          int32
	LfEscapement     int32
	LfOrientation    int32
	LfWeight         int32
	LfItalic         byte
	LfUnderline      byte
	LfStrikeOut      byte
	LfCharSet        byte
	LfOutPrecision   byte
	LfClipPrecision  byte
	LfQuality        byte
	LfPitchAndFamily byte
	LfFaceName       [32]uint16
}

type gpRectF struct {
	X, Y, Width, Height float32
}

type gpPointF struct {
	X, Y float32
}

// gdiplusSession quản lý vòng đời GDI+ trong tiến trình UI.
type gdiplusSession struct {
	token uintptr
}

// startGdiplus khởi tạo GDI+ và trả về session cần gọi Close khi thoát.
func startGdiplus() (*gdiplusSession, error) {
	input := gdiplusStartupInput{GdiplusVersion: 1}
	var token uintptr
	st, _, err := procGdiplusStartup.Call(
		uintptr(unsafe.Pointer(&token)),
		uintptr(unsafe.Pointer(&input)),
		0,
	)
	if st != 0 {
		return nil, fmt.Errorf("GdiplusStartup thất bại (status=%d): %w", st, err)
	}
	return &gdiplusSession{token: token}, nil
}

// Close giải phóng GDI+ (idempotent, an toàn khi gọi nhiều lần).
func (s *gdiplusSession) Close() {
	if s == nil || s.token == 0 {
		return
	}
	_, _, _ = procGdiplusShutdown.Call(s.token)
	s.token = 0
}

// backBuffer giữ memory DC và bitmap cho double-buffering (tránh flicker khi vẽ lại).
type backBuffer struct {
	memDC  uintptr
	bmp    uintptr
	oldBmp uintptr
	width  int32
	height int32
}

// Ensure đảm bảo backBuffer có kích thước khớp (w, h); chỉ cấp phát lại khi kích thước đổi.
func (b *backBuffer) Ensure(hdc uintptr, w, h int32) error {
	if w <= 0 || h <= 0 {
		return nil
	}
	if b.memDC != 0 && b.width == w && b.height == h {
		return nil
	}
	b.Close()

	memDC, _, err := procCreateCompatibleDC.Call(hdc)
	if memDC == 0 {
		return fmt.Errorf("CreateCompatibleDC thất bại: %w", err)
	}
	bmp, _, err := procCreateCompatibleBitmap.Call(hdc, uintptr(w), uintptr(h))
	if bmp == 0 {
		_, _, _ = procDeleteDC.Call(memDC)
		return fmt.Errorf("CreateCompatibleBitmap(%dx%d) thất bại: %w", w, h, err)
	}
	oldBmp, _, _ := procSelectObject.Call(memDC, bmp)

	b.memDC = memDC
	b.bmp = bmp
	b.oldBmp = oldBmp
	b.width = w
	b.height = h
	return nil
}

// Present chép toàn bộ nội dung backBuffer ra HDC đích bằng BitBlt SRCCOPY.
func (b *backBuffer) Present(dstHDC uintptr) {
	if b == nil || b.memDC == 0 || b.width <= 0 || b.height <= 0 {
		return
	}
	_, _, _ = procBitBlt.Call(
		dstHDC, 0, 0,
		uintptr(b.width), uintptr(b.height),
		b.memDC, 0, 0,
		srcCopy,
	)
}

// Close giải phóng bitmap và memory DC đúng thứ tự (idempotent).
func (b *backBuffer) Close() {
	if b == nil {
		return
	}
	if b.memDC != 0 && b.oldBmp != 0 {
		_, _, _ = procSelectObject.Call(b.memDC, b.oldBmp)
		b.oldBmp = 0
	}
	if b.bmp != 0 {
		_, _, _ = procDeleteObject.Call(b.bmp)
		b.bmp = 0
	}
	if b.memDC != 0 {
		_, _, _ = procDeleteDC.Call(b.memDC)
		b.memDC = 0
	}
	b.width = 0
	b.height = 0
}

// gdipFontStyle định danh bộ kiểu chữ dựng sẵn theo DPI.
type gdipFontStyle int

const (
	fontBody gdipFontStyle = iota
	fontBodyBold
	fontSmall
	fontSmallBold
	fontSection
	fontTitle
	fontPieVal
	fontMono
	fontMonoBold
	fontStyleCount
)

type fontSpec struct {
	face   string
	pxAt96 float64
	weight int32
}

var uiFontSpecs = [fontStyleCount]fontSpec{
	fontBody:      {face: "Segoe UI", pxAt96: 13.5, weight: fwRegular},
	fontBodyBold:  {face: "Segoe UI", pxAt96: 13.5, weight: fwBold},
	fontSmall:     {face: "Segoe UI", pxAt96: 11.5, weight: fwRegular},
	fontSmallBold: {face: "Segoe UI", pxAt96: 11.5, weight: fwBold},
	fontSection:   {face: "Segoe UI", pxAt96: 11.0, weight: fwBold},
	fontTitle:     {face: "Segoe UI", pxAt96: 17.0, weight: fwBold},
	fontPieVal:    {face: "Segoe UI", pxAt96: 20.0, weight: fwBold},
	fontMono:      {face: "Consolas", pxAt96: 11.5, weight: fwRegular},
	fontMonoBold:  {face: "Consolas", pxAt96: 11.5, weight: fwBold},
}

// gdipFontSet giữ bộ GDI+ Font (tạo qua GdipCreateFontFromLogfontW) và StringFormat theo DPI.
type gdipFontSet struct {
	fonts   [fontStyleCount]uintptr
	formats [3][2]uintptr // [align][ellipsis 0|1]
}

// newGdipFontSet tạo toàn bộ font GDI+ theo DPI hiện tại (Segoe UI cho UI, Consolas cho log).
func newGdipFontSet(hdc uintptr, dpi uint32) *gdipFontSet {
	if dpi == 0 {
		dpi = 96
	}
	fs := &gdipFontSet{}
	scale := float64(dpi) / 96.0
	for i, spec := range uiFontSpecs {
		px := int32(math.Round(spec.pxAt96 * scale))
		if px < 8 {
			px = 8
		}
		fs.fonts[i] = createGdipFontFromLogfont(hdc, spec.face, px, spec.weight)
	}
	for align := 0; align < 3; align++ {
		fs.formats[align][0] = createGdipStringFormat(align, false)
		fs.formats[align][1] = createGdipStringFormat(align, true)
	}
	return fs
}

// Font trả về handle GDI+ Font ứng với kiểu chữ yêu cầu.
func (f *gdipFontSet) Font(style gdipFontStyle) uintptr {
	if f == nil || style < 0 || style >= fontStyleCount {
		return 0
	}
	return f.fonts[style]
}

// Close giải phóng toàn bộ handle GDI+ Font và StringFormat (idempotent).
func (f *gdipFontSet) Close() {
	if f == nil {
		return
	}
	for i := range f.fonts {
		if f.fonts[i] != 0 {
			_, _, _ = procGdipDeleteFont.Call(f.fonts[i])
			f.fonts[i] = 0
		}
	}
	for a := range f.formats {
		for e := range f.formats[a] {
			if f.formats[a][e] != 0 {
				_, _, _ = procGdipDeleteStringFormat.Call(f.formats[a][e])
				f.formats[a][e] = 0
			}
		}
	}
}

func createGdipFontFromLogfont(hdc uintptr, face string, heightPx int32, weight int32) uintptr {
	lf := logFontW{
		// Số âm trong LOGFONTW.lfHeight yêu cầu chiều cao ký tự tính theo pixel thiết bị.
		LfHeight:  -heightPx,
		LfWeight:  weight,
		LfCharSet: lfDefaultCharSet,
		LfQuality: lfClearTypeQuality,
	}
	u16 := utf16.Encode([]rune(face))
	for i := 0; i < len(u16) && i < len(lf.LfFaceName)-1; i++ {
		lf.LfFaceName[i] = u16[i]
	}
	var font uintptr
	st, _, _ := procGdipCreateFontFromLogfont.Call(
		hdc,
		uintptr(unsafe.Pointer(&lf)),
		uintptr(unsafe.Pointer(&font)),
	)
	if st != 0 {
		return 0
	}
	return font
}

func createGdipStringFormat(align int, ellipsis bool) uintptr {
	var flags int32
	if ellipsis {
		flags = gpStringFormatFlagsNoWrap
	}
	var sf uintptr
	st, _, _ := procGdipCreateStringFormat.Call(
		uintptr(flags),
		0,
		uintptr(unsafe.Pointer(&sf)),
	)
	if st != 0 || sf == 0 {
		return 0
	}
	gpAlign := int32(gpStringAlignmentNear)
	switch align {
	case textAlignCenter:
		gpAlign = gpStringAlignmentCenter
	case textAlignRight:
		gpAlign = gpStringAlignmentFar
	}
	_, _, _ = procGdipSetStringFormatAlign.Call(sf, uintptr(gpAlign))
	_, _, _ = procGdipSetStringFormatLine.Call(sf, uintptr(gpStringAlignmentCenter))
	if ellipsis {
		_, _, _ = procGdipSetStringFormatTrim.Call(sf, uintptr(gpStringTrimmingEllipsisCharacter))
	}
	return sf
}

// gdipGraphics bọc GpGraphics để vẽ hình khối anti-aliased và chữ ClearType.
type gdipGraphics struct {
	g uintptr
}

// newGdipGraphics tạo GDI+ Graphics từ HDC, bật anti-aliasing và ClearType.
func newGdipGraphics(hdc uintptr) (*gdipGraphics, error) {
	var g uintptr
	st, _, err := procGdipCreateFromHDC.Call(hdc, uintptr(unsafe.Pointer(&g)))
	if st != 0 || g == 0 {
		return nil, fmt.Errorf("GdipCreateFromHDC thất bại (status=%d): %w", st, err)
	}
	_, _, _ = procGdipSetSmoothingMode.Call(g, gpSmoothingModeAntiAlias)
	_, _, _ = procGdipSetTextRenderingHint.Call(g, gpTextRenderingHintClearTypeGrid)
	return &gdipGraphics{g: g}, nil
}

// Close giải phóng handle GpGraphics (idempotent).
func (g *gdipGraphics) Close() {
	if g == nil || g.g == 0 {
		return
	}
	_, _, _ = procGdipDeleteGraphics.Call(g.g)
	g.g = 0
}

// Clear tô toàn bộ bề mặt bằng màu c.
func (g *gdipGraphics) Clear(c UIColor) {
	if g == nil || g.g == 0 {
		return
	}
	_, _, _ = procGdipGraphicsClear.Call(g.g, uintptr(c))
}

// SetClip giới hạn vùng vẽ trong hình chữ nhật (x, y, w, h).
func (g *gdipGraphics) SetClip(x, y, w, h int32) {
	if g == nil || g.g == 0 {
		return
	}
	_, _, _ = procGdipSetClipRectI.Call(
		g.g,
		uintptr(x), uintptr(y), uintptr(w), uintptr(h),
		gpCombineModeReplace,
	)
}

// ResetClip bỏ giới hạn vùng vẽ.
func (g *gdipGraphics) ResetClip() {
	if g == nil || g.g == 0 {
		return
	}
	_, _, _ = procGdipResetClip.Call(g.g)
}

func createSolidBrush(c UIColor) uintptr {
	var brush uintptr
	st, _, _ := procGdipCreateSolidFill.Call(uintptr(c), uintptr(unsafe.Pointer(&brush)))
	if st != 0 {
		return 0
	}
	return brush
}

// FillRect tô hình chữ nhật phẳng bằng GdipFillRectangleI (tránh float32 by-value ABI).
func (g *gdipGraphics) FillRect(x, y, w, h float32, c UIColor) {
	if g == nil || g.g == 0 || w <= 0 || h <= 0 {
		return
	}
	brush := createSolidBrush(c)
	if brush == 0 {
		return
	}
	defer procGdipDeleteBrush.Call(brush)

	ix := int32(math.Round(float64(x)))
	iy := int32(math.Round(float64(y)))
	iw := int32(math.Round(float64(w)))
	ih := int32(math.Round(float64(h)))
	if iw < 1 {
		iw = 1
	}
	if ih < 1 {
		ih = 1
	}
	_, _, _ = procGdipFillRectangleI.Call(
		g.g, brush,
		uintptr(ix), uintptr(iy), uintptr(iw), uintptr(ih),
	)
}

// FillRoundRect tô hình chữ nhật bo góc mịn bằng GdipFillPolygon (*gpPointF).
func (g *gdipGraphics) FillRoundRect(x, y, w, h, radius float32, c UIColor) {
	if g == nil || g.g == 0 || w <= 0 || h <= 0 {
		return
	}
	pts := buildRoundRectPoints(x, y, w, h, radius)
	if len(pts) < 3 {
		return
	}
	brush := createSolidBrush(c)
	if brush == 0 {
		return
	}
	defer procGdipDeleteBrush.Call(brush)

	_, _, _ = procGdipFillPolygon.Call(
		g.g, brush,
		uintptr(unsafe.Pointer(&pts[0])),
		uintptr(len(pts)),
		gpFillModeWinding,
	)
}

// StrokeRoundRect vẽ viền hình chữ nhật bo góc bằng path 2 vòng FillModeAlternate
// (hỗ trợ độ dày bất kỳ, anti-aliased đầy đủ và không dùng GdipCreatePen1 với float32).
func (g *gdipGraphics) StrokeRoundRect(x, y, w, h, radius, strokeWidth float32, c UIColor) {
	if g == nil || g.g == 0 || w <= 0 || h <= 0 || strokeWidth <= 0 {
		return
	}
	if 2*strokeWidth >= w || 2*strokeWidth >= h {
		g.FillRoundRect(x, y, w, h, radius, c)
		return
	}

	outerPts := buildRoundRectPoints(x, y, w, h, radius)
	innerRadius := radius - strokeWidth
	if innerRadius < 0 {
		innerRadius = 0
	}
	innerPts := buildRoundRectPoints(
		x+strokeWidth, y+strokeWidth,
		w-2*strokeWidth, h-2*strokeWidth,
		innerRadius,
	)
	if len(outerPts) < 3 || len(innerPts) < 3 {
		return
	}

	var path uintptr
	st, _, _ := procGdipCreatePath.Call(gpFillModeAlternate, uintptr(unsafe.Pointer(&path)))
	if st != 0 || path == 0 {
		return
	}
	defer procGdipDeletePath.Call(path)

	_, _, _ = procGdipAddPathPolygon.Call(path, uintptr(unsafe.Pointer(&outerPts[0])), uintptr(len(outerPts)))
	_, _, _ = procGdipClosePathFigure.Call(path)
	_, _, _ = procGdipStartPathFigure.Call(path)
	_, _, _ = procGdipAddPathPolygon.Call(path, uintptr(unsafe.Pointer(&innerPts[0])), uintptr(len(innerPts)))
	_, _, _ = procGdipClosePathFigure.Call(path)

	brush := createSolidBrush(c)
	if brush == 0 {
		return
	}
	defer procGdipDeleteBrush.Call(brush)

	_, _, _ = procGdipFillPath.Call(g.g, brush, path)
}

// FillDonutArc vẽ vòng tròn track 360° hoặc cung tiến độ đầu bo tròn bằng đa giác sub-pixel.
func (g *gdipGraphics) FillDonutArc(cx, cy, outerR, innerR, startDeg, sweepDeg float32, c UIColor) {
	if g == nil || g.g == 0 || outerR <= 0 || innerR < 0 || innerR >= outerR {
		return
	}
	absSweep := math.Abs(float64(sweepDeg))
	if absSweep < 0.01 {
		return
	}

	brush := createSolidBrush(c)
	if brush == 0 {
		return
	}
	defer procGdipDeleteBrush.Call(brush)

	// Vòng tròn khép kín 360°: dùng path 2 vòng đồng tâm với FillModeAlternate.
	if absSweep >= 359.5 {
		outerPts := buildCirclePoints(cx, cy, outerR, 72)
		innerPts := buildCirclePoints(cx, cy, innerR, 72)

		var path uintptr
		st, _, _ := procGdipCreatePath.Call(gpFillModeAlternate, uintptr(unsafe.Pointer(&path)))
		if st != 0 || path == 0 {
			return
		}
		defer procGdipDeletePath.Call(path)

		_, _, _ = procGdipAddPathPolygon.Call(path, uintptr(unsafe.Pointer(&outerPts[0])), uintptr(len(outerPts)))
		_, _, _ = procGdipClosePathFigure.Call(path)
		_, _, _ = procGdipStartPathFigure.Call(path)
		_, _, _ = procGdipAddPathPolygon.Call(path, uintptr(unsafe.Pointer(&innerPts[0])), uintptr(len(innerPts)))
		_, _, _ = procGdipClosePathFigure.Call(path)

		_, _, _ = procGdipFillPath.Call(g.g, brush, path)
		return
	}

	// Cung mở kèm 2 đầu bo tròn liền khối trong 1 đa giác duy nhất (không chồng màu khi có alpha).
	pts := buildRoundedDonutArcPoints(cx, cy, outerR, innerR, startDeg, sweepDeg)
	if len(pts) < 3 {
		return
	}
	_, _, _ = procGdipFillPolygon.Call(
		g.g, brush,
		uintptr(unsafe.Pointer(&pts[0])),
		uintptr(len(pts)),
		gpFillModeWinding,
	)
}

// FillCheckmark vẽ dấu tick chữ V sắc nét bên trong hộp (x, y, size, size).
func (g *gdipGraphics) FillCheckmark(x, y, size float32, c UIColor) {
	if g == nil || g.g == 0 || size <= 0 {
		return
	}
	brush := createSolidBrush(c)
	if brush == 0 {
		return
	}
	defer procGdipDeleteBrush.Call(brush)

	// 6 đỉnh tạo nét tick dày ~16% kích thước hộp, chống răng cưa.
	pts := [6]gpPointF{
		{X: x + size*0.16, Y: y + size*0.52},
		{X: x + size*0.26, Y: y + size*0.42},
		{X: x + size*0.42, Y: y + size*0.59},
		{X: x + size*0.74, Y: y + size*0.24},
		{X: x + size*0.84, Y: y + size*0.34},
		{X: x + size*0.42, Y: y + size*0.78},
	}
	_, _, _ = procGdipFillPolygon.Call(
		g.g, brush,
		uintptr(unsafe.Pointer(&pts[0])),
		uintptr(len(pts)),
		gpFillModeWinding,
	)
}

// DrawText vẽ chuỗi Unicode tiếng Việt bằng GdipDrawString với *gpRectF (0 float ABI issue).
func (g *gdipGraphics) DrawText(text string, x, y, w, h float32, font uintptr, c UIColor, align int, ellipsis bool) {
	if g == nil || g.g == 0 || font == 0 || text == "" || w <= 0 || h <= 0 {
		return
	}
	u16 := utf16.Encode([]rune(text))
	if len(u16) == 0 {
		return
	}
	brush := createSolidBrush(c)
	if brush == 0 {
		return
	}
	defer procGdipDeleteBrush.Call(brush)

	sf := createGdipStringFormat(align, ellipsis)
	if sf == 0 {
		return
	}
	defer procGdipDeleteStringFormat.Call(sf)

	rect := gpRectF{X: x, Y: y, Width: w, Height: h}
	_, _, _ = procGdipDrawString.Call(
		g.g,
		uintptr(unsafe.Pointer(&u16[0])),
		uintptr(len(u16)),
		font,
		uintptr(unsafe.Pointer(&rect)),
		sf,
		brush,
	)
}

// MeasureTextWidth đo chiều rộng pixel của chuỗi 1 dòng với font đã cho.
func (g *gdipGraphics) MeasureTextWidth(text string, font uintptr) float32 {
	if g == nil || g.g == 0 || font == 0 || text == "" {
		return 0
	}
	u16 := utf16.Encode([]rune(text))
	if len(u16) == 0 {
		return 0
	}
	var sf uintptr
	flags := int32(gpStringFormatFlagsNoWrap | gpStringFormatFlagsMeasureTrailing)
	st, _, _ := procGdipCreateStringFormat.Call(uintptr(flags), 0, uintptr(unsafe.Pointer(&sf)))
	if st != 0 || sf == 0 {
		return 0
	}
	defer procGdipDeleteStringFormat.Call(sf)

	layout := gpRectF{X: 0, Y: 0, Width: 100000, Height: 10000}
	var bounds gpRectF
	st, _, _ = procGdipMeasureString.Call(
		g.g,
		uintptr(unsafe.Pointer(&u16[0])),
		uintptr(len(u16)),
		font,
		uintptr(unsafe.Pointer(&layout)),
		sf,
		uintptr(unsafe.Pointer(&bounds)),
		0,
		0,
	)
	if st != 0 {
		return 0
	}
	return bounds.Width
}

func buildRoundRectPoints(x, y, w, h, radius float32) []gpPointF {
	maxR := w / 2
	if h/2 < maxR {
		maxR = h / 2
	}
	r := radius
	if r > maxR {
		r = maxR
	}
	if r < 0.5 {
		return []gpPointF{
			{X: x, Y: y},
			{X: x + w, Y: y},
			{X: x + w, Y: y + h},
			{X: x, Y: y + h},
		}
	}

	const segs = 8
	pts := make([]gpPointF, 0, 4*(segs+1))
	corners := [4]struct {
		cx, cy   float32
		startDeg float64
	}{
		{x + w - r, y + r, -90},   // top-right
		{x + w - r, y + h - r, 0}, // bottom-right
		{x + r, y + h - r, 90},    // bottom-left
		{x + r, y + r, 180},       // top-left
	}
	for _, corner := range corners {
		for i := 0; i <= segs; i++ {
			rad := (corner.startDeg + 90.0*float64(i)/float64(segs)) * math.Pi / 180.0
			pts = append(pts, gpPointF{
				X: corner.cx + r*float32(math.Cos(rad)),
				Y: corner.cy + r*float32(math.Sin(rad)),
			})
		}
	}
	return pts
}

func buildCirclePoints(cx, cy, r float32, segs int) []gpPointF {
	pts := make([]gpPointF, segs)
	for i := 0; i < segs; i++ {
		rad := 2.0 * math.Pi * float64(i) / float64(segs)
		pts[i] = gpPointF{
			X: cx + r*float32(math.Cos(rad)),
			Y: cy + r*float32(math.Sin(rad)),
		}
	}
	return pts
}

func buildRoundedDonutArcPoints(cx, cy, outerR, innerR, startDeg, sweepDeg float32) []gpPointF {
	steps := int(math.Ceil(math.Abs(float64(sweepDeg)) / 4.0))
	if steps < 12 {
		steps = 12
	}
	const capSegs = 10

	startRad := float64(startDeg) * math.Pi / 180.0
	sweepRad := float64(sweepDeg) * math.Pi / 180.0
	endRad := startRad + sweepRad
	dir := 1.0
	if sweepDeg < 0 {
		dir = -1.0
	}

	midR := float64(outerR+innerR) / 2.0
	capR := float64(outerR-innerR) / 2.0

	pts := make([]gpPointF, 0, 2*(steps+1)+2*capSegs)

	// Cung ngoài từ startRad đến endRad.
	for i := 0; i <= steps; i++ {
		a := startRad + sweepRad*float64(i)/float64(steps)
		pts = append(pts, gpPointF{
			X: cx + outerR*float32(math.Cos(a)),
			Y: cy + outerR*float32(math.Sin(a)),
		})
	}

	// Đầu bo tròn tại endRad (nối mượt từ mép ngoài sang mép trong).
	endCapX := float64(cx) + midR*math.Cos(endRad)
	endCapY := float64(cy) + midR*math.Sin(endRad)
	for i := 1; i < capSegs; i++ {
		a := endRad + dir*math.Pi*float64(i)/float64(capSegs)
		pts = append(pts, gpPointF{
			X: float32(endCapX + capR*math.Cos(a)),
			Y: float32(endCapY + capR*math.Sin(a)),
		})
	}

	// Cung trong từ endRad ngược về startRad.
	for i := steps; i >= 0; i-- {
		a := startRad + sweepRad*float64(i)/float64(steps)
		pts = append(pts, gpPointF{
			X: cx + innerR*float32(math.Cos(a)),
			Y: cy + innerR*float32(math.Sin(a)),
		})
	}

	// Đầu bo tròn tại startRad (nối mượt từ mép trong về lại mép ngoài).
	startCapX := float64(cx) + midR*math.Cos(startRad)
	startCapY := float64(cy) + midR*math.Sin(startRad)
	for i := 1; i < capSegs; i++ {
		a := startRad + dir*math.Pi + dir*math.Pi*float64(i)/float64(capSegs)
		pts = append(pts, gpPointF{
			X: float32(startCapX + capR*math.Cos(a)),
			Y: float32(startCapY + capR*math.Sin(a)),
		})
	}

	return pts
}

// enablePerMonitorDPI bật Per-Monitor V2 DPI awareness cho tiến trình hiện tại.
func enablePerMonitorDPI() {
	if procSetProcessDpiAwarenessContext.Find() != nil {
		return
	}
	_, _, _ = procSetProcessDpiAwarenessContext.Call(dpiAwarenessContextPerMonitorAwareV2)
}

// getWindowDPI trả về DPI hiện tại của cửa sổ (mặc định 96 nếu hệ thống không hỗ trợ).
func getWindowDPI(hwnd uintptr) uint32 {
	if hwnd != 0 && procGetDpiForWindow.Find() == nil {
		dpi, _, _ := procGetDpiForWindow.Call(hwnd)
		if dpi > 0 {
			return uint32(dpi)
		}
	}
	return 96
}

// dpiScale chuyển DPI sang hệ số scale float32 (96 DPI -> 1.0).
func dpiScale(dpi uint32) float32 {
	if dpi == 0 {
		return 1.0
	}
	return float32(dpi) / 96.0
}

// setDarkTitleBar bật/tắt thanh tiêu đề tối qua DwmSetWindowAttribute (attr 20, fallback attr 19).
func setDarkTitleBar(hwnd uintptr, dark bool) {
	if hwnd == 0 || procDwmSetWindowAttribute.Find() != nil {
		return
	}
	var val int32
	if dark {
		val = 1
	}
	hr, _, _ := procDwmSetWindowAttribute.Call(
		hwnd,
		dwmwaUseImmersiveDarkMode,
		uintptr(unsafe.Pointer(&val)),
		unsafe.Sizeof(val),
	)
	if hr != 0 {
		_, _, _ = procDwmSetWindowAttribute.Call(
			hwnd,
			dwmwaUseImmersiveDarkMode19,
			uintptr(unsafe.Pointer(&val)),
			unsafe.Sizeof(val),
		)
	}
}

// createIconFromICO giải mã dữ liệu file .ico nhúng trong binary và tạo HICON phù hợp kích thước.
func createIconFromICO(data []byte, desiredSize int32) uintptr {
	if len(data) < 6 {
		return 0
	}
	idType := binary.LittleEndian.Uint16(data[2:4])
	count := int(binary.LittleEndian.Uint16(data[4:6]))
	if idType != 1 || count == 0 || len(data) < 6+count*16 {
		return 0
	}

	bestIdx := -1
	bestDiff := math.MaxInt32
	bestBpp := -1

	for i := 0; i < count; i++ {
		entry := data[6+i*16 : 6+(i+1)*16]
		w := int(entry[0])
		if w == 0 {
			w = 256
		}
		bpp := int(binary.LittleEndian.Uint16(entry[6:8]))
		size := binary.LittleEndian.Uint32(entry[8:12])
		offset := binary.LittleEndian.Uint32(entry[12:16])
		if size == 0 || uint64(offset)+uint64(size) > uint64(len(data)) {
			continue
		}
		diff := w - int(desiredSize)
		if diff < 0 {
			diff = -diff + 1000 // ưu tiên ảnh lớn hơn hoặc bằng desiredSize để downscale nét hơn
		}
		if diff < bestDiff || (diff == bestDiff && bpp > bestBpp) {
			bestDiff = diff
			bestBpp = bpp
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return 0
	}

	entry := data[6+bestIdx*16 : 6+(bestIdx+1)*16]
	resSize := binary.LittleEndian.Uint32(entry[8:12])
	resOffset := binary.LittleEndian.Uint32(entry[12:16])

	hIcon, _, _ := procCreateIconFromResourceEx.Call(
		uintptr(unsafe.Pointer(&data[resOffset])),
		uintptr(resSize),
		1,          // fIcon = TRUE
		0x00030000, // dwVer chuẩn Win32
		uintptr(desiredSize),
		uintptr(desiredSize),
		0, // LR_DEFAULTCOLOR
	)
	return hIcon
}

// allowSetForegroundWindow cấp quyền đưa cửa sổ lên trước cho tiến trình con (theo PID).
func allowSetForegroundWindow(pid uint32) {
	if pid == 0 {
		return
	}
	_, _, _ = procAllowSetForegroundWindow.Call(uintptr(pid))
}

// bringExistingUIToFront khôi phục (nếu đang thu nhỏ) và đưa cửa sổ UI đang mở lên trước.
func bringExistingUIToFront(title string) {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	hwnd, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(titlePtr)))
	if hwnd == 0 {
		return
	}
	iconic, _, _ := procIsIconic.Call(hwnd)
	if iconic != 0 {
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
	} else {
		_, _, _ = procShowWindow.Call(hwnd, swShow)
	}
	_, _, _ = procSetForegroundWindow.Call(hwnd)
}

// trackMouseLeave đăng ký nhận sự kiện WM_MOUSELEAVE khi con trỏ rời vùng client.
func trackMouseLeave(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	tme := trackMouseEventStruct{
		CbSize:    uint32(unsafe.Sizeof(trackMouseEventStruct{})),
		DwFlags:   tmeLeave,
		HwndTrack: hwnd,
	}
	_, _, _ = procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
}
