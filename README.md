# ZPika 临时媒体

面向 new-api 客户的临时图片、视频和音频上传服务。客户使用任意可用的个人 API Key 登录，文件写入 Cloudflare R2，并在配置的保存期后自动删除。

安全边界：客户 API Key 只在验证请求内存中短暂存在，由服务端携带该 Key 实时请求 new-api 的 `GET /v1/models` 验证可用性；服务不持久化、回显或记录客户 Key。服务不需要 new-api 管理员令牌，R2 凭据和归属签名密钥通过 Docker secrets 注入。

主要配置见 `compose.example.yml`。`RETENTION_HOURS` 默认为 24，`MAX_UPLOAD_MIB` 最大为 95，以适配 Cloudflare 常见代理上传限制。

## 运行

使用 compose.example.yml，独立部署单实例，代理到 8080 并保留 Host。所有请求须使用 HTTPS。仅在代理验证并覆盖客户端 IP 头时启用 TRUST_CLOUDFLARE。凭据文件需对容器 UID 10001 可读。OWNER_SECRET_FILE 使用至少 32 字节的随机值，部署间保持不变。轮换会导致旧文件不再可见，过期清理仍生效。

图床通过 LOOKUP_DSN_FILE 连接 PostgreSQL，只需调用 tc_private.account_for(bytea) 查询函数。输入为规范化 Key 的 SHA-256，返回未删除令牌所属账号的 bigint ID，找不到时返回 NULL。仅授予专用登录角色连接、私有命名空间使用和该函数执行权限。函数以独立非登录角色执行，固定安全搜索路径，无动态 SQL，仅按需读取令牌的归属、删除标记和 Key。撤销 PUBLIC 对函数的执行权限。查询失败会拒绝新登录和 API 调用。不要在仓库或镜像中放入任何真实连接配置。

部署前创建仅 UID 10001 可读写的 bindings 目录并持久化，里面只保存 Key 和账号的 HMAC 标识映射。启动时从 R2 重建用量，升级前的文件在对应 Key 首次验证后计入账号额度。仅允许单实例管理图床目录。

管理员可在 Compose 里设置 MAX_FILES_PER_ACCOUNT（默认 30）、MAX_MB_PER_ACCOUNT（默认 150，每 MB 为 1000000 字节）、RETENTION_HOURS（默认 24）。修改后重新创建图床服务。已有文件保留原到期时间，超限由下一次上传触发。文件归属用 HMAC-SHA256 生成，R2 仅扫描 tc/v2/ 下符合格式的对象。每 15 分钟和启动时清理过期文件。网页会话默认 4 小时，重启需重新登录。同一账号所有 Key 每小时合计最多上传 60 个文件。MAX_SITE_MB 默认为 5000，写入前按整批大小预留，空间不足时返回 507。仅检查文件头和格式，未进行病毒扫描。

## 客户端

登录后可复制完整示例。请求 /v1/files，使用 Authorization: Bearer <个人 API Key>，每次请求验证。POST multipart/form-data 可带 1 至 10 个同名 file 字段，合计不超过 95 MiB 和账号容量上限。上传成功返回 items 与 removed。GET 返回当前 Key 的 items、账号合计 used_files 和 used_bytes，以及 limits。DELETE 使用 JSON 对象的 key 字段指定对象路径。文件链接公开，账号超限会自动删除该账号所有 Key 中最早上传的文件，请勿作为长期存储。

认证及上传控制参考 OWASP Authentication、Session Management、CSRF Prevention、File Upload Cheat Sheets。运行 go test -race ./... 与 go vet ./...。

## 管理统计

管理员查看报表时，图床仅对报表中出现的客户 ID 调用 PostgreSQL 只读函数 `tc_private.usernames_for(bigint[])`，返回 `id bigint, username text`。仅查询未删除账号的当前登录名，不把用户名写入统计库。该函数沿用独立非登录角色、安全搜索路径和受限执行权限，登录角色无需直接读取用户表。缺少该函数或查询超时仍会显示原有统计。

设置 ADMIN_SECRET_FILE 并只读挂载独立随机口令文件后，访问 /admin。使用至少 32 个随机字节编码为十六进制，禁止使用客户 Key 或主站管理员令牌。未配置时不注册后台接口。管理会话与客户会话隔离，一小时后过期。

在 /var/lib/tc 的持久卷中，usage.db 保存用户 ID 与 Key 的 HMAC 标识映射、上传时间、大小、媒体类型及去重指纹。此库包含私有统计，不含文件内容、公开链接和原始 Key。媒体清理不会清除统计。启用前已删除的文件无法补录，存量文件会在对应 Key 再次验证时关联客户 ID。时间查询按北京时间左闭右开，单次跨度最多 91 天。现存量只按客户和类型筛选。

在独立可信环境运行 tools/r2_stats.py，读取环境变量 CLOUDFLARE_ACCOUNT_ID、CLOUDFLARE_API_TOKEN 和 AZ_PROXY_R2_BUCKET。仅在命令成功后将输出的汇总 JSON 原子替换到持久卷的 r2.json 中，确保容器用户有读取权限。Cloudflare 令牌不进入图床。缺少快照时仅展示图床用量及标准存储免费额度。统计按最近 30 个完整 UTC 日估算，与实际账期可能不同。

采集器需要读取桶清单和统计数据。R2_LABELS 可提供 JSON 映射，键为桶名 SHA-256 的前 12 位小写十六进制，值为不含敏感信息的业务简称。缺少别名时显示匿名标识。每个桶使用最近一次采样，桶间时间可能不同。趋势缺失日期不参与单桶平均值。

在采集机将同一份 JSON 通过标准输入交给 tools/r2_alert.py。R2_BARK_URL 使用独立环境变量注入 HTTPS 设备地址，R2_ALERT_STATE 指向私有可写的本地状态文件。当前存储、30 日平均日峰值、A 类和 B 类请求上穿 70%、85%、95% 时合并推送，回落后可再次触发。当前存储达到 9 GB 及恢复时另行提醒。发送失败保留状态，下次采集重试。

先验证同步，再启用 MAX_R2_ACCOUNT_MB=9000。默认 0 关闭账户保护。开启后，账户采样加上共享桶采样以来的图床新增文件和预留空间不得超过保护线。快照缺失、不完整或任一采样超过 3 小时会暂停上传并返回 507，有效新快照恢复后自动重算。其他业务在采样间隔内的变化无法实时获知。
