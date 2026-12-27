# vidown-web

视频解析下载服务：网页首页 + 管理后台。支持按链接选择解析器：

| 平台 | 解析方式 | 备注 |
|---|---|---|
| 视频号 | 视频号 Cookie（腾讯元宝登录态）→ 元宝解析接口 → 视频号预览接口 | 匿名接口只给封面，必须配置 cookie |
| B站 | B站 web 接口（view + playurl）拿元数据/清晰度/直链，代理下载走 yt-dlp | 登录后清晰度更高；直链为 html5 渐进 mp4（匿名一般只有 720P/360P） |
| 抖音 | 分享页 `iesdouyin.com/share/video/<id>` 的 `_ROUTER_DATA`（无需登录） | 直链为 `aweme.snssdk.com/aweme/v1/play`（302 到 CDN，1080P/720P/540P），代理下载同用该直链 |
| 小红书 | 笔记页 HTML 的 `__INITIAL_STATE__`（无需登录，带 xsec_token 的分享链接） | 直链为 `sns-video-*.xhscdn.com` mp4（自动转 https）；xhs 图文笔记会提示无视频 |
| X (Twitter) | fxtwitter 公开 API `/status/<id>`（无需登录） | 直链为 `video.twimg.com` 的 mp4 多档（按分辨率 720P/480P/320P），代理下载同用该直链 |
| YouTube | yt-dlp（watch / shorts / youtu.be） | 现代 YouTube 只有 DASH 音视频分离流，解析列表**不含直链**（仅代理下载，服务器合并为 mp4）；登录 cookie 可选 |
| TikTok | yt-dlp（www.tiktok.com/@user/video/<id>、vm/vt 短链） | 解析出各档 mp4（h264/h265，含音轨）；TikTok CDN 需要挑战 cookie，直链浏览器打不开（403），故**不提供 direct_url**，仅代理下载（优先 h264 同高度，1080P 为 h265） |
| 微博 | yt-dlp（weibo.com/<uid>/<mblogid>、weibo.cn 等） | 解析出 mp4 各档（480P/720P/1080P，含音轨）；微博 CDN 要求 Referer 为 weibo.com，浏览器直链打不开（403），故**不提供 direct_url**，仅代理下载 |

## 页面

- `/` 首页：粘贴分享链接 → 解析 → 展示标题/封面/清晰度 → 选择清晰度下载。
- `/admin` 管理后台（管理员密码登录）：
  - 公用 CDP 地址（配置 / 测试连接）
  - 每个渠道的 cookie（手动粘贴 或 一键从 CDP 提取）
  - yt-dlp 版本查看与一键更新
  - API Key 创建 / 删除（给其它服务调用 API）

## 运行

```bash
cp .env.example .env   # 可选：设置端口 / 管理后台密码
docker compose up -d --build
```

- 首页：http://localhost:8090/
- 后台：http://localhost:8090/admin
- 管理员密码：`VIDOWN_ADMIN_PASSWORD` 环境变量；未设置时首次启动自动生成，见 `data/admin_password.txt` 或容器日志。
- 数据目录：容器 `/app/data`（`settings.json`、`secret.key`、`admin_password.txt`、下载临时文件），compose 里挂载 `vidown-data` 卷。

本地开发：

```bash
go run .          # 默认监听 :8090，数据目录 ./data
go test ./...
```

环境变量：

| 变量 | 默认值 | 说明 |
|---|---|---|
| `VIDOWN_ADDR` | `:8090` | 监听地址 |
| `VIDOWN_DATA_DIR` | `./data` | 数据目录 |
| `VIDOWN_ADMIN_PASSWORD` | 自动生成 | 管理后台密码 |

## 渠道 Cookie 与 CDP

每个渠道都可以在后台手动粘贴 cookie，或者点「从 CDP 提取」：

