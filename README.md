# EventGlide Backend

EventGlide Backend 是一个基于 Go 构建的校园活动管理系统后端，提供活动发布、报名、审批、消息通知、评论互动等功能。

## 项目介绍

该项目主要面向校园活动场景，支持：

- 活动发布与管理
- 活动报名与审批
- 点赞、收藏、评论互动
- 消息通知
- JWT 用户认证
- 文件上传
- Redis 缓存优化

项目采用MVC架构设计，便于维护与扩展。

---

## 技术栈

### Backend

- Go
- Gin
- GORM

### Database

- MySQL
- Redis

### Middleware & Tools

- JWT
- Zap Logger
- Docker

---

## 项目架构

项目采用经典分层架构：

```text
Client
   ↓
Handler（接口层）
   ↓
Service（业务层）
   ↓
Repo（数据访问层）
   ↓
MySQL / Redis
```

### 各层职责

- handler：处理 HTTP 请求与参数校验
- service：实现核心业务逻辑
- repo：数据库访问与持久化
- middleware：JWT、日志、中间件处理
- model：数据库模型定义
- pkg：公共工具包

---

## 项目结构

```text
.
├── api
│   ├── req
│   └── resp
├── internal
│   ├── handler
│   ├── middleware
│   ├── model
│   ├── repo
│   └── service
├── pkg
├── config
├── docs
└── main.go
```

---

## 核心功能

### 用户模块

- 用户登录注册
- JWT 鉴权
- 用户信息管理

### 活动模块

- 活动发布
- 活动报名
- 活动审批
- 活动搜索

### 帖子模块

- 帖子发布与管理
- 帖子可见性（公开 / 私密）
- 帖子搜索

### 社交互动模块

- 评论系统
- 点赞收藏
- 消息通知

### 系统优化

- Redis 缓存热点数据
- 分层架构降低耦合
- 异步处理提升性能

---

## Quick Start

### 环境要求

- Go 1.22+
- MySQL 8+
- Redis 7+

---

### 1. 克隆项目

```bash
git clone https://github.com/muxi-mini-project/2025-EventGlide-Backend.git
cd 2025-EventGlide-Backend
```

---

### 2. 安装依赖

```bash
go mod tidy
```

---

### 3. 配置

用 `install -m 600 config/conf-example.yaml config/conf.yaml` 创建本地配置文件 `config/conf.yaml`（已在 `.gitignore` 中忽略，不要直接修改示例文件），或通过 `EVENTGLIDE_LOCAL_CONF` 指定配置文件路径。

- `jwt.key` 必须至少 32 字节，且不能保留示例占位符。更换 JWT 密钥会使历史 token 失效，需单独安排。
- 新建/轮换 `piiKey`（或环境变量 `EG_PII_KEY`）应使用至少 32 字节随机密钥；已有非占位符短密钥仍可读取旧数据，启动时报警，不自动变更。已使用的公开占位符或缺失密钥仍拒绝启动。
- 显式设置 `EVENTGLIDE_LOCAL_CONF` 后，只读取所指文件，失败即退出。未指定时唯一默认路径为 `config/conf.yaml`。本地配置必须通过运行时卷挂载而非打入镜像。
- `auditor.region` 和 `auditor.apiKey` 必须填写真实值，缺失会导致启动失败。
- 生产环境通过非空 `EVENTGLIDE_NACOS_CONF` 读取 Nacos 配置；未设置或空字符串保持旧版语义（使用显式本地配置），纯空白字符串不合法。配置加载失败会直接退出，不会静默回退本地配置。Nacos 默认使用 HTTP，可在 DSN 中加 `scheme=https` 同时启用 HTTP 登录与 gRPC TLS，并显式校验证书。默认读取容器 CA bundle `/etc/ssl/certs/ca-certificates.crt`，私有 CA 可以通过 `EVENTGLIDE_NACOS_CA_FILE` 指定文件；该文件缺失会启动失败。Nacos 缓存只使用每次启动创建的私有临时目录，不读取旧快照。

示例（字段参考，实际写入 `config/conf.yaml`）：

```yaml
mysql:
  dsn: username:password@tcp(addr)/dbname?options
  maxIdleConns: 20 # max-idle-connections
  maxOpenConns: 100 # max-open-connections
  connMaxLifetime: 1h # 连接最长存活时间，需小于链路最小超时，建议取其 0.7 左右
  connMaxIdleTime: 10m # 空闲连接最长保留时间

redis:
  addr: addr

kafka:
  addr: addr

jwt:
  key: secret-key-for-jwt # 至少 32 字节随机密钥，不能使用示例值
  ttl: 259200 # time to live

imgbed:
  accessKey: your-access-key
  secretKey: your-secret-key
  bucket: bucket-name
  imgUrl:   # img-store-url

auditor:
  region: http://localhost:8080/api/v1 # 审核服务端地址（含 /remove/upload 之前的 base URL）
  hookUrl: http://localhost:8080/api/v1/auditor/webhook
  apiKey: apiKey # 必须替换为真实密钥
  webhookPath: /api/v1/auditor/webhook
  # 审核模式：slow 先审后发 / fast 先发后审；活动与帖子分别配置，缺省各按默认
  # （活动 slow、帖子 fast）。只写一个标量（effect: slow）时只作用于活动，帖子仍是先发后审。
  effect:
    activity: slow
    post: fast
  maxResubmit: 5 # 活动被驳回后允许重新送审的最大次数，<=0 时按 5 处理
```

