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
	"sort"
	"strings"
)

var (
	xhsNewSetRe      = regexp.MustCompile(`new Set\(\[[^\]]*\]\)`)
	xhsEmptyNewSetRe = regexp.MustCompile(`new Set\(\)`)
)

// Xiaohongshu 通过笔记分享页 HTML 里的 window.__INITIAL_STATE__ 取笔记数据与视频直链（无需登录）。
type Xiaohongshu struct{ deps *Deps }

func NewXiaohongshu(d *Deps) *Xiaohongshu { return &Xiaohongshu{deps: d} }

func (x *Xiaohongshu) Name() string { return "xiaohongshu" }

func (x *Xiaohongshu) Match(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return hostHas(host, "xiaohongshu.com") || hostHas(host, "xhslink.com")
}

func (x *Xiaohongshu) client() *http.Client {
	return &http.Client{
		// 不能带 Accept-Encoding: gzip：小红书会因此返回精简版页面（没有 noteDetailMap）。
		Transport: &http.Transport{DisableCompression: true},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("重定向次数过多")
			}
			req.Header.Del("Referer")
			return nil
		},
	}
}

func (x *Xiaohongshu) get(ctx context.Context, pageURL, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	if x.deps.Cookie != nil {
		if c := strings.TrimSpace(x.deps.Cookie("xiaohongshu")); c != "" {
			req.Header.Set("Cookie", c)
		}
	}
	return x.client().Do(req)
}

func (x *Xiaohongshu) Parse(ctx context.Context, raw string) (*Result, error) {
	pageURL := raw
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("无法识别小红书链接")
	}
	if strings.HasSuffix(strings.ToLower(u.Hostname()), "xhslink.com") {
		resp, err := x.get(ctx, raw, "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		if err != nil {
			return nil, fmt.Errorf("展开小红书短链失败: %w", err)
		}
		resp.Body.Close()
		if resp.Request == nil || resp.Request.URL == nil {
			return nil, errors.New("无法展开小红书短链")
		}
		pageURL = resp.Request.URL.String()
	}

	resp, err := x.get(ctx, pageURL, "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	if err != nil {
		return nil, fmt.Errorf("请求小红书页面失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("小红书页面返回 HTTP %d（链接可能已过期）", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	page := string(body)
	i := strings.Index(page, "__INITIAL_STATE__")
	if i < 0 {
		return nil, errors.New("小红书页面里没有找到笔记数据（链接可能已过期，请重新复制分享链接）")
	}
	rest := page[i:]
	j := strings.Index(rest, "{")
	if j < 0 {
		return nil, errors.New("小红书页面数据格式异常")
	}
	sub := rest[j:]
	if k := strings.Index(sub, "</script>"); k >= 0 {
		sub = sub[:k]
	}
	sub = strings.ReplaceAll(sub, "undefined", "null")
	sub = xhsNewSetRe.ReplaceAllString(sub, "[]")
	sub = xhsEmptyNewSetRe.ReplaceAllString(sub, "[]")
	var root map[string]any
	if err := json.Unmarshal([]byte(sub), &root); err != nil {
		return nil, fmt.Errorf("解析小红书笔记数据失败（页面结构可能已变）: %v", err)
	}
	noteRoot := mapOf(root["note"])
	ndm := mapOf(noteRoot["noteDetailMap"])
	if ndm == nil || len(ndm) == 0 {
		return nil, errors.New("小红书笔记不存在或已失效，请重新复制分享链接")
	}
	var entry map[string]any
	if m := regexp.MustCompile(`[0-9a-f]{24}`).FindString(pageURL); m != "" {
		entry = mapOf(ndm[m])
	}
	if entry == nil {
		for _, v := range ndm {
			entry = mapOf(v)
			break
		}
	}
	note := mapOf(entry["note"])
	if len(note) == 0 {
		return nil, errors.New("小红书笔记详情为空（可能需要登录或链接已过期）")
	}
	noteType := strOf(note["type"])
	if noteType == "normal" {
		return nil, errors.New("这是小红书图文笔记，没有可下载的视频")
	}
	video := mapOf(note["video"])
	if video == nil {
		return nil, errors.New("该小红书笔记没有视频")
	}
	stream := mapOf(mapOf(video["media"])["stream"])
	if stream == nil {
		return nil, errors.New("小红书笔记里没有视频流")
	}

	title := strings.TrimSpace(strOf(note["title"]))
	if title == "" {
		title = strings.TrimSpace(strOf(note["desc"]))
	}
	if title == "" {
		title = "小红书视频"
	}
	cover := ""
	if arr, ok := note["imageList"].([]any); ok && len(arr) > 0 {
		cover = strOf(mapOf(arr[0])["urlDefault"])
	}
	res := &Result{
		Platform:  "xiaohongshu",
		SourceURL: raw,
		Title:     title,
		Author:    strings.TrimSpace(strOf(mapOf(note["user"])["nickname"])),
		Cover:     cover,
	}
	if d := numOf(mapOf(video["capa"])["duration"]); d > 0 {
		res.Duration = d
	}

	seen := map[string]bool{}
	baseOf := func(f Format) int {
		if f.Width > 0 && f.Height > 0 {
			if f.Width < f.Height {
				return f.Width
			}
			return f.Height
		}
		if f.Height > 0 {
			return f.Height
		}
		return f.Width
	}
	for _, codec := range []string{"h264", "h265", "av1", "h266"} {
		arr, _ := stream[codec].([]any)
		for _, e := range arr {
			m := mapOf(e)
			if m == nil {
				continue
			}
			u := strOf(m["masterUrl"])
			if u == "" {
				if b, ok := m["backupUrls"].([]any); ok && len(b) > 0 {
					u = strOf(b[0])
				}
			}
			if u == "" {
				continue
			}
			if strings.HasPrefix(u, "http://") {
				u = "https://" + strings.TrimPrefix(u, "http://")
			}
			w := int(numOf(m["width"]))
			h := int(numOf(m["height"]))
			f := Format{
				ID:        fmt.Sprintf("xhs%d", len(res.Formats)),
				Label:     "视频",
				Ext:       "mp4",
				Width:     w,
				Height:    h,
				Filesize:  int64(numOf(m["size"])),
				DirectURL: u,
			}
			if base := baseOf(f); base > 0 {
				f.Label = fmt.Sprintf("%dP", base)
			}
			if codec != "h264" {
				f.Label += " · " + strings.ToUpper(codec)
			}
			key := fmt.Sprintf("%s-%d", codec, baseOf(f))
			if seen[key] {
				continue
			}
			seen[key] = true
			res.Formats = append(res.Formats, f)
		}
	}
	if len(res.Formats) == 0 {
		return nil, errors.New("小红书笔记里没有可用的视频地址")
	}
	sort.SliceStable(res.Formats, func(i, j int) bool { return baseOf(res.Formats[i]) > baseOf(res.Formats[j]) })
	for i := range res.Formats {
		res.Formats[i].ID = fmt.Sprintf("xhs%d", i)
	}
	return res, nil
}

func (x *Xiaohongshu) Download(ctx context.Context, res *Result, f Format, outBase string) (string, error) {
	direct := f.DirectURL
	if direct == "" {
		for _, cand := range res.Formats {
			if cand.ID == f.ID {
				direct = cand.DirectURL
				break
			}
		}
	}
	if direct == "" {
		return "", errors.New("下载地址缺失，请重新解析")
	}
	resp, err := x.get(ctx, direct, "*/*")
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
