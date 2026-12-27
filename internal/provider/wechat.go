package provider

import (
	"bytes"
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
	"strings"
)

const browserUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

var (
	wechatSphRe  = regexp.MustCompile(`weixin\.qq\.com/sph/([A-Za-z0-9_-]+)`)
	wechatPrevRe = regexp.MustCompile(`finder-preview/pages/sph\?[^\s#]*\bid=([A-Za-z0-9_-]+)`)
)

// Wechat 视频号：用元宝登录态换 token，再取带明文 MP4 地址的 feed 信息。
type Wechat struct{ deps *Deps }

func NewWechat(d *Deps) *Wechat { return &Wechat{deps: d} }

func (w *Wechat) Name() string { return "wechat" }

func (w *Wechat) Match(raw string) bool {
	return wechatSphRe.MatchString(raw) || wechatPrevRe.MatchString(raw) ||
		strings.Contains(raw, "channels.weixin.qq.com/finder-preview/pages/feed")
}

func (w *Wechat) Parse(ctx context.Context, raw string) (*Result, error) {
	cookie := strings.TrimSpace(w.deps.Cookie("wechat"))
	if cookie == "" {
		return nil, errors.New("未配置视频号 Cookie：请到管理后台配置，或从 CDP 提取")
	}
	var token, eid string
	if u, err := url.Parse(raw); err == nil && strings.Contains(u.Path, "/finder-preview/pages/feed") {
		token, eid = u.Query().Get("token"), u.Query().Get("eid")
	}
	if token == "" || eid == "" {
		id := ""
		if m := wechatSphRe.FindStringSubmatch(raw); m != nil {
			id = m[1]
		} else if m := wechatPrevRe.FindStringSubmatch(raw); m != nil {
			id = m[1]
		}
		if id == "" {
			return nil, errors.New("无法识别视频号链接")
		}
		var err error
		token, eid, err = w.exchange(ctx, cookie, id)
		if err != nil {
			return nil, err
		}
	}
	res, err := w.fetch(ctx, token, eid)
	if err != nil {
		return nil, err
	}
	res.SourceURL = raw
	return res, nil
}

func cookieField(cookie, name string) string {
	for _, part := range strings.Split(cookie, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && strings.TrimSpace(kv[0]) == name {
			return kv[1]
		}
	}
	return ""
}

func rawCode(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	return strings.Trim(s, "\"")
}

