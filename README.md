# OneCat

OneCat 是一个面向短期云服务器的声明式 HTTP 网关 CLI。它把 macOS 回环地址上的 HTTP 服务通过 frp 映射到 Ubuntu 云服务器，并由 Caddy 自动申请、保存和续期公开可信 TLS 证书。

Gateway 和 Route 是可独立维护的 resource。创建和更新使用同一个命令，删除必须显式执行：

```bash
onecat apply -f gateway.yaml
onecat apply -f route-web.yaml
onecat delete -f route-web.yaml
```

## 当前支持范围

- 客户端：macOS arm64。
- 云服务器：Ubuntu x86_64、systemd、root 或免交互 sudo SSH 用户；稳态使用 SSH key，可用本地环境变量提供一次性密码引导 Gateway 专用 key。
- 公网协议：HTTP 自动跳转 HTTPS；支持普通 HTTP、WebSocket 和 SSE。
- 控制链路：frpc 直接连接声明的公网 IP，可选本机 `/etc/hosts` 别名；不使用 route domain 或应用层代理。
- DNS：用户自行维护 A/AAAA；OneCat 从云服务器网络向上发现 route domain 所属权威 zone 并验证记录，不使用 macOS 代理 fake-IP 结果。
- TLS：Caddy 管理公网证书；OneCat 管理 frps 内部 CA、服务证书和自动轮换。
- 资源：一台 gateway 可以独立安装并承载多条 route；局部 apply 不会删除输入文件中未声明的既有资源。
- 删除：支持显式删除 route；gateway 有 route 时默认拒绝删除，必须显式 `--cascade`。
- 健康检查：`success_statuses` 判断声明 path 的第一跳响应，不跟随应用自身的重定向。

V1 不支持公开的非 HTTP TCP/UDP 服务，也不会修改 DNS、`/etc/hosts`、`known_hosts` 或云安全组。只有显式声明 `ssh.bootstrap` 时，OneCat 才会在首次 apply 中管理带 Gateway owner 标记的远端 `authorized_keys` 行和本地专用 key；其他 SSH key 不受影响。
普通 `apply` 和文件缺项都不会触发隐式删除，也不提供 `--prune`。

## 构建

需要 Go 1.24 或更高版本：

```bash
make build
./dist/onecat version
```

也可以直接运行：

```bash
go run ./cmd/onecat validate -f onecat.yaml
```

## 配置

```yaml
apiVersion: onecat.dev/v1alpha1
kind: Gateway
metadata:
  name: edge-a
spec:
  ssh:
    host: 203.0.113.10
    port: 22
    user: root
    bootstrap:
      password_env: ONECAT_EDGE_A_SSH_PASSWORD
  control:
    port: 7000
  public:
    ipv4: 203.0.113.10
  platform: debian-systemd
---
apiVersion: onecat.dev/v1alpha1
kind: Route
metadata:
  name: web
spec:
  gateway: edge-a
  domains:
    - app.example.com
  origin:
    host: 127.0.0.1
    port: 8080
  health:
    path: /
    success_statuses:
      - 200
```

同一文件可包含多个 resource document，也可将 Gateway 和每条 Route 拆成独立文件。原有 `version: 1` 聚合 manifest 继续兼容，但现在同样采用 upsert 语义。示例中的 `203.0.113.10` 是文档保留地址，不能用于真实 apply。

`bootstrap.password_env` 的值是环境变量名称，不是密码。OneCat 按名称从本地运行环境读取它；测试和普通命令不需要在命令前内联 `export`，只需确保启动 OneCat 的本地进程能够读取该变量。首次 apply 使用密码安装 `~/.onecat/.ssh/<gateway-id>/id_ed25519.pub`，随后立即用专用 key 复连验证。成功后可删除该环境变量，普通命令和每日 reconcile 都只使用专用 key。`bootstrap` 与 `identity_file` 互斥；两者都省略时使用系统 OpenSSH 默认 identity。完整 contract 见 [V1 Spec](docs/spec/onecat-http-gateway-v1.md)。

## 使用

