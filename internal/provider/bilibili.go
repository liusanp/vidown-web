package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var bilibiliBVRe = regexp.MustCompile(`BV[0-9A-Za-z]{10}`)

// Bilibili 直接调用 B 站 web 接口：view 拿元数据，playurl 拿清晰度与 CDN 直链；
// 服务器代理下载仍交给 yt-dlp（合并音视频）。
type Bilibili struct{ deps *Deps }

func NewBilibili(d *Deps) *Bilibili { return &Bilibili{deps: d} }

func (b *Bilibili) Name() string { return "bilibili" }

func (b *Bilibili) Match(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "b23.tv" || hostHas(host, "bilibili.com")
}

func (b *Bilibili) apiGet(ctx context.Context, endpoint, referer, cookie string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Referer", referer)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := b.deps.Client.Do(req)
	if err != nil {
		return fmt.Errorf("请求 B 站接口失败: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("B 站接口返回 HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("B 站接口响应异常: %s", snippet(body))
	}
	return nil
}

func (b *Bilibili) resolve(ctx context.Context, raw string) (string, error) {
	if m := bilibiliBVRe.FindString(raw); m != "" {
		return m, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("无法识别 B 站链接")
	}
	if strings.ToLower(u.Hostname()) == "b23.tv" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", browserUA)
		resp, err := b.deps.Client.Do(req)
		if err != nil {
			return "", fmt.Errorf("展开 b23.tv 短链失败: %w", err)
		}
		resp.Body.Close()
		if resp.Request != nil && resp.Request.URL != nil {
			if m := bilibiliBVRe.FindString(resp.Request.URL.String()); m != "" {
				return m, nil
			}
		}
		return "", errors.New("b23.tv 短链里没有找到 BV 号")
	}
	return "", errors.New("无法从链接里识别 BV 号")
}

func (b *Bilibili) Parse(ctx context.Context, raw string) (*Result, error) {
	bvid, err := b.resolve(ctx, raw)
	if err != nil {
		return nil, err
	}
	cookie := ""
	if b.deps.Cookie != nil {
		cookie = strings.TrimSpace(b.deps.Cookie("bilibili"))
	}
	referer := "https://www.bilibili.com/video/" + bvid

	var view struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Bvid     string `json:"bvid"`
			Cid      int64  `json:"cid"`
			Title    string `json:"title"`
			Pic      string `json:"pic"`
			Duration int    `json:"duration"`
			Owner    struct {
				Name string `json:"name"`
			} `json:"owner"`
		} `json:"data"`
	}
	endpoint := "https://api.bilibili.com/x/web-interface/view?bvid=" + url.QueryEscape(bvid)
	if err := b.apiGet(ctx, endpoint, referer, cookie, &view); err != nil {
		return nil, err
	}
	if view.Code != 0 {
		return nil, fmt.Errorf("获取 B 站视频信息失败（%d）：%s", view.Code, view.Message)
	}
	d := view.Data
	if d.Cid == 0 {
		return nil, errors.New("B 站视频缺少 cid")
	}

	res := &Result{
		Platform:  "bilibili",
		SourceURL: raw,
		Title:     strings.TrimSpace(d.Title),
		Author:    strings.TrimSpace(d.Owner.Name),
		Cover:     d.Pic,
		Duration:  float64(d.Duration),
	}
	if res.Title == "" {
		res.Title = "B 站视频"
	}

	// DASH：拿清晰度列表（按高度归并）
	var play struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			AcceptQuality     []int    `json:"accept_quality"`
			AcceptDescription []string `json:"accept_description"`
			Dash              struct {
				Video []struct {
					ID      int    `json:"id"`
					BaseURL string `json:"baseUrl"`
					Height  int    `json:"height"`
				} `json:"video"`
			} `json:"dash"`
		} `json:"data"`
	}
	q := url.Values{}
	q.Set("bvid", bvid)
	q.Set("cid", strconv.FormatInt(d.Cid, 10))
	q.Set("fnval", "4048")
	q.Set("fnver", "0")
	q.Set("fourk", "1")
	q.Set("qn", "127")
	q.Set("try_look", "1")
	if err := b.apiGet(ctx, "https://api.bilibili.com/x/player/playurl?"+q.Encode(), referer, cookie, &play); err != nil {
		return nil, err
	}
	if play.Code != 0 {
		return nil, fmt.Errorf("获取 B 站播放信息失败（%d）：%s", play.Code, play.Message)
	}
	qnByHeight := map[int]int{}
	for _, v := range play.Data.Dash.Video {
		if v.Height > 0 && v.BaseURL != "" {
			if _, ok := qnByHeight[v.Height]; !ok {
				qnByHeight[v.Height] = v.ID
			}
		}
	}
	if len(qnByHeight) == 0 {
		return nil, errors.New("B 站没有返回可播放的清晰度")
	}
	heights := make([]int, 0, len(qnByHeight))
	for h := range qnByHeight {
		heights = append(heights, h)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(heights)))
	if len(heights) > 12 {
		heights = heights[:12]
	}

	// html5 渐进 mp4 直链（匿名一般只有 720P / 360P；登录后可能更多）
	direct := make([]string, len(heights))
	sizes := make([]int64, len(heights))
	var wg sync.WaitGroup
	for i, h := range heights {
		qn := qnByHeight[h]
		if qn <= 0 {
			continue
		}
		wg.Add(1)
		go func(i, qn int) {
			defer wg.Done()
			u, sz, err := b.durlLink(ctx, bvid, d.Cid, qn, referer, cookie)
			if err == nil {
				direct[i] = u
				sizes[i] = sz
			}
		}(i, qn)
	}
	wg.Wait()

	for i, h := range heights {
		f := Format{
			ID:     "h" + strconv.Itoa(h),
			Label:  fmt.Sprintf("%dP", h),
			Ext:    "mp4",
			Height: h,
		}
		if direct[i] != "" {
			f.DirectURL = direct[i]
			f.Filesize = sizes[i]
		}
		res.Formats = append(res.Formats, f)
	}
	return res, nil
}

func (b *Bilibili) durlLink(ctx context.Context, bvid string, cid int64, qn int, referer, cookie string) (string, int64, error) {
	q := url.Values{}
	q.Set("bvid", bvid)
	q.Set("cid", strconv.FormatInt(cid, 10))
	q.Set("qn", strconv.Itoa(qn))
	q.Set("fnval", "1")
	q.Set("fnver", "0")
	q.Set("platform", "html5")
	q.Set("high_quality", "1")
	q.Set("try_look", "1")
	var out struct {
		Code int `json:"code"`
		Data struct {
			Quality int `json:"quality"`
			Durl    []struct {
				URL  string `json:"url"`
				Size int64  `json:"size"`
			} `json:"durl"`
		} `json:"data"`
	}
	if err := b.apiGet(ctx, "https://api.bilibili.com/x/player/playurl?"+q.Encode(), referer, cookie, &out); err != nil {
		return "", 0, err
	}
	if out.Code != 0 || len(out.Data.Durl) == 0 {
		return "", 0, errors.New("no durl")
	}
	if out.Data.Quality != qn {
		return "", 0, errors.New("quality fallback")
	}
	return out.Data.Durl[0].URL, out.Data.Durl[0].Size, nil
}

func (b *Bilibili) Download(ctx context.Context, res *Result, f Format, outBase string) (string, error) {
	return ytdlpDownload(ctx, b.deps, "bilibili", res.SourceURL, f.ID, outBase)
}