---

### 4. 启动项目

```bash
go run .
```

服务默认运行于：

```text
http://localhost:8080
```

---

## Docker 部署

```bash
docker-compose up -d
```

### PII 历史密钥轮换（人工维护窗口）

现有短 PII key 不必为本次升级立即修改。在正式轮换前，备份数据库与旧密钥，停止所有写入这些字段的服务（包括后台任务）以及数据库 DDL；工具会在事务开始前检查所有受影响的表均为 InnoDB。新密钥请随机生成至少 32 字节，通过受保护的环境变量提供旧值 `EG_PII_KEY` 和新值 `EG_PII_NEW_KEY`，不要记录在命令行或日志中。使用隔离备份环境演练：

- `go run ./tools/migrate_pii -dsn '<测试 DSN>' -rotate -dry-run`：只读扫描并验证旧/新密钥能解密已有密文，不更新，可能加行锁。
- `go run ./tools/migrate_pii -dsn '<目标 DSN>' -rotate -apply`：整个迁移单一事务，任何解密或更新失败均中止。支持再次执行（已经由新密钥加密的内容跳过）。
- 成功后以相同参数再次 dry-run，确认所有表待迁移字段为零；再将 Nacos piiKey 改为完全相同的新值，并验证服务。若提交状态不确定，保持停写、验证数据库，不要直接切换密钥。后续若回滚，必须同时回滚数据库和密钥；仅回滚镜像并不能解密新数据。

本工具仅处理已知 PII 列，不自动更改 Nacos 配置。部署前可在经授权且能访问当前 Nacos 的环境运行 `EVENTGLIDE_VERIFY_SECRETS=1 go test ./config -run '^TestProductionSecretPreflight$' -count=1 -v`（通过安全方式提供实际 DSN）。只打印通过/失败，不回显配置，未授权时不要运行。


### 登录与代理限流

默认不信任转发头，也不启用跨账号的 IP 聚合配额；部署链路未经验证时，
反代的地址可能由全部用户共享，不能拿它作为全站限流键。
登录始终按学号原子预占 60 次认证尝试 / 5 分钟（含成功、失败及未完成的尝试）。
验证和用户信息接口始终按调用者学号限流。Redis 不可用时登录不会继续请求上游；
登录的会话存储本身依赖 Redis。

确认真实客户端 IP 来源后，可以显式配置（环境变量必须传入应用容器）：

- `EVENTGLIDE_TRUSTED_PROXIES`：逗号分隔实际反代的精确 IP / CIDR。
  不配置时忽略客户端可伪造的转发头，禁止信任整个公网；
  仅在反代覆盖或安全追加真实来源至 X-Forwarded-For，
  且客户端无法直接冒充可信反代的部署下配置。勿盲目信任 Docker 网段。
  例如将已确认的单个反代地址配置为 /32（IPv4）或 /128（IPv6）。
- `EVENTGLIDE_ENFORCE_CLIENT_IP_LIMITS=true`：必须同时配置非空、有效的 `EVENTGLIDE_TRUSTED_PROXIES`，确认 `ClientIP` 为真实来源后开启。未配置可信代理时开启会拒绝启动；如果具体请求的客户端地址仍为代理本身，则该请求只启用学号额度。
  登录每 IP 30 次 / 分钟、每学号+IP 10 次 / 5 分钟，并保留学号全局 60 次 / 5 分钟；
  验证和用户信息接口也启用其 IP 维度。

没有验证码/可信设备等额外证明时，任何严格的全局学号限流都有被恶意耗尽的风险。
这里以固定 5 分钟期限的较高全局上限限制分布式尝试，不把失败请求无限延长锁定。
若需更严格的账号保护且避免攻击者锁定他人，应引入额外验证。

### 七牛上传凭证

`GET /user/token/qiniu` 仍返回原有的 `accessToken`、`domainName`。
每个文件单独获取一次 token，上传时无需指定 key；使用七牛实际返回的
`key` 组装 URL，不自行拼接客户端指定的对象名。
token 仅能使用所属用户 HMAC 前缀下的随机新对象名，禁止覆盖已有对象。

此变更保持既有文件大小、MIME 策略，避免旧小程序（选择原图、未检查七牛 HTTP
错误响应）把合法大图新拒绝为错误或保存 `/undefined` URL。
后续需与前端协同完善上传失败处理、容量/MIME 限制、签发限流及对象清理配额，
前缀隔离本身并不约束用户累计存储容量。

头像更新仅接受 `imgbed.imgUrl` 对应图床 origin 的合法对象 URL。
部署必须配置正确图床域名；裸域名按 HTTPS 默认端口解析（与当前小程序一致）。
如本地测试需要 HTTP 或非默认端口，必须显式配置完整 origin。
当前小程序固定在接口返回的 domainName 前拼接 https://，因此生产
imgbed.imgUrl 必须使用裸域名（可含端口）；完整 origin 仅供能直接使用
该配置的本地测试客户端，勿直接用于旧小程序。
