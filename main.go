package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"os"
	"os/exec"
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
	showUsage := flag.Bool("usage", false, "in usage phiên hiện tại rồi thoát")
	openUI := flag.Bool("ui", false, "mở cửa sổ giao diện gogpu/ui")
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
	store := NewStateStore(dir + `\state.json`)

	switch {
	case *pingOnce:
		runPingOnce(store)
		return
	case *showUsage:
		printUsage()
		return
	case *openUI:
		usage, err := NewDefaultUsageClient(dir)
		if err != nil {
			log.Warn("tắt tính năng usage từ server", "err", err)
		}
		runUIApp(dir, store, usage)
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
	app := &trayApp{store: store}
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

// launchUIProcess mở cửa sổ giao diện ở tiến trình riêng để tách vòng lặp sự kiện với khay hệ thống.
func launchUIProcess() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("không lấy được đường dẫn file thực thi: %w", err)
	}
	cmd := exec.Command(exe, "-ui")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	return cmd.Start()
}

func runPingOnce(store *StateStore) {
	sched := NewScheduler(store, Ping, nil)
	if err := sched.PingNow(context.Background()); err != nil {
		moduleLog("main").Error("gửi thất bại", "err", err)
		os.Exit(1)
	}
}

func printUsage() {
	root, err := claudeProjectsDir()
	if err == nil {
		var u SessionUsage
		if u, err = ReadUsage(root, nowFunc()); err == nil {
			if !u.Active {
				fmt.Println("Chưa có phiên nào đang mở")
				return
			}
			fmt.Printf("tokens=%d (%s) start=%s end=%s\n", u.Tokens, formatTokens(u.Tokens),
				u.Start.Format(time.RFC3339), u.End.Format(time.RFC3339))
			return
		}
	}
	moduleLog("main").Error("không đọc được usage", "err", err)
	os.Exit(1)
}

// openWithShell mở URL/file bằng ứng dụng mặc định, không bật cửa sổ console.
func openWithShell(target string) error {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	return cmd.Start()
}
