// Package server 组装 HTTP 路由：公开解析下载 / API Key 接口 / 管理后台。
package server

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"vidown-web/internal/provider"
	"vidown-web/internal/store"
)

//go:embed web/index.html web/admin.html
var webFiles embed.FS

type Server struct {
	st        *store.Store
	dataDir   string
	secret    []byte
	adminPass string
	reg       *provider.Registry
	jobs      *jobStore
	parses    sync.Map // id -> *cachedParse
}

type cachedParse struct {
	provider provider.Provider
	result   *provider.Result
	created  time.Time
}

func New(st *store.Store, dataDir string) (*Server, error) {
	s := &Server{st: st, dataDir: dataDir}
	if err := os.MkdirAll(filepath.Join(dataDir, "jobs"), 0o755); err != nil {
		return nil, err
	}
	secret, err := loadOrCreateSecret(filepath.Join(dataDir, "secret.key"))
	if err != nil {
		return nil, err
	}
	s.secret = secret
	pw, err := loadAdminPassword(dataDir)
	if err != nil {
		return nil, err
	}
	s.adminPass = pw
	s.jobs = newJobStore(filepath.Join(dataDir, "jobs"))
	deps := &provider.Deps{
		Client: &http.Client{},
		Cookie: func(ch string) string {
			snap := st.Snapshot()
			if c, ok := snap.Channels[ch]; ok && c != nil {
				return strings.TrimSpace(c.Cookie)
			}
			return ""
		},
		YtdlpPath: func() string { return st.Snapshot().YtdlpPath },
	}
	s.reg = provider.NewRegistry(deps)
	go s.cleanupLoop()
	return s, nil
}

func (s *Server) cleanupLoop() {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for range t.C {
		s.jobs.cleanup(time.Now().Add(-2 * time.Hour))
		cutoff := time.Now().Add(-1 * time.Hour)
		s.parses.Range(func(k, v any) bool {
			if cp, ok := v.(*cachedParse); ok && cp.created.Before(cutoff) {
				s.parses.Delete(k)
			}
			return true
		})
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.servePage("web/index.html"))
	mux.HandleFunc("GET /admin", s.servePage("web/admin.html"))
	mux.HandleFunc("GET /admin/", s.servePage("web/admin.html"))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	// 网页公开接口
	mux.HandleFunc("POST /api/parse", s.handleParse)
	mux.HandleFunc("POST /api/download", s.handleDownload)
	mux.HandleFunc("GET /api/jobs/{id}", s.handleJob)
	mux.HandleFunc("GET /api/jobs/{id}/file", s.handleJobFile)

	// 给其它服务调用的 API Key 接口
	mux.Handle("POST /api/v1/parse", s.requireAPIKey(http.HandlerFunc(s.handleParse)))
	mux.Handle("POST /api/v1/download", s.requireAPIKey(http.HandlerFunc(s.handleDownload)))
	mux.Handle("GET /api/v1/jobs/{id}", s.requireAPIKey(http.HandlerFunc(s.handleJob)))
	mux.Handle("GET /api/v1/jobs/{id}/file", s.requireAPIKey(http.HandlerFunc(s.handleJobFile)))

	// 管理后台
	mux.HandleFunc("POST /api/admin/login", s.handleLogin)
	mux.HandleFunc("POST /api/admin/logout", s.handleLogout)
	mux.Handle("GET /api/admin/settings", s.requireAdmin(http.HandlerFunc(s.handleGetSettings)))
	mux.Handle("PUT /api/admin/settings", s.requireAdmin(http.HandlerFunc(s.handlePutSettings)))
	mux.Handle("POST /api/admin/cdp/test", s.requireAdmin(http.HandlerFunc(s.handleCDPTest)))
	mux.Handle("PUT /api/admin/channels/{id}", s.requireAdmin(http.HandlerFunc(s.handlePutChannel)))
	mux.Handle("POST /api/admin/channels/{id}/extract", s.requireAdmin(http.HandlerFunc(s.handleExtractChannel)))
	mux.Handle("GET /api/admin/ytdlp", s.requireAdmin(http.HandlerFunc(s.handleYtdlpGet)))
	mux.Handle("POST /api/admin/ytdlp/update", s.requireAdmin(http.HandlerFunc(s.handleYtdlpUpdate)))
	mux.Handle("GET /api/admin/apikeys", s.requireAdmin(http.HandlerFunc(s.handleAPIKeyList)))
	mux.Handle("POST /api/admin/apikeys", s.requireAdmin(http.HandlerFunc(s.handleAPIKeyCreate)))
	mux.Handle("DELETE /api/admin/apikeys/{id}", s.requireAdmin(http.HandlerFunc(s.handleAPIKeyDelete)))
	return logMiddleware(mux)
}

func logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		log.Printf("%s %s %d %s", r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (s *Server) servePage(name string) http.HandlerFunc {
	data, err := webFiles.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	}
}

func (s *Server) handleParse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	raw := provider.ExtractURL(req.URL)
	if raw == "" {
		writeErr(w, http.StatusBadRequest, "请粘贴视频链接")
		return
	}
	p, ok := s.reg.Find(raw)
	if !ok {
		writeErr(w, http.StatusBadRequest, "暂不支持的链接（支持：视频号 / B站 / 抖音 / 小红书 / X / YouTube / TikTok / 微博）")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	res, err := p.Parse(ctx, raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	id := newID(12)
	s.parses.Store(id, &cachedParse{provider: p, result: res, created: time.Now()})
	writeJSON(w, http.StatusOK, struct {
		ID string `json:"id"`
		*provider.Result
	}{id, res})
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string `json:"id"`
		Format string `json:"format"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	v, ok := s.parses.Load(req.ID)
	if !ok {
		writeErr(w, http.StatusNotFound, "解析结果已过期，请重新解析")
		return
	}
	cp := v.(*cachedParse)
	var f *provider.Format
	for i := range cp.result.Formats {
		if cp.result.Formats[i].ID == req.Format {
			f = &cp.result.Formats[i]
			break
		}
	}
	if f == nil {
		writeErr(w, http.StatusBadRequest, "无效的清晰度")
		return
	}
	j := s.jobs.start(cp.provider, cp.result, *f)
	writeJSON(w, http.StatusOK, map[string]string{"job_id": j.id})
}

func (s *Server) handleJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	j := s.jobs.get(id)
	if j == nil {
		writeErr(w, http.StatusNotFound, "任务不存在或已过期")
		return
	}
	view := j.view()
	if view.Status == "done" {
		prefix := "/api/jobs/"
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			prefix = "/api/v1/jobs/"
		}
		view.DownloadURL = prefix + id + "/file"
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleJobFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	j := s.jobs.get(id)
	if j == nil {
		writeErr(w, http.StatusNotFound, "任务不存在或已过期")
		return
	}
	path, name, ok := j.file()
	if !ok {
		writeErr(w, http.StatusConflict, "文件尚未就绪")
		return
	}
	ext := strings.ToLower(filepath.Ext(path))
	ctype := "application/octet-stream"
	switch ext {
	case ".mp4":
		ctype = "video/mp4"
	case ".webm":
		ctype = "video/webm"
	case ".mkv":
		ctype = "video/x-matroska"
	case ".m4a":
		ctype = "audio/mp4"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", "attachment; filename=\"video"+ext+"\"; filename*=UTF-8''"+url.PathEscape(name))
	http.ServeFile(w, r, path)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func newID(n int) string { return randomHex(n) }
