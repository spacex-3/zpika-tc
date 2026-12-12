# ZPika 临时媒体

面向 new-api 客户的临时图片、视频和音频上传服务。客户使用任意可用的个人 API Key 登录，文件写入 Cloudflare R2，并在配置的保存期后自动删除。

安全边界：客户 API Key 只在登录请求内存中短暂存在，由服务端携带该 Key 实时请求 new-api 的 `GET /v1/models` 验证可用性；服务不持久化、回显或记录客户 Key。服务不需要 new-api 管理员令牌，R2 凭据只通过 Docker secrets 注入。

主要配置见 `compose.example.yml`。`RETENTION_HOURS` 默认为 24，`MAX_UPLOAD_MIB` 最大为 95，以适配 Cloudflare 常见代理上传限制。
