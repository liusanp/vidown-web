package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Ytdlp 用 yt-dlp 处理 B站 / 抖音等 yt-dlp 支持的平台。
type Ytdlp struct {
	name string
	deps *Deps
}

func NewYtdlp(d *Deps, name string) *Ytdlp { return &Ytdlp{name: name, deps: d} }

func (y *Ytdlp) Name() string { return y.name }

func hostHas(host, suffix string) bool {
	return host == suffix || strings.HasSuffix(host, "."+suffix)
}

func (y *Ytdlp) Match(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch y.name {
	case "bilibili":
		return host == "b23.tv" || hostHas(host, "bilibili.com")
	case "douyin":
		return hostHas(host, "douyin.com") || hostHas(host, "iesdouyin.com")
	}
	return false
}

func (y *Ytdlp) cookieArgs() []string {
	c := strings.TrimSpace(y.deps.Cookie(y.name))
	if c == "" {
		return nil
	}
	return []string{"--add-headers", "Cookie: " + c}
}

func (y *Ytdlp) run(ctx context.Context, args ...string) ([]byte, error) {
	path := "yt-dlp"
	if y.deps.YtdlpPath != nil {
		if p := strings.TrimSpace(y.deps.YtdlpPath()); p != "" {
			path = p
		}
	}
	cmd := exec.CommandContext(ctx, path, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("yt-dlp 超时或已取消: %w", ctx.Err())
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		lines := strings.Split(msg, "\n")
		if len(lines) > 4 {
			lines = lines[len(lines)-4:]
		}
		return nil, fmt.Errorf("yt-dlp 失败: %s", strings.Join(lines, " | "))
	}
	return stdout.Bytes(), nil
}

func (y *Ytdlp) Parse(ctx context.Context, raw string) (*Result, error) {
	args := []string{"-J", "--no-playlist", "--no-warnings"}
	args = append(args, y.cookieArgs()...)
	args = append(args, "--", raw)
	out, err := y.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var info struct {
		Title      string  `json:"title"`
		Uploader   string  `json:"uploader"`
		Channel    string  `json:"channel"`
		Thumbnail  string  `json:"thumbnail"`
		Duration   float64 `json:"duration"`
		WebpageURL string  `json:"webpage_url"`
		Formats    []struct {
			FormatID       string `json:"format_id"`
			Ext            string `json:"ext"`
			Width          int    `json:"width"`
			Height         int    `json:"height"`
			Filesize       int64  `json:"filesize"`
			FilesizeApprox int64  `json:"filesize_approx"`
			VCodec         string `json:"vcodec"`
			ACodec         string `json:"acodec"`
			FormatNote     string `json:"format_note"`
		} `json:"formats"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return nil, fmt.Errorf("解析 yt-dlp 输出失败: %v", err)
	}
	res := &Result{
		Platform:  y.name,
		SourceURL: raw,
		Title:     strings.TrimSpace(info.Title),
		Author:    strings.TrimSpace(info.Uploader),
		Cover:     info.Thumbnail,
		Duration:  info.Duration,
	}
	if res.Author == "" {
		res.Author = strings.TrimSpace(info.Channel)
	}
	if res.Title == "" {
		res.Title = y.name + " 视频"
	}
	// 视频流按分辨率去重，高清在前。
	heights := map[int]bool{}
	for _, f := range info.Formats {
		if f.Height > 0 && f.VCodec != "none" && f.VCodec != "" {
			heights[f.Height] = true
		}
	}
	list := make([]int, 0, len(heights))
	for h := range heights {
		list = append(list, h)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(list)))
	if len(list) > 12 {
		list = list[:12]
	}
	for _, h := range list {
		res.Formats = append(res.Formats, Format{
			ID:     "h" + strconv.Itoa(h),
			Label:  fmt.Sprintf("%dP", h),
			Ext:    "mp4",
			Height: h,
		})
	}
	if len(res.Formats) == 0 {
		res.Formats = append(res.Formats, Format{ID: "best", Label: "最佳质量", Ext: "mp4"})
	}
	return res, nil
}

func heightFromFormatID(id string) int {
	if strings.HasPrefix(id, "h") {
		if n, err := strconv.Atoi(id[1:]); err == nil {
			return n
		}
	}
	return 0
}

func (y *Ytdlp) Download(ctx context.Context, res *Result, f Format, outBase string) (string, error) {
	args := []string{"--no-playlist", "--no-warnings", "--no-progress", "--merge-output-format", "mp4", "-o", outBase + ".%(ext)s"}
	if h := heightFromFormatID(f.ID); h > 0 {
		args = append(args, "-f", fmt.Sprintf("bestvideo[vcodec^=avc1][height<=%d]+bestaudio/bestvideo[height<=%d]+bestaudio/best[height<=%d]/best", h, h, h))
	}
	args = append(args, y.cookieArgs()...)
	args = append(args, "--", res.SourceURL)
	if _, err := y.run(ctx, args...); err != nil {
		return "", err
	}
	matches, _ := filepath.Glob(outBase + ".*")
	for _, m := range matches {
		if strings.HasSuffix(m, ".part") || strings.HasSuffix(m, ".ytdl") {
			continue
		}
		if st, err := os.Stat(m); err == nil && st.Size() > 0 {
			return m, nil
		}
	}
	return "", errors.New("yt-dlp 完成但没有找到输出文件")
}
