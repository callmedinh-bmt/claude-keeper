package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"fyne.io/systray"
	"golang.org/x/sys/windows"
)

// version được Makefile gán qua -ldflags "-X main.version=...".
var version = "dev"

const (
	usageURL      = "https://claude.ai/settings/usage"
	trayMutexName = "Local\\claude-keeper-single-instance"
)

//go:embed icon.ico
var iconData []byte

func main() {
	pingOnce := flag.Bool("ping", false, "gửi 1 tin rồi thoát (để test, không mở khay)")
	pingAgyOnce := flag.Bool("ping-agy", false, "gửi 1 tin Antigravity (Gemini + Claude/GPT) rồi thoát")
	showUsage := flag.Bool("usage", false, "in usage phiên hiện tại rồi thoát")
	openUI := flag.Bool("ui", false, "mở cửa sổ giao diện Win32 GDI/GDI+")
	flag.Parse()

	closer, err := initLogger()
	if err != nil {
		fmt.Fprintln(os.Stderr, "không khởi tạo được log:", err)
		os.Exit(1)
	}
	defer closer.Close()
	log := moduleLog("main")
	log.Info("claude-keeper khởi động", "version", version)

	dir, err := appDataDir()
	if err != nil {
		log.Error("không có thư mục dữ liệu", "err", err)
		os.Exit(1)
	}
	store := NewStateStore(filepath.Join(dir, "state.json"))
	agyGeminiStore := NewStateStore(filepath.Join(dir, "agy_gemini_state.json"))
	agy3PStore := NewStateStore(filepath.Join(dir, "agy_3p_state.json"))
	agyUsage := NewDefaultAgyUsageClient(dir)

	switch {
	case *pingOnce:
		runPingOnce(store)
		return
	case *pingAgyOnce:
		runPingAgyOnce(agyGeminiStore, agy3PStore)
		return
	case *showUsage:
		printUsage(agyUsage)
		return
	case *openUI:
		usage, err := NewDefaultUsageClient(dir)
		if err != nil {
			log.Warn("tắt tính năng usage từ server", "err", err)
		}
		runUIApp(dir, store, usage, agyGeminiStore, agy3PStore, agyUsage)
		return
	}

	// Chỉ cho 1 bản chạy, tránh 2 bản cùng gửi tin.
	if !acquireSingleInstance() {
		log.Info("đã có bản chạy nền, mở cửa sổ điều khiển")
		if err := launchUIProcess(); err != nil {
			log.Error("không mở được cửa sổ điều khiển", "err", err)
		}
		return
	}
	app := &trayApp{
		store:          store,
		agyGeminiStore: agyGeminiStore,
		agy3PStore:     agy3PStore,
		agyUsage:       agyUsage,
	}
	if app.usage, err = NewDefaultUsageClient(dir); err != nil {
		log.Warn("tắt tính năng usage từ server", "err", err)
	}
	systray.Run(app.onReady, app.onExit)
	log.Info("claude-keeper đã thoát")
}

// acquireSingleInstance dùng named mutex; mutex tự giải phóng khi process thoát.
func acquireSingleInstance() bool {
	name, err := windows.UTF16PtrFromString(trayMutexName)
	if err != nil {
		return true
	}
	_, err = windows.CreateMutex(nil, false, name)
	return err != windows.ERROR_ALREADY_EXISTS
}

// isTrayRunning kiểm tra bản chạy nền ở khay hệ thống có đang hoạt động không.
func isTrayRunning() bool {
	name, err := windows.UTF16PtrFromString(trayMutexName)
	if err != nil {
		return false
	}
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, name)
	if err != nil {
		return false
	}
	_ = windows.CloseHandle(h)
	return true
}

// uiLaunchSysProcAttr tạo SysProcAttr cho tiến trình UI con: không tạo cửa sổ console
// nhưng tuyệt đối không đặt HideWindow=true (vì STARTF_USESHOWWINDOW+SW_HIDE sẽ ẩn cửa sổ GUI lần đầu).
func uiLaunchSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: createNoWindow}
}

// launchUIProcess mở cửa sổ giao diện ở tiến trình riêng để tách vòng lặp sự kiện với khay hệ thống.
func launchUIProcess() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("không lấy được đường dẫn file thực thi: %w", err)
	}
	cmd := exec.Command(exe, "-ui")
	cmd.SysProcAttr = uiLaunchSysProcAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		allowSetForegroundWindow(uint32(cmd.Process.Pid))
	}
	return nil
}

func runPingOnce(store *StateStore) {
	sched := NewScheduler(store, Ping, nil)
	if err := sched.PingNow(context.Background()); err != nil {
		moduleLog("main").Error("gửi thất bại", "err", err)
		os.Exit(1)
	}
}

func runPingAgyOnce(geminiStore, thirdPartyStore *StateStore) {
	log := moduleLog("main")
	ctx := context.Background()
	failed := false
	if err := NewScheduler(geminiStore, PingAgyGemini, nil).PingNow(ctx); err != nil {
		log.Error("gửi Antigravity Gemini thất bại", "err", err)
		failed = true
	}
	if err := NewScheduler(thirdPartyStore, PingAgyThirdParty, nil).PingNow(ctx); err != nil {
		log.Error("gửi Antigravity Claude/GPT thất bại", "err", err)
		failed = true
	}
	if failed {
		os.Exit(1)
	}
}

func printUsage(agyUsage *AgyUsageClient) {
	root, err := claudeProjectsDir()
	if err != nil {
		moduleLog("main").Error("không đọc được usage", "err", err)
		os.Exit(1)
	}
	u, err := ReadUsage(root, nowFunc())
	if err != nil {
		moduleLog("main").Error("không đọc được usage", "err", err)
		os.Exit(1)
	}
	if !u.Active {
		fmt.Println("Chưa có phiên nào đang mở")
	} else {
		fmt.Printf("tokens=%d (%s) start=%s end=%s\n", u.Tokens, formatTokens(u.Tokens),
			u.Start.Format(time.RFC3339), u.End.Format(time.RFC3339))
	}
	if agyUsage != nil && AgyAvailable() {
		snap := agyUsage.Refresh(context.Background())
		fmt.Println(formatAgyCLIUsage("AGY Gemini", snap.GroupSnapshot(AgyGroupGemini)))
		fmt.Println(formatAgyCLIUsage("AGY Claude/GPT", snap.GroupSnapshot(AgyGroupThirdParty)))
	}
}

func formatAgyCLIUsage(label string, s UsageSnapshot) string {
	return fmt.Sprintf("%s: %s | %s", label, s.FiveHourLine(), s.WeekLine())
}

// openWithShell mở URL/file bằng ứng dụng mặc định, không bật cửa sổ console.
func openWithShell(target string) error {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	return cmd.Start()
}
