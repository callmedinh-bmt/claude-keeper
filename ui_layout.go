package main

import "math"

const (
	uiOuterPad          float32 = 18
	uiPanelGap          float32 = 14
	uiPanelPad          float32 = 14
	uiMainScrollReserve float32 = 10
	uiMainScrollWidth   float32 = 8
	uiMainScrollMarginY float32 = 6
	uiMainScrollMarginR float32 = 4
	uiScrollThumbMinH   float32 = 28

	uiHeaderTitleH    float32 = 26
	uiHeaderBadgeH    float32 = 22
	uiHeaderStatusH   float32 = 18
	uiHeaderThemeBtnW float32 = 108
	uiHeaderThemeBtnH float32 = 30
	uiNoticeH         float32 = 40
	uiPanelTitleH     float32 = 18

	uiPieCircleSize float32 = 96
	uiPieTitleH     float32 = 20
	uiPieMetaH      float32 = 32
	uiPieColGap     float32 = 12
	uiPieDividerW   float32 = 1

	uiKVRowH       float32 = 22
	uiKVGap        float32 = 10
	uiAgyHeaderH   float32 = 28
	uiAgyPingBtnW  float32 = 124
	uiAgyNoticeH   float32 = 32
	uiPrimaryBtnH  float32 = 38
	uiSecondBtnH   float32 = 32
	uiAutostartH   float32 = 26
	uiCheckboxSize float32 = 18

	uiLogsConsoleH     float32 = 184
	uiLogsRowH         float32 = 22 // khớp logRowHeight trong ui_logs.go
	uiLogsPadX         float32 = 8  // khớp logPadX trong ui_logs.go
	uiLogsPadY         float32 = 6  // khớp logPadY trong ui_logs.go
	uiLogScrollW       float32 = 6
	uiLogScrollReserve float32 = 10
	uiFooterH          float32 = 18
)

// uiRect biểu diễn hình chữ nhật tọa độ logical pixel (gốc trên-trái).
type uiRect struct {
	X, Y, W, H float32
}

// Contains kiểm tra điểm (x, y) có nằm trong hình chữ nhật (nửa mở [X, X+W) x [Y, Y+H)) không.
func (r uiRect) Contains(x, y float32) bool {
	if r.IsEmpty() {
		return false
	}
	return x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H
}

// Intersects kiểm tra hai hình chữ nhật có giao nhau với diện tích dương hay không.
func (r uiRect) Intersects(o uiRect) bool {
	if r.IsEmpty() || o.IsEmpty() {
		return false
	}
	return r.X < o.X+o.W && r.X+r.W > o.X && r.Y < o.Y+o.H && r.Y+r.H > o.Y
}

// IsEmpty trả về true khi kích thước không dương hoặc chứa NaN.
func (r uiRect) IsEmpty() bool {
	return !(r.W > 0 && r.H > 0)
}

// Inset thu gọn hình chữ nhật vào trong theo (dx, dy), kẹp kích thước không âm.
func (r uiRect) Inset(dx, dy float32) uiRect {
	if !isFinite32(dx) {
		dx = 0
	}
	if !isFinite32(dy) {
		dy = 0
	}
	w := r.W - dx*2
	h := r.H - dy*2
	if !(w >= 0) {
		w = 0
	}
	if !(h >= 0) {
		h = 0
	}
	return uiRect{
		X: r.X + dx,
		Y: r.Y + dy,
		W: w,
		H: h,
	}
}

// uiHitID định danh vùng tương tác cho hit-test chuột và con trỏ.
type uiHitID int

const (
	hitNone uiHitID = iota
	hitThemeBtn
	hitPingBtn
	hitRefreshBtn
	hitUsagePageBtn
	hitOpenLogBtn
	hitAutostartCheck
	hitAgyGeminiPingBtn
	hitAgy3PPingBtn
	hitMainScrollThumb
	hitMainScrollTrack
	hitLogArea
	hitLogScrollThumb
)

// uiHitTarget ánh xạ một hình chữ nhật với mã vùng tương tác tương ứng.
type uiHitTarget struct {
	ID   uiHitID
	Rect uiRect
}

type uiPieLayout struct {
	Panel, Circle, Title, Meta uiRect
}

