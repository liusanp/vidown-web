# vidown-web：Go 后端 + 内嵌网页/管理后台，运行镜像带 yt-dlp 与 ffmpeg。
# 构建：docker build -t vidown-web:latest .

FROM golang:1.27-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/vidown-web .

FROM alpine:3.19
RUN apk add --no-cache ca-certificates tzdata ffmpeg

# yt-dlp 官方独立二进制（musl 版，适配 alpine）；固定版本，重建镜像时升级。
# 镜像里也可以直接跑 `yt-dlp -U` 由管理后台触发更新（保留此 ARG 方便重建时钉版本）。
ARG YTDLP_VERSION=2026.12.12
ADD https://github.com/yt-dlp/yt-dlp/releases/download/${YTDLP_VERSION}/yt-dlp_musllinux /usr/local/bin/yt-dlp
RUN chmod +x /usr/local/bin/yt-dlp

ENV TZ=Asia/Shanghai \
    VIDOWN_ADDR=:8080 \
    VIDOWN_DATA_DIR=/app/data

WORKDIR /app
COPY --from=builder /out/vidown-web /app/vidown-web

VOLUME ["/app/data"]
EXPOSE 8080

ENTRYPOINT ["/app/vidown-web"]
