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
	xStatusRe = regexp.MustCompile(`/(?:status|statuses)/(\d+)`)
	xSizeRe   = regexp.MustCompile(`/(\d+)x(\d+)/`)
)

// X（Twitter）通过 fxtwitter 的公开 API 拿推文与视频直链（无需登录）。
type X struct{ deps *Deps }

func NewX(d *Deps) *X { return &X{deps: d} }

func (x *X) Name() string { return "x" }

func (x *X) Match(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return hostHas(host, "x.com") || hostHas(host, "twitter.com")
}

func (x *X) client() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("重定向次数过多")
		}
		req.Header.Del("Referer")
		return nil
	}}
}

func (x *X) statusID(raw string) (string, error) {
	if m := xStatusRe.FindStringSubmatch(raw); m != nil {
		return m[1], nil
	}
	// 兼容 t.co 短链等：跟一次跳转
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		return "", errors.New("无法识别 X 链接")
	}
	req.Header.Set("User-Agent", browserUA)
	resp, err := x.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("展开 X 短链失败: %w", err)
	}
	resp.Body.Close()
	if resp.Request != nil && resp.Request.URL != nil {
		if m := xStatusRe.FindStringSubmatch(resp.Request.URL.String()); m != nil {
			return m[1], nil
		}
	}
	return "", errors.New("无法从链接里识别推文 ID")
}

func (x *X) Parse(ctx context.Context, raw string) (*Result, error) {
	id, err := x.statusID(raw)
	if err != nil {
		return nil, err
	}
	apiURL := "https://api.fxtwitter.com/status/" + id
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Accept", "application/json")
	resp, err := x.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 fxtwitter 接口失败: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fxtwitter 接口返回 HTTP %d: %s", resp.StatusCode, snippet(body))
	}
	var out struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Tweet   *struct {
			Text   string `json:"text"`
			Author struct {
				Name       string `json:"name"`
				ScreenName string `json:"screen_name"`
			} `json:"author"`
			Media struct {
				Videos []struct {
					URL          string  `json:"url"`
					ThumbnailURL string  `json:"thumbnail_url"`
					Duration     float64 `json:"duration"`
					Width        int     `json:"width"`
					Height       int     `json:"height"`
					Variants     []struct {
						URL         string  `json:"url"`
						Bitrate     float64 `json:"bitrate"`
						ContentType string  `json:"content_type"`
					} `json:"variants"`
				} `json:"videos"`
				Photos []struct {
					URL string `json:"url"`
				} `json:"photos"`
			} `json:"media"`
		} `json:"tweet"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("fxtwitter 响应异常: %s", snippet(body))
	}
	if out.Code != 200 || out.Tweet == nil {
		msg := out.Message
		if msg == "" {
			msg = snippet(body)
		}
		return nil, fmt.Errorf("获取 X 推文失败: %s", msg)
	}
	tw := out.Tweet
	text := strings.Join(strings.Fields(tw.Text), " ")
	if text == "" {
		text = "X 视频"
	}
	res := &Result{
		Platform:  "x",
		SourceURL: raw,
		Title:     text,
		Author:    strings.TrimSpace(tw.Author.Name),
	}
	if res.Author == "" {
		res.Author = tw.Author.ScreenName
	}
	if len(tw.Media.Videos) == 0 {
		if len(tw.Media.Photos) > 0 {
			return nil, errors.New("该推文是图片/文字，没有可下载的视频")
		}
		return nil, errors.New("该推文没有视频")
	}

	type cand struct {
		format Format
		base   int
		br     float64
	}
	var cands []cand
	seen := map[string]bool{}
	for _, v := range tw.Media.Videos {
		if res.Cover == "" {
			res.Cover = v.ThumbnailURL
		}
		if res.Duration == 0 {
			res.Duration = v.Duration
		}
		for _, variant := range v.Variants {
			if variant.ContentType != "video/mp4" || variant.URL == "" {
				continue
			}
			if seen[variant.URL] {
				continue
			}
			seen[variant.URL] = true
			w, h := 0, 0
			if m := xSizeRe.FindStringSubmatch(variant.URL); m != nil {
				fmt.Sscanf(m[1], "%d", &w)
				fmt.Sscanf(m[2], "%d", &h)
			}
			if w == 0 && h == 0 && variant.URL == v.URL {
				w, h = v.Width, v.Height
			}
			base := h
			if w > 0 && (base == 0 || w < base) {
				base = w
			}
			label := "视频"
			if base > 0 {
				label = fmt.Sprintf("%dP", base)
			}
			f := Format{
				Label:     label,
				Ext:       "mp4",
				Width:     w,
				Height:    h,
				DirectURL: variant.URL,
			}
			cands = append(cands, cand{format: f, base: base, br: variant.Bitrate})
		}
	}
	if len(cands) == 0 {
		// 没有 variants 时退回 video.url
		for _, v := range tw.Media.Videos {
			if v.URL == "" {
				continue
			}
			base := v.Height
			if v.Width > 0 && (base == 0 || v.Width < base) {
				base = v.Width
			}
			label := "视频"
			if base > 0 {
				label = fmt.Sprintf("%dP", base)
			}
			cands = append(cands, cand{format: Format{Label: label, Ext: "mp4", Width: v.Width, Height: v.Height, DirectURL: v.URL}, base: base})
		}
	}
	if len(cands) == 0 {
		return nil, errors.New("该推文没有可用的视频地址")
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].base != cands[j].base {
			return cands[i].base > cands[j].base
		}
		return cands[i].br > cands[j].br
	})
	for i := range cands {
		f := cands[i].format
		f.ID = fmt.Sprintf("x%d", i)
		res.Formats = append(res.Formats, f)
	}
	if res.Cover == "" && len(tw.Media.Photos) > 0 {
		res.Cover = tw.Media.Photos[0].URL
	}
	return res, nil
}

func (x *X) Download(ctx context.Context, res *Result, f Format, outBase string) (string, error) {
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, direct, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Accept", "*/*")
	resp, err := x.client().Do(req)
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