type uiKVLayout struct {
	Row, Label, Value uiRect
}

type uiAgyGroupLayout struct {
	Header, Title, PingBtn, Divider uiRect
	FivePie, WeekPie                uiPieLayout
	NextRow, LastRow                uiKVLayout
}

// uiLayout chứa toàn bộ tọa độ hình học đã tính toán cho một khung hình của dashboard.
type uiLayout struct {
	ClientW, ClientH, ContentH float32
	ScrollY, MaxScrollY        float32
	MainScrollTrack            uiRect
	MainScrollThumb            uiRect

	Header, Title, VersionBadge, StatusLine, ThemeBtn uiRect
	NoticeBar, NoticeText                             uiRect
	UsagePanel, UsageTitle, UsageDivider              uiRect
	ClaudeFivePie, ClaudeWeekPie                      uiPieLayout
	SessionPanel, SessionTitle                        uiRect
	SessionLocalRow, SessionNextRow, SessionLastRow   uiKVLayout
	AgyPanel, AgyTitle, AgyNotice, AgySep             uiRect
	AgyGemini, AgyThirdParty                          uiAgyGroupLayout
	ActionsPanel, ActionsSep                          uiRect
	PingBtn, RefreshBtn, UsagePageBtn, OpenLogBtn     uiRect
	AutostartRow, AutostartBox, AutostartLabel        uiRect
	LogsPanel, LogsTitle, LogsHint                    uiRect
	LogsConsole, LogsViewport                         uiRect
	LogContentH, LogScrollY, LogMaxScrollY            float32
	LogScrollTrack, LogScrollThumb                    uiRect
	Footer, FooterUpdated, FooterHint                 uiRect

	Buttons []uiHitTarget
}

func isFinite32(v float32) bool {
	f := float64(v)
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}

func sanitizeNonNeg32(v float32) float32 {
	if !isFinite32(v) || v < 0 {
		return 0
	}
	return v
}

func min32(a, b float32) float32 {
	if a < b {
		return a
	}
	return b
}

func max32(a, b float32) float32 {
	if a > b {
		return a
	}
	return b
}

// clampScroll kẹp scrollY an toàn trong [0, maxScroll] với maxScroll = max(0, contentH - viewportH).
func clampScroll(scrollY, contentH, viewportH float32) (clamped, maxScroll float32) {
	ch := sanitizeNonNeg32(contentH)
	vh := sanitizeNonNeg32(viewportH)
	maxScroll = ch - vh
	if maxScroll < 0 {
		maxScroll = 0
	}
	f := float64(scrollY)
	if math.IsNaN(f) || math.IsInf(f, -1) || scrollY <= 0 {
		return 0, maxScroll
	}
	if math.IsInf(f, 1) || scrollY >= maxScroll {
		return maxScroll, maxScroll
	}
	return scrollY, maxScroll
}

// computeScrollThumb tính tọa độ con trượt thanh cuộn dọc theo tỉ lệ viewport/content.
func computeScrollThumb(track uiRect, scrollY, contentH, viewportH float32) uiRect {
	if track.IsEmpty() || !isFinite32(track.X) || !isFinite32(track.Y) || !isFinite32(track.W) || !isFinite32(track.H) {
		return uiRect{}
	}
	if !isFinite32(contentH) || !isFinite32(viewportH) {
		return uiRect{}
	}
	vh := sanitizeNonNeg32(viewportH)
	ch := sanitizeNonNeg32(contentH)
	if ch <= vh {
		return uiRect{}
	}
	clamped, maxScroll := clampScroll(scrollY, ch, vh)
	if maxScroll <= 0 {
		return uiRect{}
	}

	thumbH := track.H * (vh / ch)
	if thumbH < uiScrollThumbMinH {
		thumbH = uiScrollThumbMinH
	}
	if thumbH > track.H {
		thumbH = track.H
	}
	travel := track.H - thumbH
	thumbY := track.Y + travel*(clamped/maxScroll)
	if thumbY < track.Y {
		thumbY = track.Y
	}
	if thumbY > track.Y+travel {
		thumbY = track.Y + travel
	}
	return uiRect{
		X: track.X,
		Y: thumbY,
		W: track.W,
		H: thumbH,
	}
}

