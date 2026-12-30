# 第一阶段：构建 Go 应用
FROM golang:1.27.5-alpine AS builder

# 本地默认国内代理优先；| 表示任意错误（含超时/断连）均尝试下一来源。
# CI 可以通过 build-arg 调整优先级，不改变 Go checksum 校验。
ARG GOPROXY=https://goproxy.cn|https://proxy.golang.org|direct
ENV GOPROXY=${GOPROXY}

# 声明构建参数，并赋值给环境变量
ARG Project_Name
ARG PORT

# 切换到 /app 目录
WORKDIR /app

# 拷贝基础文件和项目目录
COPY go.mod go.sum ./
RUN go mod download
COPY . /app

# 构建应用
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=readonly -trimpath -ldflags='-s -w' -o app .

# 第二阶段：构建最终镜像
FROM alpine:3.24

ARG Project_Name
ARG PORT

# 安装 tzdata 设置时区，显式装 ca-certificates 保证出网 TLS 校验不依赖基础镜像自带
RUN apk add --no-cache tzdata ca-certificates && \
    addgroup -S -g 10001 app && \
    adduser -S -D -H -u 10001 -G app app

# 设置时区为 Asia/Shanghai
RUN ln -sf /usr/share/zoneinfo/Asia/Shanghai /etc/localtime && \
    echo "Asia/Shanghai" > /etc/timezone

# 设置工作目录为 /app
WORKDIR /app

# 生产模式：关闭 gin 的 debug 路由打印与调试断言；
# 访问日志由 gin.Logger 中间件输出，不受 GIN_MODE 影响。
ENV GIN_MODE=release

# 健康检查：容器内 busybox wget 探测 /healthz（进程存活 + HTTP 可用）
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1

# 仅打包运行所需的程序与示例配置，避免把源码、Git 历史和本地配置推到仓库。
COPY --from=builder /app/app ./app
COPY --from=builder /app/config/conf-example.yaml ./config/conf-example.yaml
RUN mkdir -p /app/log /app/data && chown -R app:app /app/log /app/data
USER app

# 设置环境变量 PORT
ENV PORT=${PORT}

# 开放端口
EXPOSE ${PORT}

# 启动用户服务
CMD ["./app"]
