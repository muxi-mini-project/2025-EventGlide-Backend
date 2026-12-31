# EventGlide restricted CI deployment

部署由专用无 Docker 权限的系统用户 `eventglide-deploy` 接收 CI SSH 请求；仅允许
`check` 或 `deploy <七位小写十六进制 commit SHA>`。forced command 解析请求，再通过一条
精确 sudo 白名单调用 root-owned wrapper。Wrapper 固定部署目录、Compose 项目/服务、
Docker socket 和 ACR 仓库，只更新 EventGlide 服务，不操作同项目 MySQL/Redis、不执行
全局 image prune、不接收 registry 密码、不接收任意 shell/镜像名。保留原 root 运维入口。

## 合并前迁移（管理员在现有可信 root SSH 会话执行）

本变更需要**先设置服务器和 GitHub secrets，再合 PR**，否则新流水线会因凭据缺失而失败。
下列命令为人工迁移步骤，不由 CI 自动执行。以经审查的本 PR 代码为来源；服务器上的安装
文件必须为 root 所有，不允许 deploy 用户写入。保留现有 root SSH 会话，并从另一个终端确认
原管理入口仍可登录后再断开。

当前部署约定：

- `/root/eventglide/docker-compose.yaml`，项目 `eventglide`、服务 `eventglide`；
- `/root/eventglide/runtime.env` 为 root:root 0600 的业务配置，wrapper 不改写；
- `/root/eventglide/.env` 中恰有一条 `EVENT_GLIDE=<7 hex>`，与当前健康容器镜像标签相符；
- 允许的仓库固定为 `registry.cn-hangzhou.aliyuncs.com/muxi/event-glide`；
- `/root/.docker/config.json` 中有该仓库的可用拉取凭据。应尽可能使用专用只读拉取凭据，
  由管理员提前完成 `docker login`，CI 不需要向服务器转发 registry 凭据。凭据失效时
  更新服务器 root 的 Docker 登录，不放宽 deploy 用户权限。

### 1. 安装受限身份及程序

在本地安全目录生成独立 CI 密钥（不要复用个人 root 密钥）：

```sh
umask 077
ssh-keygen -t ed25519 -N '' -C eventglide-ci -f ./eventglide-ci-deploy
```

私钥仅交给 GitHub Actions secret；通过可信 root SSH 将 **公钥** 和 `deploy/` 下的安装文件
传给管理员。若系统已存在同名用户，先核对归属、组和已有授权，不能覆盖他人账号。
若不存在，由管理员执行（从已审查的仓库目录）：

```sh
useradd --system --user-group --home-dir /var/lib/eventglide-deploy --shell /bin/sh eventglide-deploy
passwd -l eventglide-deploy
install -d -o root -g root -m 0755 /var/lib/eventglide-deploy /var/lib/eventglide-deploy/.ssh
# 在 root 管理的目录执行，eventglide-ci-deploy.pub 为前面生成的公钥：
(umask 022; printf 'restrict,command="/usr/local/sbin/eventglide-ssh" %s\n' "$(cat eventglide-ci-deploy.pub)" > /var/lib/eventglide-deploy/.ssh/authorized_keys)
chown root:root /var/lib/eventglide-deploy/.ssh/authorized_keys
chmod 0644 /var/lib/eventglide-deploy/.ssh/authorized_keys
install -o root -g root -m 0755 deploy/eventglide-deploy.sh /usr/local/sbin/eventglide-deploy
install -o root -g root -m 0755 deploy/eventglide-ssh.sh /usr/local/sbin/eventglide-ssh
visudo -cf deploy/eventglide-deploy.sudoers
install -o root -g root -m 0440 deploy/eventglide-deploy.sudoers /etc/sudoers.d/eventglide-deploy
visudo -cf /etc/sudoers
install -o root -g root -m 0644 deploy/eventglide-deploy.sshd.conf /etc/ssh/sshd_config.d/60-eventglide-deploy.conf
sshd -t
systemctl reload ssh
id -nG eventglide-deploy
stat -c '%a %U:%G %n' /root /root/eventglide /root/eventglide/.env /root/eventglide/runtime.env /root/eventglide/docker-compose.yaml /root/.docker/config.json
```

管理员应确认 deploy 用户只有自己的组，**不能加入 docker、sudo 等高权限组**；文件
`/root/eventglide` 及其父目录、Compose 文件、.env、root Docker config 均由 root 控制且
无 group/other 写权限（.env、runtime.env 与 Docker config 0600）。若系统配置另有 AllowUsers、
AuthorizedKeysCommand、全局 Match 规则等，先验证实际有效配置；不要为了迁移修改其他账号
的 SSH 策略。通过本机验证：

```sh
sudo -n -u eventglide-deploy sudo -n /usr/local/sbin/eventglide-deploy --check
sudo -n -u eventglide-deploy sudo -n /bin/sh -c id  # 应拒绝
```

### 2. Pin host key 和 CI secret

