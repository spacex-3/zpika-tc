# ZPika 临时媒体

面向 new-api 客户的临时图片、视频和音频上传服务。客户使用任意可用的个人 API Key 登录，文件写入 Cloudflare R2，并在配置的保存期后自动删除。

安全边界：客户 API Key 只在登录请求内存中短暂存在，由服务端携带该 Key 实时请求 new-api 的 `GET /v1/models` 验证可用性；服务不持久化、回显或记录客户 Key。服务不需要 new-api 管理员令牌，R2 凭据和归属签名密钥通过 Docker secrets 注入。

主要配置见 `compose.example.yml`。`RETENTION_HOURS` 默认为 24，`MAX_UPLOAD_MIB` 最大为 95，以适配 Cloudflare 常见代理上传限制。

## 运行

使用 compose.example.yml，独立部署单实例，代理到 8080 并保留 Host。所有请求须使用 HTTPS。仅在代理验证并覆盖客户端 IP 头时启用 TRUST_CLOUDFLARE。凭据文件需对容器 UID 10001 可读。OWNER_SECRET_FILE 使用至少 32 字节的随机值，部署间保持不变。轮换会导致旧文件不再可见，过期清理仍生效。

管理员可在 Compose 里设置 MAX_FILES_PER_KEY（默认 30）、MAX_MB_PER_KEY（默认 150，每 MB 为 1000000 字节）、RETENTION_HOURS（默认 24）。修改后重新创建图床服务。已有文件保留原到期时间，超限由下一次上传触发。文件归属用 HMAC-SHA256 生成，R2 仅扫描 tc/v2/ 下符合格式的对象。每 15 分钟和启动时清理过期文件。网页会话默认 4 小时，重启需重新登录。每个 Key 每小时最多上传 60 个文件。仅检查文件头和格式，未进行病毒扫描。

## 客户端

登录后可复制完整示例。请求 /v1/files，使用 Authorization: Bearer <个人 API Key>，每次请求验证。POST multipart/form-data 可带 1 至 10 个同名 file 字段，合计不超过 95 MiB 和当前 Key 容量上限。上传成功返回 items 与 removed。GET 返回 items、used_bytes 与 limits。DELETE 使用 JSON 对象的 key 字段指定对象路径。文件链接公开，超限会先删除最早上传的文件，请勿作为长期存储。

认证及上传控制参考 OWASP Authentication、Session Management、CSRF Prevention、File Upload Cheat Sheets。运行 go test -race ./... 与 go vet ./...。
