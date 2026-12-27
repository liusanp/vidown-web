// Package provider 按链接平台选择解析器，并统一解析 / 下载接口。
package provider

import (
	"context"
	"net/http"
	"regexp"
	"strings"
)

type Format struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Ext      string `json:"ext,omitempty"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	Filesize int64  `json:"filesize,omitempty"`
	Note     string `json:"note,omitempty"`
	// DirectURL 是平台 CDN 直链（带时效签名），下发给前端供用户直链下载。
	DirectURL string `json:"direct_url,omitempty"`
}

type Result struct {
	Platform  string   `json:"platform"`
	SourceURL string   `json:"source_url"`
	Title     string   `json:"title"`
	Author    string   `json:"author"`
	Cover     string   `json:"cover"`
	Duration  float64  `json:"duration,omitempty"`
	Formats   []Format `json:"formats"`
}

type Deps struct {
	Client    *http.Client
	Cookie    func(channel string) string
	YtdlpPath func() string
}

type Provider interface {
	Name() string
	Match(raw string) bool
	Parse(ctx context.Context, raw string) (*Result, error)
	Download(ctx context.Context, res *Result, f Format, outBase string) (string, error)
}

type Registry struct{ providers []Provider }

func NewRegistry(d *Deps) *Registry {
	return &Registry{providers: []Provider{
		NewWechat(d),
		NewBilibili(d),
		NewDouyin(d),
		NewXiaohongshu(d),
		NewX(d),
		NewYtdlp(d, "youtube"),
		NewYtdlp(d, "tiktok"),
		NewYtdlp(d, "weibo"),
	}}
}

func (r *Registry) Find(raw string) (Provider, bool) {
	for _, p := range r.providers {
		if p.Match(raw) {
			return p, true
		}
	}
	return nil, false
}

var (
	urlRe     = regexp.MustCompile(`https?://[^\s<>"'，。；、）()]+`)
	bareURLRe = regexp.MustCompile(`(?i)(?:[a-z0-9-]+\.)+(?:com|cn|tv|be|net|org)/[^\s<>"'，。；、）()]+`)
)

// ExtractURL 从粘贴文本（可能带分享文案）里提取第一个链接。
func ExtractURL(text string) string {
	text = strings.TrimSpace(text)
	if m := urlRe.FindString(text); m != "" {
		return strings.TrimRight(m, ".,;:!?")
	}
	if m := bareURLRe.FindString(text); m != "" {
		return "https://" + strings.TrimRight(m, ".,;:!?")
	}
	return ""
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	r := []rune(s)
	if len(r) > 160 {
		return string(r[:160]) + "…"
	}
	return s
}