// computeUILayout tính toàn bộ bố cục dashboard theo logical pixel cho kích thước clientW x clientH.
func computeUILayout(clientW, clientH, scrollY, logScrollY float32, logCount int) uiLayout {
	cw := sanitizeNonNeg32(clientW)
	ch := sanitizeNonNeg32(clientH)
	if logCount < 0 {
		logCount = 0
	}

	// Tính trước tổng chiều cao nội dung (độc lập chiều rộng) để xác định có cần thanh cuộn chính hay không.
	const (
		headerH      = uiHeaderTitleH + 4 + uiHeaderStatusH // 48
		pieSectionH  = uiPieCircleSize + 8 + uiPieTitleH + 4 + uiPieMetaH
		usagePanelH  = uiPanelPad + uiPanelTitleH + 12 + pieSectionH + uiPanelPad
		sessionH     = uiPanelPad + uiPanelTitleH + 10 + uiKVRowH*3 + 8*2 + uiPanelPad
		agyGroupH    = uiAgyHeaderH + 10 + pieSectionH + 10 + uiKVRowH*2 + 8 + 0
		agyPanelH    = uiPanelPad + uiPanelTitleH + 4 + uiAgyNoticeH + 12 + agyGroupH + 12 + 1 + 12 + agyGroupH + uiPanelPad
		actionsH     = uiPanelPad + uiPrimaryBtnH + 10 + uiSecondBtnH + 12 + 1 + 10 + uiAutostartH + uiPanelPad
		logsPanelH   = uiPanelPad + uiPanelTitleH + 10 + uiLogsConsoleH + uiPanelPad
		totalContent = uiOuterPad +
			headerH + uiPanelGap +
			uiNoticeH + uiPanelGap +
			usagePanelH + uiPanelGap +
			sessionH + uiPanelGap +
			agyPanelH + uiPanelGap +
			actionsH + uiPanelGap +
			logsPanelH + uiPanelGap +
			uiFooterH + uiOuterPad
	)

	clampedScrollY, maxScrollY := clampScroll(scrollY, totalContent, ch)
	needMainScroll := totalContent > ch && ch > 0

	rightReserve := float32(0)
	if needMainScroll {
		rightReserve = uiMainScrollReserve
	}
	contentX := uiOuterPad
	contentW := max32(0, cw-uiOuterPad*2-rightReserve)

	l := uiLayout{
		ClientW:    cw,
		ClientH:    ch,
		ContentH:   totalContent,
		ScrollY:    clampedScrollY,
		MaxScrollY: maxScrollY,
	}

	if needMainScroll && cw >= uiMainScrollWidth+uiMainScrollMarginR && ch > uiMainScrollMarginY*2 {
		l.MainScrollTrack = uiRect{
			X: cw - uiMainScrollMarginR - uiMainScrollWidth,
			Y: uiMainScrollMarginY,
			W: uiMainScrollWidth,
			H: ch - uiMainScrollMarginY*2,
		}
		l.MainScrollThumb = computeScrollThumb(l.MainScrollTrack, clampedScrollY, totalContent, ch)
	}

	y := uiOuterPad - clampedScrollY

	// 1. Header
	l.Header = uiRect{X: contentX, Y: y, W: contentW, H: headerH}
	themeBtnW := min32(uiHeaderThemeBtnW, contentW)
	l.ThemeBtn = uiRect{
		X: contentX + contentW - themeBtnW,
		Y: y + (headerH-uiHeaderThemeBtnH)/2,
		W: themeBtnW,
		H: uiHeaderThemeBtnH,
	}
	leftW := max32(0, contentW-themeBtnW-12)
	titleW := min32(145, leftW)
	l.Title = uiRect{X: contentX, Y: y, W: titleW, H: uiHeaderTitleH}
	badgeW := min32(64, max32(0, leftW-titleW-8))
	l.VersionBadge = uiRect{
		X: contentX + titleW + 8,
		Y: y + (uiHeaderTitleH-uiHeaderBadgeH)/2,
		W: badgeW,
		H: uiHeaderBadgeH,
	}
	l.StatusLine = uiRect{
		X: contentX,
		Y: y + uiHeaderTitleH + 4,
		W: leftW,
		H: uiHeaderStatusH,
	}
	y += headerH + uiPanelGap

	// 2. Notice bar
	l.NoticeBar = uiRect{X: contentX, Y: y, W: contentW, H: uiNoticeH}
	l.NoticeText = l.NoticeBar.Inset(12, 8)
	y += uiNoticeH + uiPanelGap

	innerX := contentX + uiPanelPad
	innerW := max32(0, contentW-uiPanelPad*2)

	// 3. Usage panel — Claude Code
	l.UsagePanel = uiRect{X: contentX, Y: y, W: contentW, H: usagePanelH}
	l.UsageTitle = uiRect{X: innerX, Y: y + uiPanelPad, W: innerW, H: uiPanelTitleH}
	l.ClaudeFivePie, l.ClaudeWeekPie, l.UsageDivider = computeDualPieLayout(
		innerX,
		y+uiPanelPad+uiPanelTitleH+12,
		innerW,
		pieSectionH,
	)
	y += usagePanelH + uiPanelGap

	// 4. Session panel — Phiên & Lịch tự động
	l.SessionPanel = uiRect{X: contentX, Y: y, W: contentW, H: sessionH}
	sy := y + uiPanelPad
	l.SessionTitle = uiRect{X: innerX, Y: sy, W: innerW, H: uiPanelTitleH}
	sy += uiPanelTitleH + 10
	l.SessionLocalRow = computeKVRowLayout(innerX, sy, innerW)
	sy += uiKVRowH + 8
	l.SessionNextRow = computeKVRowLayout(innerX, sy, innerW)
	sy += uiKVRowH + 8
	l.SessionLastRow = computeKVRowLayout(innerX, sy, innerW)
	y += sessionH + uiPanelGap

	// 5. Antigravity panel — Antigravity CLI
	l.AgyPanel = uiRect{X: contentX, Y: y, W: contentW, H: agyPanelH}
	ay := y + uiPanelPad
	l.AgyTitle = uiRect{X: innerX, Y: ay, W: innerW, H: uiPanelTitleH}
	ay += uiPanelTitleH + 4
	l.AgyNotice = uiRect{X: innerX, Y: ay, W: innerW, H: uiAgyNoticeH}
	ay += uiAgyNoticeH + 12
	l.AgyGemini = computeAgyGroupLayout(innerX, ay, innerW, pieSectionH)
	ay += agyGroupH + 12
	l.AgySep = uiRect{X: innerX, Y: ay, W: innerW, H: 1}
	ay += 1 + 12
	l.AgyThirdParty = computeAgyGroupLayout(innerX, ay, innerW, pieSectionH)
	y += agyPanelH + uiPanelGap

	// 6. Actions panel
	l.ActionsPanel = uiRect{X: contentX, Y: y, W: contentW, H: actionsH}
	acy := y + uiPanelPad
	btnW := max32(0, (innerW-10)/2)
	l.PingBtn = uiRect{X: innerX, Y: acy, W: btnW, H: uiPrimaryBtnH}
	l.RefreshBtn = uiRect{X: innerX + btnW + 10, Y: acy, W: btnW, H: uiPrimaryBtnH}
	acy += uiPrimaryBtnH + 10
	l.UsagePageBtn = uiRect{X: innerX, Y: acy, W: btnW, H: uiSecondBtnH}
	l.OpenLogBtn = uiRect{X: innerX + btnW + 10, Y: acy, W: btnW, H: uiSecondBtnH}
	acy += uiSecondBtnH + 12
	l.ActionsSep = uiRect{X: innerX, Y: acy, W: innerW, H: 1}
	acy += 1 + 10
	l.AutostartRow = uiRect{X: innerX, Y: acy, W: innerW, H: uiAutostartH}
	boxW := min32(uiCheckboxSize, innerW)
	l.AutostartBox = uiRect{
		X: innerX,
		Y: acy + (uiAutostartH-uiCheckboxSize)/2,
		W: boxW,
		H: uiCheckboxSize,
	}
	l.AutostartLabel = uiRect{
		X: innerX + boxW + 8,
		Y: acy,
		W: max32(0, innerW-boxW-8),
		H: uiAutostartH,
	}
	y += actionsH + uiPanelGap

	// 7. Logs panel
	l.LogsPanel = uiRect{X: contentX, Y: y, W: contentW, H: logsPanelH}
	ly := y + uiPanelPad
	hintW := min32(110, innerW*0.4)
	l.LogsHint = uiRect{X: innerX + innerW - hintW, Y: ly, W: hintW, H: uiPanelTitleH}
	l.LogsTitle = uiRect{X: innerX, Y: ly, W: max32(0, innerW-hintW-8), H: uiPanelTitleH}
	ly += uiPanelTitleH + 10

	l.LogsConsole = uiRect{X: innerX, Y: ly, W: innerW, H: uiLogsConsoleH}
	logViewportH := max32(0, uiLogsConsoleH-uiLogsPadY*2)
	logContentH := float32(logCount) * uiLogsRowH
	clampedLogScroll, logMaxScroll := clampScroll(logScrollY, logContentH, logViewportH)
	l.LogContentH = logContentH
	l.LogScrollY = clampedLogScroll
	l.LogMaxScrollY = logMaxScroll

	needLogScroll := logContentH > logViewportH && logViewportH > 0
	logScrollReserve := float32(0)
	if needLogScroll {
		logScrollReserve = uiLogScrollReserve
	}
	l.LogsViewport = uiRect{
		X: l.LogsConsole.X + uiLogsPadX,
		Y: l.LogsConsole.Y + uiLogsPadY,
		W: max32(0, l.LogsConsole.W-uiLogsPadX*2-logScrollReserve),
		H: logViewportH,
	}
	if needLogScroll && l.LogsConsole.W >= uiLogScrollReserve && l.LogsConsole.H > 8 {
		l.LogScrollTrack = uiRect{
			X: l.LogsConsole.X + l.LogsConsole.W - uiLogScrollReserve,
			Y: l.LogsConsole.Y + 4,
			W: uiLogScrollW,
			H: l.LogsConsole.H - 8,
		}
		l.LogScrollThumb = computeScrollThumb(l.LogScrollTrack, clampedLogScroll, logContentH, logViewportH)
	}
	y += logsPanelH + uiPanelGap

	// 8. Footer
	l.Footer = uiRect{X: contentX, Y: y, W: contentW, H: uiFooterH}
	footerHintW := min32(210, contentW*0.55)
	l.FooterHint = uiRect{X: contentX + contentW - footerHintW, Y: y, W: footerHintW, H: uiFooterH}
	l.FooterUpdated = uiRect{X: contentX, Y: y, W: max32(0, contentW-footerHintW-8), H: uiFooterH}

	// Danh sách vùng tương tác theo thứ tự ưu tiên hit-test.
	l.Buttons = buildHitTargets(&l)
	return l
}

