package cdp

import (
	"context"
	"fmt"
	"strings"
)

// ChannelSpec 描述一个视频渠道在共享浏览器里的登录态来源。
type ChannelSpec struct {
	ID          string
	Name        string
	Site        string // 用于在 CDP 里找对应的标签页
	CookieMatch func(Cookie) bool
}

var Channels = []ChannelSpec{
	{
		ID: "wechat", Name: "视频号", Site: "yuanbao.tencent.com",
		CookieMatch: func(c Cookie) bool {
			return strings.HasPrefix(c.Name, "hy_") && strings.Contains(c.Domain, "tencent.com")
		},
	},
	{
		ID: "bilibili", Name: "B站", Site: "bilibili.com",
		CookieMatch: func(c Cookie) bool { return strings.Contains(c.Domain, "bilibili.com") },
	},
	{
		ID: "douyin", Name: "抖音", Site: "douyin.com",
		CookieMatch: func(c Cookie) bool { return strings.Contains(c.Domain, "douyin.com") },
	},
	{
		ID: "xiaohongshu", Name: "小红书", Site: "xiaohongshu.com",
		CookieMatch: func(c Cookie) bool { return strings.Contains(c.Domain, "xiaohongshu.com") },
	},
	{
		ID: "youtube", Name: "YouTube", Site: "youtube.com",
		CookieMatch: func(c Cookie) bool {
			return strings.Contains(c.Domain, "youtube.com") || strings.Contains(c.Domain, "google.com")
		},
	},
	{
		ID: "tiktok", Name: "TikTok", Site: "tiktok.com",
		CookieMatch: func(c Cookie) bool { return strings.Contains(c.Domain, "tiktok.com") },
	},
	{
		ID: "weibo", Name: "微博", Site: "weibo.com",
		CookieMatch: func(c Cookie) bool {
			return strings.Contains(c.Domain, "weibo.com") || strings.Contains(c.Domain, "weibo.cn")
		},
	},
}

func ChannelByID(id string) (ChannelSpec, bool) {
	for _, c := range Channels {
		if c.ID == id {
			return c, true
		}
	}
	return ChannelSpec{}, false
}

// ExtractCookie 从 CDP 浏览器中找到对应站点的标签页并拼出 cookie 头。
func ExtractCookie(ctx context.Context, c *Client, spec ChannelSpec) (string, error) {
	targets, err := c.Targets(ctx)
	if err != nil {
		return "", err
	}
	var target *Target
	for i := range targets {
		if targets[i].Type == "page" && strings.Contains(targets[i].URL, spec.Site) && targets[i].WebSocketDebuggerURL != "" {
			target = &targets[i]
			break
		}
	}
	if target == nil {
		return "", fmt.Errorf("CDP 浏览器里没有打开 %s 的页面，请先在远程桌面里打开并登录", spec.Site)
	}
	cookies, err := c.Cookies(ctx, *target)
	if err != nil {
		return "", err
	}
	var parts []string
	for _, ck := range cookies {
		if spec.CookieMatch(ck) && ck.Value != "" {
			parts = append(parts, ck.Name+"="+ck.Value)
		}
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("没有找到 %s 的登录 cookie，请确认已在 CDP 浏览器中登录", spec.Name)
	}
	return strings.Join(parts, "; "), nil
}
