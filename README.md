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

### 3. 配置数据库

修改配置文件：

```text
config/conf-example.yaml
```

示例：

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
  key: secret-key-for-jwt
  ttl: 259200 # time to live

imgbed:
  accessKey: your-access-key
  secretKey: your-secret-key
  bucket: bucket-name
  imgUrl:   # img-store-url

auditor:
  region: http://localhost:8080/api/v1 # 审核服务端地址（含 /remove/upload 之前的 base URL）
  hookUrl: http://localhost:8080/api/v1/auditor/webhook
  apiKey: apiKey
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
