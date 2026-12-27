package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"vidown-web/internal/cdp"
	"vidown-web/internal/store"
	"vidown-web/internal/ytdlp"
)

const adminCookieName = "vidown_admin"

func loadOrCreateSecret(path string) ([]byte, error) {
	if raw, err := os.ReadFile(path); err == nil {
		if b, err := hex.DecodeString(strings.TrimSpace(string(raw))); err == nil && len(b) >= 16 {
			return b, nil
		}
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(b)), 0o600); err != nil {
		return nil, err
	}
	return b, nil
}

func loadAdminPassword(dataDir string) (string, error) {
	if pw := strings.TrimSpace(os.Getenv("VIDOWN_ADMIN_PASSWORD")); pw != "" {
		return pw, nil
	}
	path := filepath.Join(dataDir, "admin_password.txt")
	if raw, err := os.ReadFile(path); err == nil {
		if pw := strings.TrimSpace(string(raw)); pw != "" {
			return pw, nil
		}
	}
	const chars = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = chars[int(b[i])%len(chars)]
	}
	pw := string(b)
	if err := os.WriteFile(path, []byte(pw+"\n"), 0o600); err != nil {
		return "", err
	}
	log.Printf("已生成管理后台密码，保存在 %s（也可用环境变量 VIDOWN_ADMIN_PASSWORD 指定）", path)
	return pw, nil
}

func (s *Server) signSession(exp int64) string {
	payload := strconv.FormatInt(exp, 10)
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(payload))
	return payload + "." + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) validSession(tok string) bool {
	parts := strings.SplitN(tok, ".", 2)
	if len(parts) != 2 {
		return false
	}
	exp, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(parts[0]))
	return hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(parts[1]))
}

