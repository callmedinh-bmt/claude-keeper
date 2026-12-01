# claude-keeper

App Windows chạy ở khay hệ thống (system tray):

1. Tự gửi 1 tin ngắn (`claude -p "hi" --model haiku`) ngay khi phiên 5 giờ của Claude hết, để phiên mới luôn được mở.
2. Hiện usage (token) của phiên 5 giờ hiện tại, đọc từ `%USERPROFILE%\.claude\projects\**\*.jsonl`.
3. Hiện % usage phiên 5h và tuần lấy từ server (xem mục dưới); icon khay đổi màu theo % phiên 5h: xanh < 50%, vàng 50–80%, đỏ > 80%.
4. Cửa sổ bảng điều khiển `gogpu/ui` (hỗ trợ Dark / Light mode): mở từ mục "Mở bảng điều khiển" trên menu khay, chạy lại app khi đã có bản chạy nền, hoặc dùng cờ `-ui`. Đóng cửa sổ chỉ tắt giao diện, khay hệ thống vẫn chạy nền giữ phiên 5h.

## Cần cài

- [Go](https://go.dev/dl/) bản mới nhất (build pure Go với `CGO_ENABLED=0`).
- [Claude Code](https://docs.claude.com/en/docs/claude-code) đã đăng nhập bằng gói Pro/Max, lệnh `claude` nằm trong PATH.
- GNU Make: `winget install GnuWin32.Make` hoặc `choco install make`.

## Dùng

```powershell
make          # xem danh sách target
make run      # chạy khi dev (log hiện ra console)
make run-ui   # mở trực tiếp cửa sổ giao diện gogpu/ui (dev)
make check    # fmt + vet + test
make build    # bin\claude-keeper.exe (CGO_ENABLED=0, windowsgui, không có cửa sổ đen)
make install  # build + copy vào %LOCALAPPDATA%\claude-keeper\
make uninstall
make clean
```

Sau `make install`, app được cài tại `%LOCALAPPDATA%\claude-keeper\claude-keeper.exe`:

1. **Khởi chạy nền (khay hệ thống):** chạy `%LOCALAPPDATA%\claude-keeper\claude-keeper.exe`, sau đó bấm chuột phải vào icon ở khay và tick **"Tự chạy khi bật máy"**.
2. **Mở giao diện bảng điều khiển (UI `gogpu/ui`):** dùng 1 trong 3 cách sau:
   - Bấm chuột phải vào icon ở khay hệ thống → chọn **"Mở bảng điều khiển"**.
   - Chạy lại `%LOCALAPPDATA%\claude-keeper\claude-keeper.exe` lần thứ 2 khi bản nền đang chạy (tự mở hoặc đưa cửa sổ UI lên trước).
   - Chạy trực tiếp `%LOCALAPPDATA%\claude-keeper\claude-keeper.exe -ui` (có thể tạo shortcut gắn cờ `-ui`).

Cờ dòng lệnh khác: `claude-keeper.exe -ping` (gửi 1 tin rồi thoát), `claude-keeper.exe -usage` (in usage rồi thoát).

## % usage từ server

Gọi `GET https://api.anthropic.com/api/oauth/usage` bằng access token trong `%USERPROFILE%\.claude\.credentials.json`. Đây là API nội bộ, không có tài liệu, có thể hỏng bất cứ lúc nào.

- App chỉ đọc token, không refresh, không ghi vào file credentials, không lưu hay log token. Token hết hạn thì menu báo "mở Claude Code 1 lần để làm mới".
- Tự gọi mỗi 10 phút và khi bấm "Làm mới usage"; 2 lần gọi cách nhau tối thiểu 60 giây. 429 thì nghỉ 30 phút; lỗi khác giữ số cũ kèm "(cũ, lúc HH:MM)".
- Cache: `%APPDATA%\claude-keeper\usage.json` (không chứa token).

## Làm mới khi rê chuột / mở menu

Khi rê chuột vào icon hoặc click mở menu, app làm mới giờ gửi tiếp, token local và % usage từ server (tối đa 1 lần/5 giây; gọi server vẫn theo luật 60 giây và 429 ở trên). Thư viện `fyne.io/systray` không có hook này trên Windows nên được vendor vào `third_party/systray` (Apache-2.0) và vá thêm `SetOnHover`, `SetOnBeforeMenu`; `go.mod` dùng `replace` trỏ vào đó.

## Dữ liệu và log

- Log: `%APPDATA%\claude-keeper\app.log` (hoặc menu "Xem log").
- Giờ gửi gần nhất: `%APPDATA%\claude-keeper\state.json`. `make uninstall` không xoá thư mục này.
