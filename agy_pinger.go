package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	agyPingPrintTimeout       = "150s"
	defaultAgyGeminiModel     = "gemini-4-carbon-low"
	defaultAgyThirdPartyModel = "claude-sonnet-5-5-low"
)

func agyModelForGroup(group AgyGroup) string {
	var envName, fallback string
	if group == AgyGroupGemini {
		envName = "AGY_GEMINI_MODEL"
		fallback = defaultAgyGeminiModel
	} else {
		envName = "AGY_CLAUDE_MODEL"
		fallback = defaultAgyThirdPartyModel
	}
	if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
		return v
	}
	return fallback
}

// PingAgy chạy `agy -p "hi" --model <model>` để mở phiên 5 giờ mới cho nhóm quota tương ứng.
func PingAgy(ctx context.Context, model string) error {
	log := moduleLog("agy-pinger")

	agyPath, err := exec.LookPath("agy")
	if err != nil {
		return fmt.Errorf("%w: %v", errAgyNotFound, err)
	}

	workDir := filepath.Join(os.TempDir(), "claude-keeper-agy")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return fmt.Errorf("không tạo được thư mục tạm %s: %w", workDir, err)
	}

	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		ctx,
		agyPath,
		"-p", "hi",
		"--model", model,
		"--disable-slash-commands",
		"--print-timeout", agyPingPrintTimeout,
		"--output-format", "json",
	)
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}

	log.Info("bắt đầu gửi tin Antigravity", "agy", agyPath, "model", model)
	start := time.Now()
	out, err := cmd.CombinedOutput()
	output := strings.TrimSpace(string(out))
	if len(output) > maxLoggedOutput {
		output = output[:maxLoggedOutput] + "..."
	}
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("agy quá thời gian %s: %w (output: %q)", pingTimeout, ctx.Err(), output)
		}
		return fmt.Errorf("agy lỗi: %w (output: %q)", err, output)
	}
	log.Info("gửi tin Antigravity thành công", "model", model, "took", time.Since(start).Round(time.Millisecond).String(), "reply", output)
	return nil
}

// PingAgyGemini gửi ping mở phiên 5h cho nhóm Gemini của Antigravity CLI.
func PingAgyGemini(ctx context.Context) error {
	return PingAgy(ctx, agyModelForGroup(AgyGroupGemini))
}

// PingAgyThirdParty gửi ping mở phiên 5h cho nhóm Claude/GPT của Antigravity CLI.
func PingAgyThirdParty(ctx context.Context) error {
	return PingAgy(ctx, agyModelForGroup(AgyGroupThirdParty))
}
