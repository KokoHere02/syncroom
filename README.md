# 同幕 Syncroom 后端

同幕 Syncroom 的后端服务，为在线同步观影与实时互动平台提供 HTTP API、WebSocket 实时房间、媒体鉴权和业务数据持久化。

前端仓库：[KokoHere02/syncroom-web](https://github.com/KokoHere02/syncroom-web)

## 功能

- 账号认证：注册、登录、邮箱/手机号验证、找回密码、设备管理、账号注销
- 片库与媒体：公开/私有片库、视频上传、版本管理、COS 签名直读
- 房间服务：建房、邀请、成员管理、房主转让、房间归档
- 同步播放：播放控制、进度同步、晚加入、断线重连、状态恢复
- 协作互动：文字聊天、时间点提问、画面批注、私人笔记与分享
- 音视频：基于 LiveKit 的语音、摄像头、屏幕共享及发言权限
- P2P 播放：本地视频分享的 WebRTC 信令与 TURN 配置
- 内容运营：多播放源解析、目录同步、学习资源接入、管理后台与审计

## 技术栈

- Go 1.24、chi、Gorilla WebSocket
- MySQL 8、sqlc
- argon2id、SCS
- 腾讯云 COS、LiveKit、ffprobe
- log/slog、Docker

## 环境要求

- Go 1.24+
- MySQL 8.0+
- FFmpeg（提供 `ffprobe`，用于媒体探测）
- Docker Engine 与 Docker Compose v2（容器部署时需要）
- 现代浏览器（前端使用时需支持 WebRTC、Service Worker、MSE）

## 配置

将 `.env.example` 复制为 `.env`，填写以下配置：

| 配置项                                                                                | 说明                                                                  | 必需                     |
| ------------------------------------------------------------------------------------- | --------------------------------------------------------------------- | ------------------------ |
| `SYNCROOM_ADDR`                                                                       | 服务监听地址，默认 `127.0.0.1:8083`                                   | 否                       |
| `DB_HOST` / `DB_PORT` / `DB_NAME`                                                     | MySQL 连接信息                                                        | 是                       |
| `DB_USER` / `DB_PASSWORD`                                                             | MySQL 账号                                                            | 是                       |
| `PUBLIC_ORIGIN`                                                                       | 站点根地址，生产环境使用 HTTPS                                        | 是                       |
| `ROOM_INVITE_KEY`                                                                     | 房间邀请签名密钥，32 字节 Base64，可用 `openssl rand -base64 32` 生成 | 是                       |
| `SESSION_COOKIE_SECURE`                                                               | HTTPS 环境设为 `true`，本地 HTTP 调试设为 `false`                     | 是                       |
| `COS_BUCKET` / `COS_REGION` / `COS_SECRET_ID` / `COS_SECRET_KEY` / `COS_MEDIA_ORIGIN` | 腾讯云 COS 配置                                                       | 使用媒体上传与播放时必需 |
| `MEDIA_FFPROBE`                                                                       | `ffprobe` 可执行文件路径                                              | 本地运行为 `ffprobe`     |
| `MEDIA_MAX_BYTES`                                                                     | 单个媒体大小上限，默认 20 GB                                          | 否                       |

可选服务按需配置：

- 邮件：`SMTP_HOST`、`SMTP_PORT`、`SMTP_SECURITY`、`SMTP_USERNAME`、`SMTP_PASSWORD`、`SMTP_FROM`
- 手机号验证：`ALIBABA_CLOUD_ACCESS_KEY_ID`、`ALIBABA_CLOUD_ACCESS_KEY_SECRET`、`ALIYUN_PNVS_*`
- 音视频与屏幕共享：`LIVEKIT_URL`、`LIVEKIT_INTERNAL_URL`、`LIVEKIT_API_KEY`、`LIVEKIT_API_SECRET`
- P2P 穿透：`P2P_STUN_URL`、`P2P_TURN_URL`、`P2P_TURN_SECRET`
- 外部片源与目录：`TMDB_ACCESS_TOKEN`、`PLAYBACK_CMS_*`、`YAOHU_API_KEY`、`LEARNING_*`、`BILIBILI_*`

## 运行

```bash
go mod download
go run ./cmd/server
```

服务默认监听 `http://127.0.0.1:8083`，健康检查接口为 `/api/v1/health`。

## 构建与测试

```bash
go build -o syncroom ./cmd/server
go test ./...
```

## 部署

仓库提供 `Dockerfile`，镜像内置 `ffprobe`，默认监听 `8083` 端口，健康检查为 `/api/v1/health`。运行时需要通过环境变量或 `.env` 传入上方配置。

生产环境由 Nginx 提供 HTTPS，并将 `/api`、`/ws` 反向代理到后端；WebSocket 代理需保留 `Upgrade` 和 `Connection` 请求头。

## 相关文档

前端仓库：[https://github.com/KokoHere02/syncroom-web](https://github.com/KokoHere02/syncroom-web)
