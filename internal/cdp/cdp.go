// Package cdp 通过 Chrome DevTools Protocol 读取共享浏览器里的登录 cookie。
package cdp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type Client struct {
	BaseURL string
	HTTP    *http.Client
}

type VersionInfo struct {
	Browser string `json:"Browser"`
	UA      string `json:"User-Agent"`
}

type Target struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	Title                string `json:"title"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

type Cookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
	Path   string `json:"path"`
}

func New(baseURL string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		HTTP:    &http.Client{Timeout: 8 * time.Second},
	}
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	if c.BaseURL == "" {
		return fmt.Errorf("未配置 CDP 地址")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("连接 CDP 失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("CDP 返回 HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(body, out)
}

func (c *Client) Version(ctx context.Context) (*VersionInfo, error) {
	var v VersionInfo
	if err := c.get(ctx, "/json/version", &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func (c *Client) Targets(ctx context.Context) ([]Target, error) {
	var targets []Target
	if err := c.get(ctx, "/json/list", &targets); err != nil {
		return nil, err
	}
	return targets, nil
}

// Cookies 读取某个 page target 的全部 cookie（Network.getAllCookies）。
func (c *Client) Cookies(ctx context.Context, target Target) ([]Cookie, error) {
	if target.WebSocketDebuggerURL == "" {
		return nil, fmt.Errorf("CDP 标签页缺少 WebSocket 地址")
	}
	d := websocket.Dialer{HandshakeTimeout: 8 * time.Second}
	conn, resp, err := d.DialContext(ctx, target.WebSocketDebuggerURL, nil)
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("连接 CDP 标签页失败: HTTP %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("连接 CDP 标签页失败: %w", err)
	}
	defer conn.Close()

	deadline := time.Now().Add(10 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetReadDeadline(deadline)
	if err := conn.WriteJSON(map[string]any{"id": 1, "method": "Network.getAllCookies"}); err != nil {
		return nil, err
	}
	for {
		var msg struct {
			ID     int `json:"id"`
			Result struct {
				Cookies []Cookie `json:"cookies"`
			} `json:"result"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := conn.ReadJSON(&msg); err != nil {
			return nil, fmt.Errorf("读取 CDP 响应失败: %w", err)
		}
		if msg.ID != 1 {
			continue
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("CDP 错误: %s", msg.Error.Message)
		}
		return msg.Result.Cookies, nil
	}
}