func (s *Server) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ck, err := r.Cookie(adminCookieName)
		if err != nil || !s.validSession(ck.Value) {
			writeErr(w, http.StatusUnauthorized, "未登录")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Password), []byte(s.adminPass)) != 1 {
		writeErr(w, http.StatusUnauthorized, "密码错误")
		return
	}
	exp := time.Now().Add(7 * 24 * time.Hour).Unix()
	http.SetCookie(w, &http.Cookie{
		Name:     adminCookieName,
		Value:    s.signSession(exp),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   7 * 24 * 3600,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: adminCookieName, Value: "", Path: "/", HttpOnly: true, MaxAge: -1})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	snap := s.st.Snapshot()
	type chView struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		CookieSet bool   `json:"cookie_set"`
		CookieLen int    `json:"cookie_len"`
	}
	out := struct {
		CDPURL    string   `json:"cdp_url"`
		YtdlpPath string   `json:"ytdlp_path"`
		Channels  []chView `json:"channels"`
	}{CDPURL: snap.CDPURL, YtdlpPath: snap.YtdlpPath}
	for _, spec := range cdp.Channels {
		v := chView{ID: spec.ID, Name: spec.Name}
		if c := snap.Channels[spec.ID]; c != nil && strings.TrimSpace(c.Cookie) != "" {
			v.CookieSet = true
			v.CookieLen = len(strings.TrimSpace(c.Cookie))
		}
		out.Channels = append(out.Channels, v)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CDPURL    *string `json:"cdp_url"`
		YtdlpPath *string `json:"ytdlp_path"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	err := s.st.Update(func(st *store.Settings) error {
		if req.CDPURL != nil {
			st.CDPURL = strings.TrimSpace(*req.CDPURL)
		}
		if req.YtdlpPath != nil {
			if p := strings.TrimSpace(*req.YtdlpPath); p != "" {
				st.YtdlpPath = p
			}
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "保存失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCDPTest(w http.ResponseWriter, r *http.Request) {
	snap := s.st.Snapshot()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	v, err := cdp.New(snap.CDPURL).Version(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "browser": v.Browser, "user_agent": v.UA})
}

func (s *Server) handlePutChannel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := cdp.ChannelByID(id); !ok {
		writeErr(w, http.StatusNotFound, "未知渠道")
		return
	}
	var req struct {
		Cookie string `json:"cookie"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	cookie := strings.TrimSpace(req.Cookie)
	if err := s.st.Update(func(st *store.Settings) error {
		if st.Channels[id] == nil {
			st.Channels[id] = &store.Channel{}
		}
		st.Channels[id].Cookie = cookie
		return nil
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cookie_len": len(cookie)})
}

func (s *Server) handleExtractChannel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	spec, ok := cdp.ChannelByID(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "未知渠道")
		return
	}
	snap := s.st.Snapshot()
	if strings.TrimSpace(snap.CDPURL) == "" {
		writeErr(w, http.StatusBadRequest, "请先配置 CDP 地址")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	cookie, err := cdp.ExtractCookie(ctx, cdp.New(snap.CDPURL), spec)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.st.Update(func(st *store.Settings) error {
		if st.Channels[id] == nil {
			st.Channels[id] = &store.Channel{}
		}
		st.Channels[id].Cookie = cookie
		return nil
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cookie_len": len(cookie)})
}

func (s *Server) handleYtdlpGet(w http.ResponseWriter, r *http.Request) {
	path := s.st.Snapshot().YtdlpPath
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	ver, err := ytdlp.Version(ctx, path)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "path": path, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": path, "version": ver})
}

func (s *Server) handleYtdlpUpdate(w http.ResponseWriter, r *http.Request) {
	path := s.st.Snapshot().YtdlpPath
	ctx, cancel := context.WithTimeout(r.Context(), 200*time.Second)
	defer cancel()
	before, _ := ytdlp.Version(ctx, path)
	out, err := ytdlp.Update(ctx, path)
	after, _ := ytdlp.Version(ctx, path)
	res := map[string]any{"ok": err == nil, "before": before, "after": after, "output": out}
	if err != nil {
		res["error"] = err.Error()
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAPIKeyList(w http.ResponseWriter, r *http.Request) {
	snap := s.st.Snapshot()
	type view struct {
		ID         string     `json:"id"`
		Name       string     `json:"name"`
		Prefix     string     `json:"prefix"`
		CreatedAt  time.Time  `json:"created_at"`
		LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	}
	out := make([]view, 0, len(snap.APIKeys))
	for _, k := range snap.APIKeys {
		out = append(out, view{ID: k.ID, Name: k.Name, Prefix: k.Prefix, CreatedAt: k.CreatedAt, LastUsedAt: k.LastUsedAt})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAPIKeyCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeErr(w, http.StatusBadRequest, "请填写名称")
		return
	}
	if rs := []rune(name); len(rs) > 40 {
		name = string(rs[:40])
	}
	raw := "vk_" + randomHex(24)
	sum := sha256.Sum256([]byte(raw))
	k := store.APIKey{
		ID:        newID(8),
		Name:      name,
		Prefix:    raw[:11],
		Hash:      hex.EncodeToString(sum[:]),
		CreatedAt: time.Now(),
	}
	if err := s.st.Update(func(st *store.Settings) error {
		st.APIKeys = append(st.APIKeys, k)
		return nil
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": k.ID, "name": k.Name, "prefix": k.Prefix, "key": raw, "created_at": k.CreatedAt,
	})
}

func (s *Server) handleAPIKeyDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.st.Update(func(st *store.Settings) error {
		out := st.APIKeys[:0]
		for _, k := range st.APIKeys {
			if k.ID != id {
				out = append(out, k)
			}
		}
		st.APIKeys = out
		return nil
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) requireAPIKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimSpace(r.Header.Get("X-API-Key"))
		if key == "" {
			if a := r.Header.Get("Authorization"); strings.HasPrefix(a, "Bearer ") {
				key = strings.TrimSpace(strings.TrimPrefix(a, "Bearer "))
			}
		}
		if key == "" {
			writeErr(w, http.StatusUnauthorized, "缺少 API Key：请用 X-API-Key 或 Authorization: Bearer")
			return
		}
		sum := sha256.Sum256([]byte(key))
		h := hex.EncodeToString(sum[:])
		snap := s.st.Snapshot()
		matchedID := ""
		for i := range snap.APIKeys {
			if subtle.ConstantTimeCompare([]byte(h), []byte(snap.APIKeys[i].Hash)) == 1 {
				matchedID = snap.APIKeys[i].ID
				last := snap.APIKeys[i].LastUsedAt
				if last == nil || time.Since(*last) > 5*time.Minute {
					_ = s.st.Update(func(st *store.Settings) error {
						for j := range st.APIKeys {
							if st.APIKeys[j].ID == matchedID {
								now := time.Now()
								st.APIKeys[j].LastUsedAt = &now
							}
						}
						return nil
					})
				}
				break
			}
		}
		if matchedID == "" {
			writeErr(w, http.StatusUnauthorized, "API Key 无效")
			return
		}
		next.ServeHTTP(w, r)
	})
}