func computeDualPieLayout(x, y, w, pieSectionH float32) (five, week uiPieLayout, divider uiRect) {
	midGap := uiPieColGap*2 + uiPieDividerW
	colW := max32(0, (w-midGap)/2)
	five = computeSinglePieLayout(x, y, colW, pieSectionH)
	divider = uiRect{
		X: x + colW + uiPieColGap,
		Y: y + 6,
		W: uiPieDividerW,
		H: max32(0, pieSectionH-12),
	}
	week = computeSinglePieLayout(x+colW+midGap, y, colW, pieSectionH)
	return five, week, divider
}

func computeSinglePieLayout(x, y, w, h float32) uiPieLayout {
	circleSize := min32(uiPieCircleSize, w)
	circleX := x + (w-circleSize)/2
	titleY := y + uiPieCircleSize + 8
	metaY := titleY + uiPieTitleH + 4
	return uiPieLayout{
		Panel:  uiRect{X: x, Y: y, W: w, H: h},
		Circle: uiRect{X: circleX, Y: y, W: circleSize, H: uiPieCircleSize},
		Title:  uiRect{X: x, Y: titleY, W: w, H: uiPieTitleH},
		Meta:   uiRect{X: x, Y: metaY, W: w, H: uiPieMetaH},
	}
}

