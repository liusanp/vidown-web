// vidown-web：视频解析下载服务（首页 + /admin 管理后台）。
package main

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"vidown-web/internal/server"
	"vidown-web/internal/store"
)

func main() {
	addr := envOr("VIDOWN_ADDR", ":8090")
	dataDir := envOr("VIDOWN_DATA_DIR", "./data")

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		log.Fatalf("创建数据目录失败: %v", err)
	}
	st, err := store.Open(filepath.Join(dataDir, "settings.json"))
	if err != nil {
		log.Fatalf("读取配置失败: %v", err)
	}
	srv, err := server.New(st, dataDir)
	if err != nil {
		log.Fatalf("初始化服务失败: %v", err)
	}
	log.Printf("vidown-web listening on %s (data: %s)", addr, dataDir)
	if err := (&http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}).ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