func (w *Wechat) exchange(ctx context.Context, cookie, id string) (token, eid string, err error) {
	user := cookieField(cookie, "hy_user")
	if user == "" {
		return "", "", errors.New("视频号 Cookie 缺少 hy_user，请重新从 CDP 提取或在管理后台更新")
	}
	body, _ := json.Marshal(map[string]any{
		"type":  "video_channel_url",
		"url":   "https://weixin.qq.com/sph/" + id,
		"scene": 1,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://yuanbao.tencent.com/api/weixin/get_parse_result", bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://yuanbao.tencent.com")
	req.Header.Set("Referer", "https://yuanbao.tencent.com/")
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("X-Source", "web")
	req.Header.Set("X-Platform", "mac")
	req.Header.Set("X-Language", "zh-CN")
	req.Header.Set("X-Id", user)
	req.Header.Set("T-Userid", user)
	req.Header.Set("Cookie", cookie)

	resp, err := w.deps.Client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("请求元宝解析接口失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", "", fmt.Errorf("元宝登录态已失效（HTTP %d），请在管理后台更新视频号 Cookie", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("元宝解析接口返回 HTTP %d: %s", resp.StatusCode, snippet(raw))
	}
	var out struct {
		Code  json.RawMessage `json:"code"`
		Msg   string          `json:"msg"`
		Error struct {
			Code    json.RawMessage `json:"code"`
			Message string          `json:"message"`
		} `json:"error"`
		Data struct {
			PlayableURL string `json:"playable_url"`
			WxExportID  string `json:"wx_export_id"`
			Token       string `json:"token"`
			ExportID    string `json:"export_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", fmt.Errorf("元宝解析接口响应异常: %s", snippet(raw))
	}
	if code := rawCode(out.Code); code != "" && code != "0" {
		switch code {
		case "20000", "401", "1001", "20036":
			return "", "", errors.New("元宝登录态已失效，请在管理后台更新视频号 Cookie")
		}
		return "", "", fmt.Errorf("元宝解析失败（%s）%s", code, out.Msg)
	}
	if code := rawCode(out.Error.Code); code != "" && code != "0" {
		return "", "", fmt.Errorf("元宝解析失败: %s", out.Error.Message)
	}
	if pu := out.Data.PlayableURL; pu != "" {
		if u, err := url.Parse(pu); err == nil {
			q := u.Query()
			token = q.Get("token")
			eid = q.Get("eid")
		}
	}
	if token == "" {
		token = out.Data.Token
	}
	if eid == "" {
		eid = out.Data.WxExportID
		if eid == "" {
			eid = out.Data.ExportID
		}
	}
	if token == "" || eid == "" {
		return "", "", fmt.Errorf("元宝没有返回播放凭据: %s", snippet(raw))
	}
	return token, eid, nil
}

func plainErr(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}

func (w *Wechat) fetch(ctx context.Context, token, eid string) (*Result, error) {
	body, _ := json.Marshal(map[string]any{
		"baseReq":  map[string]any{"generalToken": token},
		"exportId": eid,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://channels.weixin.qq.com/finder-preview/api/feed/get_feed_info", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://channels.weixin.qq.com")
	req.Header.Set("Referer", "https://channels.weixin.qq.com/finder-preview/pages/feed")
	req.Header.Set("User-Agent", browserUA)

	resp, err := w.deps.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求视频信息失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("视频信息接口返回 HTTP %d: %s", resp.StatusCode, snippet(raw))
	}
	var out struct {
		ErrCode json.RawMessage `json:"errCode"`
		ErrMsg  json.RawMessage `json:"errMsg"`
		Data    struct {
			AuthorInfo struct {
				Nickname string `json:"nickname"`
			} `json:"authorInfo"`
			FeedInfo struct {
				Description string            `json:"description"`
				CoverURL    string            `json:"coverUrl"`
				VideoURL    string            `json:"videoUrl"`
				PicInfo     []json.RawMessage `json:"picInfo"`
				H264        struct {
					VideoURL string `json:"videoUrl"`
				} `json:"h264VideoInfo"`
				H265 struct {
					VideoURL string `json:"videoUrl"`
				} `json:"h265VideoInfo"`
			} `json:"feedInfo"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("视频信息响应异常: %s", snippet(raw))
	}
	if code := rawCode(out.ErrCode); code != "" && code != "0" {
		msg := plainErr(out.ErrMsg)
		if msg == "" {
			msg = snippet(raw)
		}
		return nil, fmt.Errorf("获取视频信息失败（%s）：%s", code, msg)
	}
	f := out.Data.FeedInfo
	res := &Result{
		Platform: "wechat",
		Title:    strings.TrimSpace(f.Description),
		Author:   strings.TrimSpace(out.Data.AuthorInfo.Nickname),
		Cover:    f.CoverURL,
	}
	if res.Title == "" {
		res.Title = "视频号视频"
	}
	if f.H264.VideoURL != "" {
		res.Formats = append(res.Formats, Format{ID: "h264", Label: "H.264 · 通用兼容", Ext: "mp4", Note: "默认", DirectURL: f.H264.VideoURL})
	}
	if f.H265.VideoURL != "" {
		res.Formats = append(res.Formats, Format{ID: "h265", Label: "H.265 · 体积更小", Ext: "mp4", Note: "高压缩", DirectURL: f.H265.VideoURL})
	}
	if len(res.Formats) == 0 && f.VideoURL != "" {
		res.Formats = append(res.Formats, Format{ID: "default", Label: "默认清晰度", Ext: "mp4", DirectURL: f.VideoURL})
	}
	if len(res.Formats) == 0 {
		if len(f.PicInfo) > 0 {
			return nil, errors.New("该链接是图文内容，没有可下载的视频")
		}
		return nil, errors.New("该视频没有可用的播放地址")
	}
	return res, nil
}

func (w *Wechat) Download(ctx context.Context, res *Result, f Format, outBase string) (string, error) {
	videoURL := f.DirectURL
	if videoURL == "" {
		for _, x := range res.Formats {
			if x.ID == f.ID {
				videoURL = x.DirectURL
				break
			}
		}
	}
	if videoURL == "" {
		return "", errors.New("下载地址缺失，请重新解析")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, videoURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Referer", "https://channels.weixin.qq.com/")
	resp, err := w.deps.Client.Do(req)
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