func computeKVRowLayout(x, y, w float32) uiKVLayout {
	labelW := min32(180, max32(0, (w-uiKVGap)*0.46))
	valX := x + labelW + uiKVGap
	valW := max32(0, w-labelW-uiKVGap)
	if w <= uiKVGap {
		labelW = 0
		valX = x
		valW = 0
	}
	return uiKVLayout{
		Row:   uiRect{X: x, Y: y, W: w, H: uiKVRowH},
		Label: uiRect{X: x, Y: y, W: labelW, H: uiKVRowH},
		Value: uiRect{X: valX, Y: y, W: valW, H: uiKVRowH},
	}
}

func computeAgyGroupLayout(x, y, w, pieSectionH float32) uiAgyGroupLayout {
	header := uiRect{X: x, Y: y, W: w, H: uiAgyHeaderH}
	btnW := min32(uiAgyPingBtnW, w)
	pingBtn := uiRect{X: x + w - btnW, Y: y, W: btnW, H: uiAgyHeaderH}
	title := uiRect{X: x, Y: y + 4, W: max32(0, w-btnW-10), H: 20}

	pieY := y + uiAgyHeaderH + 10
	five, week, divider := computeDualPieLayout(x, pieY, w, pieSectionH)
	kvY := pieY + pieSectionH + 10
	nextRow := computeKVRowLayout(x, kvY, w)
	lastRow := computeKVRowLayout(x, kvY+uiKVRowH+8, w)

	return uiAgyGroupLayout{
		Header:  header,
		Title:   title,
		PingBtn: pingBtn,
		Divider: divider,
		FivePie: five,
		WeekPie: week,
		NextRow: nextRow,
		LastRow: lastRow,
	}
}

