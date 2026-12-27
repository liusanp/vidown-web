package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const douyinUA = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"

var douyinIDRe = regexp.MustCompile(`/video/(\d{10,})`)

// Douyin 通过分享页（www.iesdouyin.com/share/video/<id>）内嵌的 _ROUTER_DATA 拿视频信息与 play 直链，
// 不依赖登录态，也不依赖 yt-dlp（yt-dlp 的抖音 extractor 需要签名 cookie，容易失效）。
type Douyin struct{ deps *Deps }

func NewDouyin(d *Deps) *Douyin { return &Douyin{deps: d} }

func (d *Douyin) Name() string { return "douyin" }

func (d *Douyin) Match(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return hostHas(host, "douyin.com") || hostHas(host, "iesdouyin.com")
}

func (d *Douyin) request(ctx context.Context, endpoint string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", douyinUA)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	// 跳转到 CDN 时 Go 会自动带上 Referer: aweme.snssdk.com，抖音 CDN 会因此 403，这里去掉。
	client := &http.Client{CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("重定向次数过多")
		}
		next.Header.Del("Referer")
		return nil
	}}
	return client.Do(req)
}

func (d *Douyin) resolveID(ctx context.Context, raw string) (string, error) {
	if m := douyinIDRe.FindStringSubmatch(raw); m != nil {
		return m[1], nil
	}
	resp, err := d.request(ctx, raw)
	if err != nil {
		return "", fmt.Errorf("展开抖音短链失败: %w", err)
	}
	resp.Body.Close()
	if resp.Request != nil && resp.Request.URL != nil {
		if m := douyinIDRe.FindStringSubmatch(resp.Request.URL.String()); m != nil {
			return m[1], nil
		}
	}
	return "", errors.New("无法从链接里识别抖音视频 ID")
}

func findMapKey(v any, key string) map[string]any {
	switch x := v.(type) {
	case map[string]any:
		if m, ok := x[key].(map[string]any); ok {
			return m
		}
		for _, vv := range x {
			if r := findMapKey(vv, key); r != nil {
				return r
			}
		}
	case []any:
		for _, vv := range x {
			if r := findMapKey(vv, key); r != nil {
				return r
			}
		}
	}
	return nil
}

func mapOf(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func strOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func numOf(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case string:
		f, _ := strconv.ParseFloat(n, 64)
		return f
	}
	return 0
}

func firstURL(v any) string {
	if arr, ok := v.([]any); ok && len(arr) > 0 {
		return strOf(arr[0])
	}
	return ""
}

func (d *Douyin) Parse(ctx context.Context, raw string) (*Result, error) {
	id, err := d.resolveID(ctx, raw)
	if err != nil {
		return nil, err
	}
	resp, err := d.request(ctx, "https://www.iesdouyin.com/share/video/"+id+"/")
	if err != nil {
		return nil, fmt.Errorf("请求抖音分享页失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("抖音分享页返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	page := string(body)
	i := strings.Index(page, "window._ROUTER_DATA")
	if i < 0 {
		return nil, errors.New("抖音分享页里没有找到视频数据（可能被风控或页面结构已变）")
	}
	rest := page[i:]
	j := strings.Index(rest, "{")
	if j < 0 {
		return nil, errors.New("抖音分享页数据格式异常")
	}
	var root map[string]any
	if err := json.NewDecoder(strings.NewReader(rest[j:])).Decode(&root); err != nil {
		return nil, fmt.Errorf("解析抖音分享页数据失败: %v", err)
	}
	vr := findMapKey(root, "videoInfoRes")
	if vr == nil {
		return nil, errors.New("抖音分享页里没有找到视频信息")
	}
	items, _ := vr["item_list"].([]any)
	if len(items) == 0 {
		return nil, errors.New("该抖音视频不可用（可能已删除、仅自己可见或需要登录）")
	}
	item := mapOf(items[0])
	if item == nil {
		return nil, errors.New("抖音视频数据格式异常")
	}

	author := mapOf(item["author"])
	video := mapOf(item["video"])
	if video == nil {
		return nil, errors.New("该抖音内容不是视频（可能是图文）")
	}
	desc := strings.TrimSpace(strOf(item["desc"]))
	if desc == "" {
		desc = "抖音视频"
	}
	playAddr := mapOf(video["play_addr"])
	uri := strOf(playAddr["uri"])
	if uri == "" {
		if u, err := url.Parse(firstURL(playAddr["url_list"])); err == nil {
			uri = u.Query().Get("video_id")
		}
	}
	if uri == "" {
		return nil, errors.New("抖音视频没有可用的播放地址")
	}

	res := &Result{
		Platform:  "douyin",
		SourceURL: raw,
		Title:     desc,
		Author:    strings.TrimSpace(strOf(author["nickname"])),
		Cover:     firstURL(mapOf(video["cover"])["url_list"]),
	}
	if dur := numOf(video["duration"]); dur > 0 {
		if dur > 1000 {
			dur = dur / 1000
		}
		res.Duration = dur
	}

	w := int(numOf(video["width"]))
	h := int(numOf(video["height"]))
	base := h
	if w > 0 && (base == 0 || w < base) {
		base = w
	}
	heights := make([]int, 0, 3)
	for _, c := range []int{1080, 720, 540} {
		if base <= 0 || c <= base {
			heights = append(heights, c)
		}
	}
	if len(heights) == 0 {
		heights = append(heights, base)
	}
	for _, hh := range heights {
		u := "https://aweme.snssdk.com/aweme/v1/play/?video_id=" + url.QueryEscape(uri) +
			"&ratio=" + strconv.Itoa(hh) + "p&line=0"
		res.Formats = append(res.Formats, Format{
			ID:        "h" + strconv.Itoa(hh),
			Label:     fmt.Sprintf("%dP", hh),
			Ext:       "mp4",
			Height:    hh,
			DirectURL: u,
		})
	}
	return res, nil
}

func (d *Douyin) Download(ctx context.Context, res *Result, f Format, outBase string) (string, error) {
	direct := f.DirectURL
	if direct == "" {
		for _, x := range res.Formats {
			if x.ID == f.ID {
				direct = x.DirectURL
				break
			}
		}
	}
	if direct == "" {
		return "", errors.New("下载地址缺失，请重新解析")
	}
	resp, err := d.request(ctx, direct)
	if err != nil {
		return "", fmt.Errorf("下载失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载失败: HTTP %d（链接可能已过期，请重新解析）", resp.StatusCode)
	}
	path := outBase + ".mp4"
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	fw, err := os.Create(path)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(fw, resp.Body)
	cerr := fw.Close()
	if err != nil {
		os.Remove(path)
		return "", fmt.Errorf("下载中断: %w", err)
	}
	if cerr != nil {
		os.Remove(path)
		return "", cerr
	}
	if n == 0 {
		os.Remove(path)
		return "", errors.New("下载内容为空")
	}
	return path, nil
}