```bash
# 严格校验，不访问服务器
onecat validate -f onecat.yaml

# 只读发现并显示文件、服务和声明漂移
onecat diff -f onecat.yaml

# 创建或更新，并等待真实公网 HTTPS Ready
onecat apply -f onecat.yaml --timeout 5m

# 独立增加一条 route，不影响同 gateway 的其他 route
onecat apply -f route-web.yaml --timeout 5m

# 显式删除 route；gateway 删除存在 route 时默认失败
onecat delete -f route-web.yaml --timeout 5m
onecat delete gateway/edge-a --cascade

# 重新读取所有实时 condition
onecat status -f onecat.yaml

# 等待指定 route 进入 Ready，最长 5 分钟
onecat status -f onecat.yaml route/web --watch --timeout 5m

# 查看远端 systemd journal 和本地 frpc 日志
onecat logs -f onecat.yaml --lines 100 gateway/edge-a
onecat logs -f onecat.yaml --lines 100 route/web
```

首次 apply 按以下顺序收敛：

```text
strict config + DNS/origin/owner preflight
                  |
                  v
fixed release download + SHA-256 verification
                  |
                  v
frps candidate -> systemd -> authenticated TLS
                  |
                  v
frpc candidate -> launchd -> tunnel loopback probe
                  |
                  v
Caddy candidate -> automatic HTTPS -> direct public E2E
```

route-only 变更只更新完整的 frpc route 集合并 reload Caddy，不重新安装或重启共享 frps。删除 route 使用同一候选验证和回滚协议，Caddy 证书数据不会随 route 删除而清理。

任何 DNS、origin、控制别名或 owner 前置条件失败都会发生在服务修改之前。生成配置先通过真实 `frps verify`、`frpc verify`、`caddy validate` 和 systemd/LaunchAgent 语法检查。

## 固定依赖

| 组件 | 版本 | 来源 |
| --- | --- | --- |
| Caddy | `2.11.3` | `caddyserver/caddy` 官方 GitHub Release |
| frp | `0.70.0` | `fatedier/frp` 官方 GitHub Release |

发布资产 URL 和 SHA-256 固定在代码中。下载内容不匹配时立即失败，不执行安装，也不使用 `latest`。

## 状态和安全

macOS 状态位于：

```text
~/.onecat/
~/Library/LaunchAgents/dev.onecat.*.plist
```

Ubuntu 上只写入 OneCat-owned 路径和 unit：

```text
/etc/onecat/
/usr/local/lib/onecat/
/var/lib/onecat/
/etc/systemd/system/onecat-frps.service
/etc/systemd/system/onecat-caddy.service
```

Gateway 专用 SSH key、token、CA 私钥和 frps 私钥不会进入 manifest、Git、生成配置、命令参数或日志。日志位于 `~/.onecat/logs/`；Caddy 数据目录是持久状态，普通 apply、reload、服务重启和服务器重启都不会删除证书。

OneCat 为每个 gateway 安装每日 reconcile LaunchAgent。内部 frps 证书有效期为 90 天，进入 30 天续期窗口后自动轮换；稳定 gateway CA 和 token 在普通 apply 中复用。

每个 gateway 的 managed manifest 保存最近一次成功 apply 后的完整资源集合。后续只 apply 单条 Route 时，OneCat 会与该集合组合后生成完整 frpc/Caddy 配置；managed manifest 是可重建的运行状态，不应人工编辑。

更换短期云服务器时，先在 manifest 中更新 SSH 地址和公网 IP，再更新 DNS 并执行同一个 `apply`。OneCat 会复用本地保存的 gateway 身份；Caddy 在新服务器上自动重新签发公网证书。SSH host key 仍由用户按 OpenSSH 的安全提示确认，OneCat 不自动删除 `known_hosts` 记录。

## 验证

```bash
make test
```

当前真实 E2E 环境可使用显式公网 IP 绕过应用层代理：

```bash
curl --fail-with-body \
  --noproxy '*' \
  --resolve monshunter.xyz:443:8.210.253.206 \
  https://monshunter.xyz/
```

测试 harness 位于 `test/e2e/stream`，用于验证同一真实链路上的 WebSocket echo 和增量 SSE。

本次 `v0.1.0` 的真实环境验收记录见 [E2E evidence](docs/evidence/onecat-v0.1.0-e2e-2026-07-20.md)。
独立资源、多 route、显式 route delete 和无隐式删除的验收记录见 [resource lifecycle E2E evidence](docs/evidence/onecat-v0.2.0-resource-lifecycle-e2e-2026-07-20.md)。
四个生产域名共享同一 gateway 的闭环验收记录见 [multi-domain E2E evidence](docs/evidence/onecat-v0.2.0-multi-domain-e2e-2026-07-21.md)。
独立 Gateway 的幂等 apply、非 purge delete 和原身份恢复验收见 [gateway lifecycle E2E evidence](docs/evidence/onecat-v0.2.0-gateway-lifecycle-e2e-2026-07-21.md)。