从**已有可信的 root SSH**取得服务器真实公开 host key（例如
`/etc/ssh/ssh_host_ed25519_key.pub`），核对 fingerprint；在本地构造
`eventglide-ci-host ssh-ed25519 <公开 key>` 格式的 known_hosts 行；CI 固定使用 `HostKeyAlias=eventglide-ci-host`，因此无须读取或更改现有 SERVER secret 的主机名/IP。不能使用本次连接时临时
`ssh-keyscan` 的未验证结果。若远程实际 host key 轮换，必须通过可信渠道更新 pin。

GitHub Actions 使用现有 `SERVER`（裸主机名或 IPv4、22 端口），新增：

- `EVENTGLIDE_DEPLOY_SSH_KEY`：专用部署私钥；
- `EVENTGLIDE_DEPLOY_KNOWN_HOSTS`：已核实的 known_hosts 完整行。

保存 secret 时不要打印私钥或在命令行参数传递私钥（例如 `gh secret set NAME < file`）。
原 `SERVER_USER`、`SSH_PRIVATE_KEY` 不再被新流水线使用。原 `ALIYUN_*` 仍用于构建任务
推送 ACR，不给 SSH deploy job。

从本地使用真实 pin 验证受限连接与拒绝案例（不部署）：

```sh
ssh -F /dev/null -i ./eventglide-ci-deploy -o IdentitiesOnly=yes -o IdentityAgent=none -o BatchMode=yes \
  -o StrictHostKeyChecking=yes -o HostKeyAlias=eventglide-ci-host -o UpdateHostKeys=no -o GlobalKnownHostsFile=/dev/null -o UserKnownHostsFile=./known_hosts \
  eventglide-deploy@"$SERVER" check
# 同样参数执行 id、deploy 非法版本均应失败，非交互式 shell/转发被拒绝。
```

管理员同时应确认 ACR 构建 secrets 组合出的仓库与固定允许仓库完全一致，并用生产 Compose 只读核对 `docker compose --project-directory /root/eventglide -p eventglide -f /root/eventglide/docker-compose.yaml --env-file /root/eventglide/.env config --images eventglide` 仅输出当前预期镜像；检查 `docker compose up --help` 支持 --no-deps、--no-build、--pull、--wait、--wait-timeout。

确认 `check` 返回当前健康版本，且旧 root 运维 SSH 仍正常；再合并本 PR。第一次成功
发布并确认新镜像健康后，才可以规划移除**旧 CI 专用** root key 及旧 GitHub secrets。
需比较 key fingerprint，只撤销对应 CI key；不要撤销个人/root 恢复入口。如果旧 key
是共享的，不应立即撤销。保留旧凭据直到迁移验证结束。

## 部署与恢复语义

Wrapper 在 root-controlled `/run/eventglide-deploy` 使用 flock，拒绝并发部署；当前版本
必须健康、当前容器 image ID 必须与本地回退镜像一致。只允许固定 7 位十六进制 tag。
先拉取目标镜像（失败不动服务），再用临时 env 更新目标服务，检查运行中的 tag、
image ID、Compose labels、running 与 healthy 状态，最后原子替换 .env 的版本行；
其他 .env 内容保留。任何候选启动或验收失败都返回非零，尝试用之前已保留在本机的
镜像与旧 env 滚回并核实健康；不需要重新下载旧镜像。若回退也失败，明确报错，不宣称
成功。不要删除旧镜像；由管理员在回退窗口结束后按需清理。

SIGTERM/INT/HUP 尝试触发回退（回退阶段忽略重复信号，详细回退日志保存在 root-only 的 `/run/eventglide-deploy/rollback.log`），但宿主机断电、SIGKILL、Docker daemon 崩溃等不能保证自动恢复。
此时 .env 通常仍保持上一次健康版本；管理员可核对 `docker inspect eventglide`、
root-owned .env 和本地镜像，使用对应的 `docker compose ... up -d --no-deps --pull never eventglide`
恢复，并核实 health。不要在故障期间自动清理镜像或操作 MySQL/Redis。若当前容器不健康、
.env/镜像不一致，wrapper 拒绝继续部署；管理员通过原 root SSH 手工恢复至一致且健康状态。

如需撤销迁移：先停用新部署流程（回退 workflow 若需重启旧 root CI，仍需另行确认旧凭据有效），
再由管理员删除本次专用 sshd drop-in、sudoers 及 authorized_keys，运行
`sshd -t && systemctl reload ssh`；不修改其他用户配置。先验证原管理连接可用。
注意回退本 PR 本身会恢复之前较宽的 root CI 权限，不应当作常规业务版本回退。

## 自动测试

```sh
docker build -f deploy/tests/Dockerfile -t eventglide:restricted-deploy-test .
docker run --rm --network none --hostname localhost eventglide:restricted-deploy-test
```

隔离 Ubuntu 22.04 容器内使用真实 sshd、sudo、临时密钥和 mock Docker CLI；不挂载宿主机
Docker socket 或真实凭据。CI 同一入口脚本通过 SSH 运行 root wrapper，验证实际拒绝
任意命令、sudo、转发、错误 host pin、命令注入、错误仓库、权限及并发；验证成功部署、
拉取失败、候选失败及回退失败。真实 ACR 可用性、生产 SSH secret 配置及业务环境启动
仍需按上述迁移和上线验证确认。