func buildHitTargets(l *uiLayout) []uiHitTarget {
	targets := make([]uiHitTarget, 0, 12)
	addIfValid := func(id uiHitID, r uiRect) {
		if !r.IsEmpty() {
			targets = append(targets, uiHitTarget{ID: id, Rect: r})
		}
	}

	// Thanh cuộn ưu tiên cao nhất, sau đó tới nút bấm/checkbox, cuối cùng vùng log.
	addIfValid(hitMainScrollThumb, l.MainScrollThumb)
	addIfValid(hitMainScrollTrack, l.MainScrollTrack)
	addIfValid(hitLogScrollThumb, l.LogScrollThumb)
	addIfValid(hitThemeBtn, l.ThemeBtn)
	addIfValid(hitAgyGeminiPingBtn, l.AgyGemini.PingBtn)
	addIfValid(hitAgy3PPingBtn, l.AgyThirdParty.PingBtn)
	addIfValid(hitPingBtn, l.PingBtn)
	addIfValid(hitRefreshBtn, l.RefreshBtn)
	addIfValid(hitUsagePageBtn, l.UsagePageBtn)
	addIfValid(hitOpenLogBtn, l.OpenLogBtn)
	addIfValid(hitAutostartCheck, l.AutostartRow)
	addIfValid(hitLogArea, l.LogsConsole)
	return targets
}

// hitTestLayout trả về vùng tương tác tại tọa độ chuột (x, y) theo thứ tự ưu tiên.
func hitTestLayout(l *uiLayout, x, y float32) uiHitID {
	if l == nil {
		return hitNone
	}
	viewport := uiRect{X: 0, Y: 0, W: l.ClientW, H: l.ClientH}
	if !viewport.Contains(x, y) {
		return hitNone
	}

	targets := l.Buttons
	if len(targets) == 0 {
		targets = buildHitTargets(l)
	}
	for _, t := range targets {
		if t.Rect.Contains(x, y) {
			return t.ID
		}
	}
	return hitNone
}

// isInteractiveHit trả về true cho nút bấm, checkbox và scrollbar thumb (hiển thị con trỏ bàn tay).
func isInteractiveHit(id uiHitID) bool {
	switch id {
	case hitThemeBtn,
		hitPingBtn,
		hitRefreshBtn,
		hitUsagePageBtn,
		hitOpenLogBtn,
		hitAutostartCheck,
		hitAgyGeminiPingBtn,
		hitAgy3PPingBtn,
		hitMainScrollThumb,
		hitLogScrollThumb:
		return true
	default:
		return false
	}
}
