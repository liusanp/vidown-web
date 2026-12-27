// Package store 把管理后台的配置持久化到 data/settings.json。
package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Channel struct {
	Cookie string `json:"cookie,omitempty"`
}

type APIKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Hash       string     `json:"hash"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

type Settings struct {
	CDPURL    string              `json:"cdp_url"`
	YtdlpPath string              `json:"ytdlp_path"`
	Channels  map[string]*Channel `json:"channels"`
	APIKeys   []APIKey            `json:"api_keys"`
}

type Store struct {
	mu   sync.RWMutex
	path string
	s    Settings
}

var ChannelIDs = []string{"wechat", "bilibili", "douyin", "xiaohongshu", "youtube", "tiktok", "weibo"}

func Open(path string) (*Store, error) {
	st := &Store{path: path}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &st.s); err != nil {
			return nil, err
		}
	}
	st.normalize()
	return st, nil
}

func (s *Store) normalize() {
	if s.s.Channels == nil {
		s.s.Channels = map[string]*Channel{}
	}
	for _, id := range ChannelIDs {
		if s.s.Channels[id] == nil {
			s.s.Channels[id] = &Channel{}
		}
	}
	if s.s.YtdlpPath == "" {
		s.s.YtdlpPath = "yt-dlp"
	}
}

// Update 在锁内修改配置并落盘。
func (s *Store) Update(fn func(*Settings) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := fn(&s.s); err != nil {
		return err
	}
	s.normalize()
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(s.s, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Snapshot 返回深拷贝，调用方可以随意读取。
func (s *Store) Snapshot() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := Settings{
		CDPURL:    s.s.CDPURL,
		YtdlpPath: s.s.YtdlpPath,
		Channels:  make(map[string]*Channel, len(s.s.Channels)),
		APIKeys:   append([]APIKey(nil), s.s.APIKeys...),
	}
	for k, v := range s.s.Channels {
		out.Channels[k] = &Channel{Cookie: v.Cookie}
	}
	return out
}