1. 后台配置 CDP 地址（远程 Chrome 的 DevTools 端口，如 `http://127.0.0.1:9222`），点「测试连接」确认。
2. 在 CDP 浏览器的远程桌面里打开对应网站并登录：
   - 视频号：`yuanbao.tencent.com`（微信扫码登录），提取 `hy_user`/`hy_token`/`hy_source`
   - B站：`bilibili.com`，提取 `*.bilibili.com` 的 cookie
   - 抖音：`douyin.com`，提取 `*.douyin.com` 的 cookie
3. 后台点「从 CDP 提取」→ 服务通过 CDP 的 `Network.getAllCookies` 读取并保存。

## API

网页接口（无需鉴权，供首页使用）：

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/parse` | 请求 `{"url":"<分享链接或整段文案>"}`，返回解析结果（含 `id` 与 `formats`）；每个 format 可能带 `direct_url`（平台 CDN 直链，约 2 小时有效，可直链下载或复制给下载器），没有 `direct_url` 的清晰度只能代理下载 |
| POST | `/api/download` | 请求 `{"id":"<解析 id>","format":"<清晰度 id>"}`，返回 `{"job_id":"..."}` |
| GET | `/api/jobs/{id}` | 任务状态：`queued / running / done / failed`，done 时带 `download_url` |
| GET | `/api/jobs/{id}/file` | 下载 MP4（`Content-Disposition: attachment`） |

给其它服务调用的接口（**需要 API Key**，在后台「API Key」创建，完整 key 只显示一次）：

- 请求头：`X-API-Key: vk_...` 或 `Authorization: Bearer vk_...`
- 路径与网页接口一一对应，前缀 `/api/v1`：`/api/v1/parse`、`/api/v1/download`、`/api/v1/jobs/{id}`、`/api/v1/jobs/{id}/file`

```bash
# 1. 解析
curl -sS -X POST http://localhost:8090/api/v1/parse \
  -H "X-API-Key: vk_xxx" -H 'Content-Type: application/json' \
  -d '{"url":"https://weixin.qq.com/sph/AHPinXnNV9"}'

# 2. 提交下载（format 用上一步返回的 formats[].id）
curl -sS -X POST http://localhost:8090/api/v1/download \
  -H "X-API-Key: vk_xxx" -H 'Content-Type: application/json' \
  -d '{"id":"<解析 id>","format":"h264"}'

# 3. 轮询任务；done 后 download_url 可直接下载
curl -sS http://localhost:8090/api/v1/jobs/<job_id> -H "X-API-Key: vk_xxx"
```

## 目录结构

```
main.go                      入口
internal/store/              配置持久化（data/settings.json）
internal/cdp/                CDP 客户端：/json/version、/json/list、Network.getAllCookies
internal/ytdlp/              yt-dlp 版本查询 / -U 自更新
internal/provider/           解析器接口 + 注册表
  provider.go                Provider 接口、ExtractURL、Registry
  wechat.go                  视频号（元宝 token → get_feed_info → 明文 mp4）
  bilibili.go                B站（view + playurl，直链 + yt-dlp 代理下载）
  douyin.go                  抖音（分享页 _ROUTER_DATA → play 直链）
  xiaohongshu.go             小红书（__INITIAL_STATE__ → 视频直链）
  x.go                       X/Twitter（fxtwitter API → video.twimg.com 直链）
  ytdlp.go                   yt-dlp 通用封装（解析 + 下载）
internal/server/             HTTP 路由、任务队列、管理后台接口、内嵌网页
  web/index.html             首页（内嵌）
  web/admin.html             管理后台（内嵌）
Dockerfile / compose.yaml    镜像（Go + yt-dlp + ffmpeg）与编排
```

## 说明

- 解析结果缓存在内存（1 小时），下载任务文件保留 2 小时，由后台定时清理（每 10 分钟）。
- 同时最多 2 个下载任务并行。
- yt-dlp 下载：`bestvideo[vcodec^=avc1][height<=H]+bestaudio/bestvideo[height<=H]+bestaudio/best[height<=H]/best`，用 ffmpeg 合并为 mp4。
- 视频号 MP4 地址带时效 token，解析后请尽快下载；过期重新解析即可。
- 元宝解析接口非官方公开 API，登录态失效时后台重新「从 CDP 提取」或在远程桌面重新扫码登录。
