# claude-keeper

App Windows chạy ở khay hệ thống (system tray):

1. Tự gửi 1 tin ngắn (`claude -p "hi" --model haiku`) ngay khi phiên 5 giờ của Claude hết, để phiên mới luôn được mở.
2. Hỗ trợ Antigravity CLI (`agy`): đọc quota 2 nhóm **Gemini Models** & **Claude & GPT** (5h + tuần) qua `agy usage --json` và tự động mở phiên 5 giờ cho từng nhóm khi hết hạn.
3. Hiện usage (token) của phiên 5 giờ hiện tại, đọc từ `%USERPROFILE%\.claude\projects\**\*.jsonl`.
4. Hiện % usage phiên 5h và tuần lấy từ server (xem mục dưới); icon khay đổi màu theo % phiên 5h: xanh < 50%, vàng 50–80%, đỏ > 80%.
5. Cửa sổ bảng điều khiển Win32 GDI/GDI+ (hỗ trợ Dark / Light mode): mở từ mục "Mở bảng điều khiển" trên menu khay, chạy lại app khi đã có bản chạy nền, hoặc dùng cờ `-ui`. Đóng cửa sổ chỉ tắt giao diện, khay hệ thống vẫn chạy nền giữ phiên 5h.

## Cần cài

- [Go](https://go.dev/dl/) bản mới nhất (build pure Go với `CGO_ENABLED=0`).
- [Claude Code](https://docs.claude.com/en/docs/claude-code) đã đăng nhập bằng gói Pro/Max, lệnh `claude` nằm trong PATH.
- *(Tuỳ chọn)* Antigravity CLI (`agy`) nằm trong PATH nếu muốn theo dõi và tự động giữ phiên 5h cho Gemini Models & Claude/GPT.
- GNU Make: `winget install GnuWin32.Make` hoặc `choco install make`.

## Dùng

```powershell
make          # xem danh sách target
make run      # chạy khi dev (log hiện ra console)
make run-ui   # mở trực tiếp cửa sổ giao diện Win32 GDI/GDI+ (dev)
make check    # fmt + vet + test
make build    # bin\claude-keeper.exe (CGO_ENABLED=0, windowsgui, không có cửa sổ đen)
make install  # build + copy vào %LOCALAPPDATA%\claude-keeper\
make uninstall
make clean
```

Sau `make install`, app được cài tại `%LOCALAPPDATA%\claude-keeper\claude-keeper.exe`:

1. **Khởi chạy nền (khay hệ thống):** chạy `%LOCALAPPDATA%\claude-keeper\claude-keeper.exe`, sau đó bấm chuột phải vào icon ở khay và tick **"Tự chạy khi bật máy"**.
2. **Mở giao diện bảng điều khiển (UI Win32 GDI/GDI+):** dùng 1 trong 3 cách sau:
   - Bấm chuột phải vào icon ở khay hệ thống → chọn **"Mở bảng điều khiển"**.
   - Chạy lại `%LOCALAPPDATA%\claude-keeper\claude-keeper.exe` lần thứ 2 khi bản nền đang chạy (tự mở hoặc đưa cửa sổ UI lên trước).
   - Chạy trực tiếp `%LOCALAPPDATA%\claude-keeper\claude-keeper.exe -ui` (có thể tạo shortcut gắn cờ `-ui`).

Cờ dòng lệnh khác: `claude-keeper.exe -ping` (gửi 1 tin Claude rồi thoát), `claude-keeper.exe -ping-agy` (gửi 1 tin Antigravity cho cả Gemini và Claude/GPT rồi thoát), `claude-keeper.exe -usage` (in usage rồi thoát).

## % usage từ server

Gọi `GET https://api.anthropic.com/api/oauth/usage` bằng access token trong `%USERPROFILE%\.claude\.credentials.json`. Đây là API nội bộ, không có tài liệu, có thể hỏng bất cứ lúc nào.

- App chỉ đọc token, không refresh, không ghi vào file credentials, không lưu hay log token. Token hết hạn thì menu báo "mở Claude Code 1 lần để làm mới".
- Tự gọi mỗi 10 phút và khi bấm "Làm mới usage"; 2 lần gọi cách nhau tối thiểu 60 giây. 429 thì nghỉ 30 phút; lỗi khác giữ số cũ kèm "(cũ, lúc HH:MM)".
- Cache: `%APPDATA%\claude-keeper\usage.json` (không chứa token).

## Làm mới khi rê chuột / mở menu

Khi rê chuột vào icon hoặc click mở menu, app làm mới giờ gửi tiếp, token local và % usage từ server (tối đa 1 lần/5 giây; gọi server vẫn theo luật 60 giây và 429 ở trên). Thư viện `fyne.io/systray` không có hook này trên Windows nên được vendor vào `third_party/systray` (Apache-2.0) và vá thêm `SetOnHover`, `SetOnBeforeMenu`; `go.mod` dùng `replace` trỏ vào đó.

## Antigravity CLI (`agy`)

- App gọi `agy usage --json` để lấy % usage (5h và tuần) cho 2 nhóm **Gemini Models** và **Claude & GPT**, cache tại `%APPDATA%\claude-keeper\agy_usage.json`.
- Khi `agy` có trong PATH, app chạy 2 scheduler độc lập để giữ phiên 5h cho từng nhóm; giờ gửi gần nhất lưu ở `agy_gemini_state.json` và `agy_3p_state.json`.
- Có thể đổi model dùng khi ping qua biến môi trường `AGY_GEMINI_MODEL` và `AGY_CLAUDE_MODEL` (xem `.env.example`).

## Dữ liệu và log

- Log: `%APPDATA%\claude-keeper\app.log` (hoặc menu "Xem log").
- Giờ gửi gần nhất: `%APPDATA%\claude-keeper\state.json`, `agy_gemini_state.json`, `agy_3p_state.json`. `make uninstall` không xoá thư mục này.
- Cache usage: `%APPDATA%\claude-keeper\usage.json`, `agy_usage.json`.
