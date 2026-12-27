# videoDownload

视频解析下载服务，为 photosWall 小程序的「效率工具 → 视频下载」提供后端能力。

- 独立 HTTP 服务，由 photosWall 后端 /api/v1/video/* 转发调用
- 按粘贴的链接选择解析器（Provider）：视频号 / B站 / 抖音 …
