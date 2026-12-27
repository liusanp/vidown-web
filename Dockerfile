# vidown-web：Go 后端 + 内嵌网页/管理后台，运行镜像带 yt-dlp 与 ffmpeg。
# 构建：docker build -t vidown-web:latest .

FROM golang:1.27-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/vidown-web .

FROM alpine:3.19
RUN apk add --no-cache ca-certificates tzdata ffmpeg python3

# yt-dlp 官方 zipapp（纯 Python 版，需要 python3）；不用 yt-dlp_musllinux：
# 那个 PyInstaller 单文件二进制依赖新版 musl 的 pwritev2，alpine 3.19 跑不起来（exit 255）。
# zipapp 支持 `yt-dlp -U` 自更新（管理后台「更新 yt-dlp」）。
ARG YTDLP_VERSION=2026.12.12
ADD https://github.com/yt-dlp/yt-dlp/releases/download/${YTDLP_VERSION}/yt-dlp /usr/local/bin/yt-dlp
RUN chmod +x /usr/local/bin/yt-dlp

ENV TZ=Asia/Shanghai \
    VIDOWN_ADDR=:8080 \
    VIDOWN_DATA_DIR=/app/data

WORKDIR /app
COPY --from=builder /out/vidown-web /app/vidown-web

VOLUME ["/app/data"]
EXPOSE 8080

ENTRYPOINT ["/app/vidown-web"]
