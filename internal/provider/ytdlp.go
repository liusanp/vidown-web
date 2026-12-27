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

// Ytdlp 用 yt-dlp 处理抖音等 yt-dlp 支持的平台（B站走独立的 Bilibili Provider）。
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
	case "youtube":
		return host == "youtu.be" || hostHas(host, "youtube.com") || hostHas(host, "youtube-nocookie.com")
	case "tiktok":
		return hostHas(host, "tiktok.com")
	case "weibo":
		return hostHas(host, "weibo.com") || hostHas(host, "weibo.cn")
	}
	return false
}

func cookieArgs(deps *Deps, channel string) []string {
	if deps == nil || deps.Cookie == nil {
		return nil
	}
	c := strings.TrimSpace(deps.Cookie(channel))
	if c == "" {
		return nil
	}
	return []string{"--add-headers", "Cookie: " + c}
}

func ytdlpRun(ctx context.Context, deps *Deps, args ...string) ([]byte, error) {
	path := "yt-dlp"
	if deps != nil && deps.YtdlpPath != nil {
		if p := strings.TrimSpace(deps.YtdlpPath()); p != "" {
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
	args = append(args, cookieArgs(y.deps, y.name)...)
	args = append(args, "--", raw)
	out, err := ytdlpRun(ctx, y.deps, args...)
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
			URL            string `json:"url"`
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

	// 按分辨率归并：优先「音视频合一」的流（可直接做直链），其次 avc1，最后其他编码。
	type cand struct {
		url      string
		hasAudio bool
		score    int
		width    int
	}
	byHeight := map[int]cand{}
	for _, f := range info.Formats {
		if f.Height <= 0 || f.VCodec == "none" || f.VCodec == "" {
			continue
		}
		hasAudio := f.ACodec != "none" && f.ACodec != ""
		sc := 0
		if hasAudio {
			sc += 100
		}
		if strings.HasPrefix(f.VCodec, "avc1") || strings.HasPrefix(f.VCodec, "h264") {
			sc += 10
		}
		if f.URL != "" {
			sc += 1
		}
		if cur, ok := byHeight[f.Height]; !ok || sc > cur.score {
			byHeight[f.Height] = cand{url: f.URL, hasAudio: hasAudio, score: sc, width: f.Width}
		}
	}
	heights := make([]int, 0, len(byHeight))
	for h := range byHeight {
		heights = append(heights, h)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(heights)))
	if len(heights) > 12 {
		heights = heights[:12]
	}
	for _, h := range heights {
		c := byHeight[h]
		base := h
		if c.width > 0 && c.width < base {
			base = c.width // 竖屏视频用短边标注（如 1080x1920 → 1080P）
		}
		f := Format{
			ID:     "h" + strconv.Itoa(h),
			Label:  fmt.Sprintf("%dP", base),
			Ext:    "mp4",
			Width:  c.width,
			Height: h,
		}
		if c.hasAudio && c.url != "" {
			f.DirectURL = c.url
		}
		res.Formats = append(res.Formats, f)
	}
	if y.name == "tiktok" || y.name == "weibo" {
		// TikTok CDN 需要页面的挑战 cookie；微博 CDN 要求 Referer 为 weibo.com。
		// 浏览器直链都打不开，只保留服务器代理下载。
		for i := range res.Formats {
			res.Formats[i].DirectURL = ""
		}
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

// ytdlpDownload 按档位选择格式，下载并合并为 mp4，返回落盘路径。
func ytdlpDownload(ctx context.Context, deps *Deps, channel, srcURL, formatID, outBase string) (string, error) {
	args := []string{"--no-playlist", "--no-warnings", "--no-progress", "--merge-output-format", "mp4", "-o", outBase + ".%(ext)s"}
	if h := heightFromFormatID(formatID); h > 0 {
		var sel string
		if channel == "tiktok" {
			// TikTok 是音视频合一的格式：同高度优先 h264，其次最佳（1080P 只有 h265）。
			sel = fmt.Sprintf("best[vcodec^=h264][height=%d]/best[height<=%d]/best", h, h)
		} else {
			sel = fmt.Sprintf("bestvideo[vcodec^=avc1][height<=%d]+bestaudio[ext=m4a]/bestvideo[vcodec^=avc1][height<=%d]+bestaudio/bestvideo[height<=%d]+bestaudio/best[height<=%d]/best", h, h, h, h)
		}
		args = append(args, "-f", sel)
	}
	args = append(args, cookieArgs(deps, channel)...)
	args = append(args, "--", srcURL)
	if _, err := ytdlpRun(ctx, deps, args...); err != nil {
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

func (y *Ytdlp) Download(ctx context.Context, res *Result, f Format, outBase string) (string, error) {
	return ytdlpDownload(ctx, y.deps, y.name, res.SourceURL, f.ID, outBase)
}
