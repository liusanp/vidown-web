// Package ytdlp 封装 yt-dlp 可执行文件的版本查询与自更新。
package ytdlp

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

func bin(path string) string {
	if strings.TrimSpace(path) == "" {
		return "yt-dlp"
	}
	return strings.TrimSpace(path)
}

func Version(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin(path), "--version").Output()
	if err != nil {
		return "", fmt.Errorf("无法运行 yt-dlp（%s）: %v", bin(path), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Update 执行 yt-dlp -U，返回完整输出（无论成功失败都带回给后台展示）。
func Update(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin(path), "-U").CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text == "" {
			text = err.Error()
		}
		return text, fmt.Errorf("%s", text)
	}
	return text, nil
}
