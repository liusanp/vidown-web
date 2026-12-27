package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"vidown-web/internal/provider"
)

type job struct {
	id       string
	created  time.Time
	mu       sync.Mutex
	status   string // queued | running | done | failed
	errMsg   string
	filePath string
	filename string
	size     int64
}

type jobView struct {
	ID          string    `json:"id"`
	Status      string    `json:"status"`
	Error       string    `json:"error,omitempty"`
	Filename    string    `json:"filename,omitempty"`
	Size        int64     `json:"size,omitempty"`
	DownloadURL string    `json:"download_url,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

func (j *job) setStatus(s string) {
	j.mu.Lock()
	j.status = s
	j.mu.Unlock()
}

func (j *job) fail(msg string) {
	j.mu.Lock()
	j.status = "failed"
	j.errMsg = msg
	j.mu.Unlock()
}

func (j *job) done(path, name string, size int64) {
	j.mu.Lock()
	j.status = "done"
	j.filePath = path
	j.filename = name
	j.size = size
	j.mu.Unlock()
}

func (j *job) view() jobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	return jobView{ID: j.id, Status: j.status, Error: j.errMsg, Filename: j.filename, Size: j.size, CreatedAt: j.created}
}

func (j *job) file() (path, name string, ok bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status != "done" || j.filePath == "" {
		return "", "", false
	}
	return j.filePath, j.filename, true
}

type jobStore struct {
	mu   sync.Mutex
	jobs map[string]*job
	sem  chan struct{}
	dir  string
}

func newJobStore(dir string) *jobStore {
	return &jobStore{jobs: map[string]*job{}, sem: make(chan struct{}, 2), dir: dir}
}

func (js *jobStore) get(id string) *job {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.jobs[id]
}

func (js *jobStore) start(p provider.Provider, res *provider.Result, f provider.Format) *job {
	j := &job{id: newID(12), created: time.Now(), status: "queued"}
	js.mu.Lock()
	js.jobs[j.id] = j
	js.mu.Unlock()
	go func() {
		js.sem <- struct{}{}
		defer func() { <-js.sem }()
		j.setStatus("running")
		outDir := filepath.Join(js.dir, j.id)
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			j.fail(err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		path, err := p.Download(ctx, res, f, filepath.Join(outDir, "video"))
		if err != nil {
			j.fail(err.Error())
			return
		}
		st, err := os.Stat(path)
		if err != nil {
			j.fail("下载的文件不存在")
			return
		}
		j.done(path, safeFilename(res.Title)+strings.ToLower(filepath.Ext(path)), st.Size())
	}()
	return j
}

func (js *jobStore) cleanup(before time.Time) {
	js.mu.Lock()
	defer js.mu.Unlock()
	for id, j := range js.jobs {
		if j.created.Before(before) {
			_ = os.RemoveAll(filepath.Join(js.dir, id))
			delete(js.jobs, id)
		}
	}
}

func safeFilename(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' || r < 0x20:
			continue
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if rs := []rune(out); len(rs) > 60 {
		out = string(rs[:60])
	}
	if out == "" {
		return "video"
	}
	return out
}
