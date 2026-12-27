package provider

import "testing"

func TestExtractURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://weixin.qq.com/sph/AHPinXnNV9", "https://weixin.qq.com/sph/AHPinXnNV9"},
		{"【标题】 https://v.douyin.com/abc123/ 复制此链接", "https://v.douyin.com/abc123/"},
		{"weixin.qq.com/sph/abc", "https://weixin.qq.com/sph/abc"},
		{"没有链接", ""},
	}
	for _, c := range cases {
		if got := ExtractURL(c.in); got != c.want {
			t.Errorf("ExtractURL(%q)=%q want %q", c.in, got, c.want)
		}
	}
}

func TestMatch(t *testing.T) {
	r := NewRegistry(&Deps{})
	for _, tc := range []struct{ url, name string }{
		{"https://weixin.qq.com/sph/AHPinXnNV9", "wechat"},
		{"https://channels.weixin.qq.com/finder-preview/pages/sph?id=AHPinXnNV9", "wechat"},
		{"https://www.bilibili.com/video/BV1GJ411x7h7", "bilibili"},
		{"https://b23.tv/abc", "bilibili"},
		{"https://v.douyin.com/iRNBho6u/", "douyin"},
		{"https://www.xiaohongshu.com/discovery/item/6b0f7f6c00000000260049fc", "xiaohongshu"},
		{"http://xhslink.com/a/abc", "xiaohongshu"},
		{"https://x.com/sixugc/status/2137029661460935152?s=20", "x"},
		{"https://twitter.com/foo/status/1234567890", "x"},
		{"https://www.youtube.com/watch?v=dbZIjqn0q38", "youtube"},
		{"https://www.youtube.com/shorts/rPnRRQxXnCI", "youtube"},
		{"https://youtu.be/dbZIjqn0q38", "youtube"},
		{"https://www.tiktok.com/@ishowspeed/video/7720669020256554254?is_from_webapp=1&sender_device=pc", "tiktok"},
		{"https://vm.tiktok.com/ZMabcdef/", "tiktok"},
		{"https://weibo.com/1974754790/RxTMPAAYy", "weibo"},
		{"https://m.weibo.cn/status/5380792718721946", "weibo"},
	} {
		p, ok := r.Find(tc.url)
		if !ok || p.Name() != tc.name {
			t.Errorf("Find(%q) = %v, %v; want %s", tc.url, p, ok, tc.name)
		}
	}
	if _, ok := r.Find("https://example.com/x"); ok {
		t.Error("example.com should not match any provider")
	}
}
