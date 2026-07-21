# OneCat HTTP Gateway V1 Spec

## 1. 文档状态

- 状态：已确认
- 实施状态：V1.2 Gateway 专用 SSH identity 与 `~/.onecat` 本地根目录已实施并完成真实验收
- 适用版本：OneCat V1.2
- 最后确认日期：2026-07-21

本 Spec 定义 OneCat V1.2 的当前行为和验收边界。基础链路证据见 `docs/evidence/onecat-v0.1.0-e2e-2026-07-20.md`，resource lifecycle 证据见 `docs/evidence/onecat-v0.2.0-resource-lifecycle-e2e-2026-07-20.md`，生产多域名证据见 `docs/evidence/onecat-v0.2.0-multi-domain-e2e-2026-07-21.md`，Gateway 生命周期证据见 `docs/evidence/onecat-v0.2.0-gateway-lifecycle-e2e-2026-07-21.md`，密码 bootstrap 与统一本地根目录证据见 `docs/evidence/onecat-v0.3.0-password-bootstrap-e2e-2026-07-21.md`；超出本节支持矩阵的能力不因代码结构可扩展而视为已交付。

## 2. 目标

OneCat V1 将 macOS 上的本地 HTTP 服务通过短期云服务器发布为公网 HTTPS 服务，并提供类似 `kubectl apply/delete` 的声明式资源操作体验：

```bash
onecat apply -f onecat.yaml
onecat delete -f route.yaml
```

用户在云厂商控制台手工配置 DNS `A`/`AAAA` 记录后，OneCat 负责：

1. 通过 SSH 在云服务器安装和更新 Caddy、frps 及其系统服务。
2. 在 macOS 安装和更新 frpc 及其 LaunchAgent。
3. 使用云服务器公网 IP 或 macOS 本地直连别名建立并验证 frpc 到 frps 的安全隧道，避免公网 route 域名进入本机代理链路。
4. 为声明的域名生成和加载 Caddy 配置。
5. 由 Caddy 自动申请、保存、续期和使用公网 TLS 证书。
6. 通过真实公网 HTTPS 请求验证最终服务。
7. 重复执行同一份期望状态时保持幂等。

用户不管理 ACME、证书文件、私钥、Caddyfile、`frps.toml` 或 `frpc.toml`。

## 3. V1 范围

### 3.1 支持范围

- 控制端和本地服务端：macOS 14，`arm64`。
- 云服务器：Ubuntu 24.04 LTS，使用 systemd。
- 云服务器 CPU：`amd64`。
- 远程管理：系统 OpenSSH；稳态使用 SSH key。可使用用户已有 key，也可用本地环境变量提供一次性账户密码，引导 OneCat 为逻辑 Gateway 生成并安装专用 key；远程用户为 `root` 或具备免交互 sudo 权限的用户。
- 公网服务协议：HTTP、WebSocket、SSE，经 Caddy 强制提供 HTTPS。
- 域名：显式列出的普通域名；一条 route 可拥有多个域名。
- 网关：支持多逻辑 gateway；一个 gateway 可独立安装并承载多条 route，一条 route 只归属一个 gateway。
- 资源操作：Gateway/Route 可独立 upsert；输入缺项保留既有资源，删除必须使用显式 `delete`。
- DNS：用户在云厂商自行配置，OneCat 只生成期望值并验证。
- 进程管理：云端 systemd，本地 macOS launchd。

### 3.2 明确不支持

- 自动购买、创建或销毁云服务器。
- 自动修改云厂商安全组或 DNS 记录。
- Linux、Windows 本地 frpc。
- 公网裸 TCP、UDP、HTTPS passthrough。
- wildcard 域名、wildcard 证书和 DNS challenge。
- Caddy On-Demand TLS。
- 双网关自动故障切换或零停机 HA。
- 多租户、不可信 frpc 客户端或按租户授权域名。
- Docker、Kubernetes、Terraform 或常驻 OneCat 控制平面。
- 自动接管已有的手工 Caddy/frp 部署。
- 外部 Caddy 存储或公网证书状态的跨服务器备份。
- 从 manifest 移除资源时隐式删除线上资源。

以上能力只能在新的 Spec 中扩展，不得由 V1 实现静默增加。

## 4. 工程原则

### 4.1 唯一声明 owner

Gateway/Route resource 文件是期望状态的人工维护 owner。OneCat 在每个 gateway 的 managed manifest 中保存成功 apply 后的完整资源集合，用于组合后续的局部 apply 和无人值守 reconcile；该文件是可重建的运行状态，不是第二个人工编辑入口。Caddyfile、frp 配置、LaunchAgent 和 systemd unit 都是完整资源集合的确定性投影，不允许再作为人工配置入口。

### 4.2 物理服务器不是业务身份

gateway 名称是稳定逻辑身份，例如 `edge-a`。云服务器 IP、SSH 地址和机器实例是可替换属性。route 归属于逻辑 gateway，不直接归属于某台物理服务器。

### 4.3 自动 TLS 是默认且不可关闭的能力

所有 V1 route 都必须通过 Caddy 自动 HTTPS 对外提供服务。V1 schema 不提供证书路径、私钥、ACME issuer 或关闭 TLS 的字段。

### 4.4 实际状态高于历史状态

OneCat 不维护需要人工同步的 `status.yaml`。`status` 和 `apply` 的判断来自当前 DNS、远程服务、frp 隧道、TLS 握手和公网 HTTP 结果。

### 4.5 每个 gateway 是 apply 故障隔离边界

跨多 gateway 的全局事务不成立。单个 gateway 内按阶段收敛；一个 gateway 失败时停止后续变更并报告已经成功、失败和未执行的资源，不把部分结果包装成全局成功。

### 4.6 控制连接的网络路径与身份解耦

公网 route domain 只拥有公网 DNS、HTTP Host 和 Caddy TLS 语义。frpc 控制连接的网络地址默认使用 gateway 公网 IP，frps TLS 身份由 gateway 逻辑 ID 独立派生。系统不得因为复用一个字符串方便，就让公网域名解析、macOS 代理策略和隧道身份重新耦合。

### 4.7 密码只引导 Gateway 专用 SSH identity

`ssh.bootstrap.password_env` 只声明一次性 bootstrap 密码所在的本地环境变量名称，不保存密码值。OneCat 按名称从本地运行环境直接读取变量，调用命令不要求内联 `export`。首次 apply 在本地生成逻辑 Gateway 专用 Ed25519 key，使用密码登录安装带 owner 标记的公钥，再以新 key 建立独立连接并验证权限。只有 key 复连成功后才能继续普通 discovery/apply；后续命令和无人值守 reconcile 必须使用 `~/.onecat/.ssh/<gateway-id>/id_ed25519`，不得继续依赖密码或静默回退。

## 5. 系统架构

```text
公网用户
   |
   | HTTPS :443
   v
云端 Caddy
   |
   | HTTP + 原始 Host
   | 127.0.0.1:8080
   v
云端 frps
   ^
   | 直连公网 IP/本地别名 :7000
   | 已认证且独立验证服务器身份的 TLS 隧道
   v
macOS frpc
   |
   | HTTP 127.0.0.1:<local-port>
   v
本地服务
```

### 5.1 云端角色

- Caddy 监听公网 80/443。
- Caddy 终止公网 TLS、完成 HTTP 到 HTTPS 跳转并记录访问日志。
- Caddy 将请求转发到 `127.0.0.1:8080`，保留原始 Host。
- frps 的 `vhostHTTPPort` 为 8080，只监听回环地址。
- frps 的控制端口为 7000，接收 frpc 连接。
- 不配置 frps `vhostHTTPSPort`。
- 不为每个 Web 服务分配公网 remote port。

### 5.2 macOS 角色

- 每个 gateway 对应一个独立 frpc 进程和 LaunchAgent。
- 同一 gateway 下的多个 route 共用该 frpc 进程。
- frpc 根据域名注册 HTTP proxy，并把请求转发到 macOS 回环地址上的本地服务。
- frpc 的实际 `serverAddr` 默认使用 gateway `public.ipv4`；可显式使用解析到同一公网 IP 的 macOS 本地直连别名。
- frpc 的实际连接地址与 frps TLS 身份名称相互独立，公网 route 域名不作为默认控制连接地址。
- frpc 自行处理短时网络断连重连；launchd 负责进程异常退出后的恢复。

默认生成结果必须等价于：

```toml
serverAddr = "203.0.113.10"
serverPort = 7000

transport.tls.enable = true
transport.tls.trustedCaFile = "/path/to/edge-a-ca.crt"
transport.tls.serverName = "edge-a.gateway.onecat.internal"
```

其中 `serverAddr` 来自 `public.ipv4`，内部 `serverName` 来自 gateway ID；两者不得互相推导。

## 6. 声明式配置

### 6.1 示例

推荐使用可独立 apply/delete 的 resource document；同一文件可以包含多个 YAML document：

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

原有聚合 manifest 继续兼容：

```yaml
version: 1

gateways:
  edge-a:
    ssh:
      host: 203.0.113.10
      port: 22
      user: root
      identity_file: ~/.ssh/id_ed25519

    control:
      port: 7000
      # address: monshunter.local

    public:
      ipv4: 203.0.113.10
      # ipv6: 2001:db8::10

    platform: debian-systemd

routes:
  monshunter-web:
    gateway: edge-a

    domains:
      - monshunter.xyz

    origin:
      host: 127.0.0.1
      port: 8080

    health:
      path: /
      success_statuses:
        - 200
```

示例中的 `203.0.113.10` 和 `2001:db8::10` 是文档保留地址，只用于展示 schema；真实 apply 必须使用 gateway 的可路由公网地址，并拒绝文档保留地址。

### 6.2 顶层约束

- resource document 的 `apiVersion` 固定为 `onecat.dev/v1alpha1`，`kind` 为 `Gateway` 或 `Route`，`metadata.name` 是稳定资源 ID。
- 聚合 manifest 的 `version` 必填，V1 只接受整数 `1`；`gateways` 和 `routes` 必须是以稳定资源 ID 为 key 的对象。
- `apply -f` 对文件中声明的资源执行 upsert，并与已成功托管的其他资源组合；输入缺项不得解释为删除。
- 一个 gateway 可以在没有 route 时独立安装和维护。
- 未识别字段必须报错，不得静默忽略拼写错误。
- 资源 ID 只允许小写字母、数字和 `-`，且必须以字母或数字开头和结尾。
- manifest 不得包含 token、私钥或 DNS API credential。

### 6.3 gateway 字段

| 字段 | 必填 | 语义 |
| --- | --- | --- |
| `ssh.host` | 是 | SSH 实际连接地址，可为 IP 或普通 DNS 名称 |
| `ssh.port` | 否 | 默认 22 |
| `ssh.user` | 是 | `root` 或具备免交互 sudo 的用户 |
| `ssh.identity_file` | 否 | macOS 本地 SSH 私钥路径；省略时使用 OpenSSH 默认解析 |
| `ssh.bootstrap.password_env` | 否 | 一次性 bootstrap 密码所在的本地环境变量名称；值本身不得进入 manifest |
| `control.address` | 否 | frpc 实际连接地址；默认使用 `public.ipv4`，也可使用公网 IP 或 macOS 本地直连别名 |
| `control.port` | 否 | 默认 7000 |
| `public.ipv4` | 是 | 该 gateway 当前公网 IPv4 |
| `public.ipv6` | 否 | 该 gateway 当前公网 IPv6 |
| `platform` | 是 | V1 只接受 `debian-systemd` |

约束：

- 省略 `control.address` 时，OneCat 必须把 `public.ipv4` 直接投影为 frpc `serverAddr`，不得回退到任意 route domain。
- `control.address` 可以是公网 IP 或只在当前 macOS 有效的本地别名，例如 `/etc/hosts` 中的 `monshunter.local`；OneCat 不创建或修改该别名。显式 IP 必须等于 gateway 声明的 `public.ipv4` 或 `public.ipv6`。
- `control.address` 为别名时，macOS 当前解析结果必须等于该 gateway 声明的 `public.ipv4` 或 `public.ipv6`，且不能落入 private、loopback、link-local、documentation、benchmarking 等非预期特殊用途网段。
- 公网 route domain 即使在 macOS 上被代理解析为 fake IP，也不得自动成为 frpc `serverAddr`。
- frps TLS 身份名称不由 `control.address` 决定。OneCat 必须从 gateway ID 确定性生成独立内部名称，例如 `edge-a.gateway.onecat.internal`，并将其写入 frps 证书 SAN 和 frpc `transport.tls.serverName`。
- `ssh.identity_file` 展开后必须位于本地文件系统，且不得由 OneCat 修改。
- `ssh.identity_file` 与 `ssh.bootstrap` 互斥。前者使用用户自管 identity；后者生成并管理 Gateway 专用 identity；两者都省略时沿用系统 OpenSSH 默认解析。
- `ssh.bootstrap.password_env` 必须是合法环境变量名。`validate` 只验证名称；首次 apply 需要 bootstrap 时才读取变量值，缺失或空值必须失败。
- 专用 identity 已存在时，`ssh.bootstrap.password_env` 不再是运行前置条件。专用 key 认证失败必须显式报告，不得自动回退密码；修复或轮换需要独立显式操作。
- 声明 `public.ipv6` 时，云端和安全组必须真实支持 IPv6；未声明时，所有相关域名都不得存在 AAAA 记录。

### 6.4 route 字段

| 字段 | 必填 | 语义 |
| --- | --- | --- |
| `gateway` | 是 | 所属逻辑 gateway ID |
| `domains` | 是 | 一个或多个显式公网域名 |
| `origin.host` | 是 | V1 只接受 `127.0.0.1` 或 `localhost` |
| `origin.port` | 是 | macOS 本地 HTTP 服务端口，范围 1-65535 |
| `health.path` | 否 | 默认 `/`，必须以 `/` 开头 |
| `health.success_statuses` | 否 | 默认接受 200-399；可显式收窄；判断声明 path 的第一跳响应状态 |

约束：

- domain 必须为小写普通域名；不接受 wildcard、URL、端口或路径。
- domain 在整个 manifest 中只能归属一条 route。
- route 引用的 gateway 必须存在。
- V1 origin scheme 固定为 HTTP，不暴露可配置字段。
- origin、tunnel 和公网 HTTPS 健康检查不得跟随应用重定向，三层必须以同一个第一跳状态解释 `success_statuses`。
- 公网 TLS 和 HTTP 到 HTTPS 跳转固定启用，不暴露开关。

## 7. 本地状态和敏感信息

### 7.1 macOS 路径

```text
~/.onecat/
├── .ssh/
│   └── edge-a/
│       ├── id_ed25519
│       └── id_ed25519.pub
├── bin/
│   └── frpc
├── gateways/
│   └── edge-a/
│       ├── frpc.toml
│       └── ca.crt
├── secrets/
│   └── edge-a/
│       ├── frp.token
│       └── gateway-ca.key
├── state/
│   └── locks/
└── logs/
    ├── frpc-edge-a.stdout.log
    ├── frpc-edge-a.stderr.log
    └── reconcile-edge-a.log

~/Library/LaunchAgents/
└── dev.onecat.frpc.edge-a.plist

```

### 7.2 权限与日志

- `~/.onecat` 是 OneCat 唯一本地工作根目录；OneCat-owned binary、cache、Gateway 投影、secret、state 和日志都从该根目录派生。`~/Library/LaunchAgents` 仅保留 launchd 要求的 plist 投影。
- token 和私钥必须为当前用户所有，权限不高于 `0600`。
- 包含 secret 的目录权限不高于 `0700`。
- 日志、错误、diff、命令行和进程参数不得包含 token 或私钥内容。
- 公共 CA 证书可以随生成配置保存；CA 私钥不得进入 manifest 或 Git。
- V1 默认依赖 macOS 磁盘加密保护静态 secret，不增加需要人工解锁的独立 secret manager。

### 7.3 资源身份

- gateway 首次成功创建时生成 token 和隧道 TLS 身份。
- `ssh.bootstrap` gateway 在首次远程 discovery 前生成并安装专用 SSH identity；私钥只保存在本地，远端只保存受限公钥。
- 普通 `apply` 必须复用既有身份，不得无故轮换。
- 物理服务器正常替换时恢复同一逻辑 gateway 身份。
- 服务器非正常丢失并可能泄露磁盘时，必须由显式凭证轮换流程处理；普通 `apply` 不得假装旧凭证仍可信。

## 8. CLI contract

### 8.1 核心命令

```bash
onecat diff -f onecat.yaml
onecat apply -f onecat.yaml
onecat delete -f route.yaml
onecat delete route/monshunter-web
onecat delete gateway/edge-a
onecat status -f onecat.yaml
onecat status -f onecat.yaml route/monshunter-web --watch
onecat logs -f onecat.yaml gateway/edge-a
onecat logs -f onecat.yaml route/monshunter-web
```

### 8.2 `diff`

- 只读读取 manifest、本地状态和云端 OneCat-owned 状态。
- 显示将创建、更新、不变、冲突和孤立的资源。
- 不修改文件、服务、DNS、证书或远程主机。
- diff 必须脱敏。

### 8.3 `apply`

- 同一命令同时负责创建和更新。
- 默认等待所有目标 route 达到 `Ready`，默认超时 5 分钟。
- 可通过 `--timeout <duration>` 调整等待时间。
- 对每个 gateway 获取本地锁和远程锁；已存在活跃 apply 时拒绝并报告 owner。
- 相同 manifest、相同有效运行状态下重复执行必须报告零变更。
- 文件中未声明的既有资源必须保留；只有显式 `delete` 才能删除。
- 不自动 merge 或覆盖来源不明的已有 Caddy/frp 部署。

### 8.4 `delete`

- `delete -f <file>` 删除文件中明确列出的资源；也支持 `delete route/<id>` 和 `delete gateway/<id>`。
- route 删除在所属 gateway 锁内聚合剩余 route，先验证候选配置，再更新 frpc/Caddy，并证明其他 route 仍为 Ready。
- gateway 存在 route 时默认拒绝删除；只有显式 `--cascade` 才允许级联删除。
- gateway 删除只操作 gateway ID 完全匹配的 OneCat-owned 路径和服务；来源不明或 owner 不匹配时失败关闭。
- `--purge` 才删除本地 gateway identity 和远端 Caddy 数据；普通 gateway delete 保留这些可恢复状态并明确报告路径。

### 8.5 `status`

- 只读检查当前状态。
- `--watch` 持续重读 live state，直到 Ready、超时或用户中断；当前为 False 的 condition 可以在等待期间恢复。
- 不使用历史 apply 成功作为当前 Ready 证据。

### 8.6 清理边界

- 普通 `apply` 不执行隐式删除，也不提供把缺项解释为删除的 `--prune`。
- route 删除、gateway 删除和 gateway `--purge` 是不同风险等级；不得相互隐式级联。
- 删除失败必须恢复本次变更前的同 owner 有效配置；不得删除来源不明的数据。

## 9. `apply` 执行协议

### 9.1 阶段 A：解析、锁定和全局校验

1. 严格解析 manifest。
2. 校验资源引用、域名唯一性、端口范围和平台。
3. 获取每个目标 gateway 的本地 apply 锁。
4. 若声明 `ssh.bootstrap` 且专用 identity 尚不存在，则在锁内生成候选 key、读取声明的密码环境变量、安装带 Gateway owner 标记的公钥，并使用新 key 独立复连验证；失败时撤销本次新增公钥和候选本地 key。
5. 使用用户显式 identity、已验证的 Gateway 专用 identity 或系统 OpenSSH 默认 identity 建立 SSH 连接，再获取远程 apply 锁。
6. 发现现有安装、版本、配置 owner 和服务状态。

任一步失败都不得开始生成证书或修改服务。

### 9.2 阶段 B：外部前置条件

1. 验证 SSH host key；不得全局禁用 `StrictHostKeyChecking`。
2. 确定 frpc 连接地址：显式 `control.address`，否则为 `public.ipv4`。
3. `control.address` 为本地别名时，使用 macOS 当前 resolver 验证它只解析到该 gateway 声明的公网 IP；拒绝 fake IP 和其他不匹配地址。
4. 验证直连地址没有进入 macOS fake-IP 解析结果；不得为 frpc 配置 HTTP/SOCKS proxy。首次创建时不要求尚未安装的 frps 7000 已可达。
5. 从不受当前 macOS fake-IP resolver 影响的云服务器网络查询所有 route domain 的权威 DNS。
6. 验证 route domain 的 A/AAAA 与 gateway 声明的公网 IP 一致。
7. 检查未声明 IPv6 时不存在 AAAA。
8. 验证 macOS 本地 origin 健康检查。
9. 检查云服务器 OS、CPU、权限和必要端口占用。

route DNS 检查应以云服务器侧看到的权威 DNS 当前结果为主，并可辅以云服务器侧公共递归解析结果。普通子域名不要求自身存在 SOA；OneCat 必须从完整 route domain 逐级向父域查找最近的 SOA zone，再向其权威服务器查询完整 route domain 的 A/AAAA。不得使用 macOS 系统 resolver 返回的 fake IP 判断公网 DNS 是否正确。DNS 未就绪时不得把对应域名加载进 Caddy，以避免消耗生产 ACME 失败额度。

### 9.3 阶段 C：云端基础设施

1. 下载固定版本和匹配架构的 Caddy、frps，验证来源和 checksum。
2. 创建专用运行用户、目录和权限。
3. 生成临时 frps 配置和 systemd unit。
4. 执行 `frps verify`。
5. 原子替换 OneCat-owned 文件。
6. 启动或更新 frps。
7. 验证 7000 控制端口和回环 8080。
8. 从 macOS 使用选定直连地址验证 7000/TCP 和 frps TLS endpoint 可达；失败时不得进入 frpc 切换阶段。

公网只允许：

| 端口 | 用途 |
| --- | --- |
| 22/TCP | SSH 管理 |
| 80/TCP | ACME HTTP challenge 和 HTTPS redirect |
| 443/TCP | 公网 HTTPS |
| 7000/TCP | frpc 到 frps |

8080、Caddy admin API、frps Dashboard 不得监听公网地址。V1 不启用 frps Dashboard。

### 9.4 阶段 D：macOS frpc

1. 下载固定版本和匹配架构的 frpc，验证 checksum。
2. 为 gateway 生成完整临时 `frpc.toml`；`serverAddr` 使用直连地址，`transport.tls.serverName` 使用 OneCat 派生的内部 TLS 身份。
3. 执行 `frpc verify`。
4. 生成临时 LaunchAgent plist。
5. 原子替换 OneCat-owned 文件。
6. 使用 launchd bootstrap/kickstart 启动或更新 frpc。
7. 等待 frpc 与 frps 建立经过认证的 TLS 连接。

非 proxy 公共配置发生变化时允许短暂重启对应 gateway 的 frpc；不得影响其他 gateway 的 frpc 进程。

### 9.5 阶段 E：隧道预验证

在公开 route 前，从 gateway 回环地址请求 frps：

```bash
curl --fail-with-body \
  --header 'Host: monshunter.xyz' \
  http://127.0.0.1:8080/
```

实际 path 和第一跳成功状态由 route health 配置决定，应用重定向不得被自动跟随。该请求必须穿过 frps、frpc 并到达 macOS origin。代码级检查、端口监听或 frpc 日志不能代替这项证据。

### 9.6 阶段 F：Caddy 和公网 TLS

1. 从当前所有已通过隧道预验证的 route 生成完整 Caddyfile。
2. 在临时路径执行 `caddy validate`。
3. 验证成功后原子替换 Caddyfile。
4. 使用 `caddy reload` 无停机加载配置。
5. Caddy 自动为新增域名申请公开可信证书。
6. OneCat 从 macOS 使用显式公网 IP、目标 route domain SNI/Host 和禁用应用层 proxy 的方式执行 TLS 握手及 HTTPS 健康检查。

OneCat 不直接执行独立“申请证书”步骤，不解析或手工分发 Caddy 私钥。证书是 route 的派生运行状态，而不是独立声明资源。

公网验收必须等价于：

```bash
curl --fail-with-body \
  --noproxy '*' \
  --resolve monshunter.xyz:443:203.0.113.10 \
  https://monshunter.xyz/
```

`--resolve` 只覆盖连接 IP；TLS SNI、HTTP Host、证书信任链和 SAN 仍必须按 `monshunter.xyz` 验证。macOS 默认代理路径可以作为附加诊断，但不得成为 gateway Ready 的主证据。

### 9.7 阶段 G：完成与解锁

1. 汇总每个资源的实际 condition。
2. 再次读取 live state，确认生成配置和运行状态一致。
3. 输出 created、configured、unchanged、pending 或 failed。
4. 释放远程锁和本地锁。
5. 仅当所有目标 route 达到 Ready 时返回成功。

## 10. 自动 TLS contract

### 10.1 公网 TLS

- 所有 route 默认启用 Caddy Automatic HTTPS。
- Caddy 负责公开证书申请、私钥生成、持久化、续期和 issuer 失败重试。
- 用户不提供证书、私钥、ACME 账户或续期任务。
- Caddy 数据目录是持久状态，不得当作 cache 清理。
- 普通 apply、版本升级和服务重启必须保留 Caddy 数据目录。
- `apply` 必须等待真实公网证书可信、SAN 匹配、有效期当前有效后，才能设置 `TLSReady=True`。
- HTTP 访问必须跳转到 HTTPS。

### 10.2 frp 控制通道 TLS

- frps 必须拒绝非 TLS 客户端。
- frpc 必须验证 frps 服务器身份，不能只使用不验证身份的默认加密。
- frpc 实际连接地址与 TLS 身份必须解耦：`serverAddr` 使用直连 IP/别名，`transport.tls.serverName` 使用 OneCat 派生的稳定内部名称。
- 内部 CA、frps 证书、续期和加载由 OneCat 管理，不向用户暴露证书字段。
- OneCat 必须安装无人值守的到期检查和轮换机制；轮换不得改变 gateway 逻辑身份或要求用户编辑 manifest。
- token 必须从权限受限的文件读取，不得硬编码进公开配置。

### 10.3 短期服务器丢失

- 新服务器没有 Caddy 数据时，`apply` 允许 Caddy 自动重新签发公网证书。
- V1 不承诺跨服务器恢复原公网私钥，也不承诺无中断迁移。
- 实现和文档必须提示频繁销毁同一域名证书状态可能触发 CA rate limit。
- 测试和故障演练必须使用 ACME staging 或独立测试 CA，不得反复消耗生产证书额度。
- 如果真实使用证明重新签发频率不可接受，应新增“自动加密备份/外部存储”Spec，而不是让用户手工复制私钥。

## 11. 状态模型

### 11.1 conditions

| Condition | 当前事实 |
| --- | --- |
| `Valid` | manifest 和生成配置通过严格校验 |
| `ControlReady` | frpc 直连地址解析为声明的 gateway 公网 IP，7000 可达且 TLS 身份验证成功 |
| `DNSReady` | 从云服务器网络看到的 route domain 权威 DNS 指向声明的 gateway IP |
| `OriginReady` | macOS 本地健康检查成功 |
| `GatewayReady` | Caddy、frps 和必要监听处于当前有效状态 |
| `TunnelReady` | frpc 已连接且 Host 路由预验证通过 |
| `TLSReady` | 真实公网 TLS 握手、信任链、SAN 和有效期正确 |
| `HTTPSReady` | 真实公网 HTTPS 健康检查成功 |
| `Ready` | 以上所有必要 condition 为 True |

每个 condition 至少包含：

- `status`: `True`、`False` 或 `Unknown`
- `reason`: 稳定机器可读 token
- `message`: 脱敏的人类可读说明
- `observed_at`: 本次实时观测时间

### 11.2 示例输出

```text
NAME                       CONTROL   DNS   ORIGIN   GATEWAY   TUNNEL   TLS     HTTPS   READY
route/monshunter-web       True      True  True     True      True     Ready   Ready   True
```

`apply` 成功示例：

```text
gateway/edge-a              configured
control/edge-a              ready (direct)
client/edge-a               configured
tunnel/edge-a               ready
route/monshunter-web        configured
tls/monshunter.xyz          ready
https/monshunter.xyz        ready

Applied: 2 changed, 5 ready
Result: READY
```

第二次 apply：

```text
gateway/edge-a              unchanged
control/edge-a              ready (direct)
client/edge-a               unchanged
tunnel/edge-a               ready
route/monshunter-web        unchanged
tls/monshunter.xyz          ready
https/monshunter.xyz        ready

Applied: 0 changed, 5 ready
Result: READY
```

## 12. 创建、更新和孤立资源

### 12.1 创建

新 gateway 和 route 使用普通 apply 创建。首次成功前必须依次满足 control、DNS、origin、gateway、tunnel、TLS 和 HTTPS 验证。

### 12.2 更新 origin

更新 `origin.port` 时：

1. 先验证新本地 origin。
2. 更新 frpc。
3. 完成回环隧道预验证。
4. 域名未变化时不触发不必要的 Caddy 或证书变更。

失败时恢复旧 frpc 配置和旧 origin route。

### 12.3 增加域名

1. 用户先配置新域名 DNS。
2. apply 验证 DNS。
3. frpc 注册新 Host。
4. 回环预验证新 Host。
5. Caddy 加载域名并自动申请证书。
6. 真实公网 HTTPS 验收。

### 12.4 删除 route

1. 从 managed resource set 中解析 route owner，并获取所属 gateway 本地锁和远程锁。
2. 使用剩余 route 生成完整 frpc/Caddy 候选并完成真实语法验证。
3. 原子更新 frpc，再验证所有保留 route 的回环隧道。
4. reload Caddy，验证所有保留 route 的公网 HTTPS；失败时恢复旧 frpc/Caddy。
5. 成功后提交 managed manifest 和 provenance。Caddy 证书数据不得因 route 删除而清理。

### 12.5 删除 gateway

- 存在 route 时默认拒绝；`--cascade` 按 route 后 gateway 的顺序执行。
- 远端只清理 owner ID 匹配的 OneCat systemd unit、配置和 binary。
- 普通删除保留 gateway identity、Gateway 专用 SSH key、远端带 owner 标记的 authorized key 和 Caddy 数据，以支持误操作恢复，并明确报告保留状态。
- `--purge` 在完成其他远端清理和临时目录清理后，最后撤销精确匹配的 OneCat-owned authorized key；确认远端撤销成功后才删除本地专用 SSH key 和其他 retained identity。
- 物理服务器或 SSH 不可达时不得谎报删除成功；本地状态保持可重试。

## 13. 所有权和漂移

- OneCat 只管理带有明确 provenance 的文件和服务。
- 如果目标服务器已有非 OneCat 管理的 Caddy/frp 配置，apply 必须返回 `OWNERSHIP_CONFLICT`，不得覆盖。
- 本次 apply 首次安装的软件和文件可立即标记为 OneCat-owned。
- 对 OneCat-owned 生成文件的手工修改视为 drift；`diff` 必须显示，`apply` 使用 manifest 重新生成。
- 不相关的系统配置、用户文件和服务不得修改。
- 安装包带来的已知空白/default 配置只能在能够证明由本次安装产生时替换，不能凭文件名猜测 owner。

## 14. 失败与恢复

| 失败 | 必须行为 |
| --- | --- |
| manifest 无效 | 修改前失败 |
| bootstrap 密码环境变量缺失 | 远端和 managed state 修改前失败，只清理未提交的本地候选 key |
| 密码登录或 host key 验证失败 | 不安装公钥，不回退或关闭 host key 验证 |
| 公钥安装后专用 key 复连失败 | 撤销本次 OneCat-owned authorized key，删除候选 key，不进入 discovery |
| 已托管专用 key 认证失败 | 明确失败，不静默回退密码 |
| control address 解析为 fake IP 或错误 IP | 修改前失败，不启动 frpc |
| 直连 7000 不可达 | 不启动或切换 frpc，不回退到公网 route 域名 |
| DNS 不正确 | ACME 和 route 发布前失败 |
| 本地 origin 不健康 | 不创建或切换对应 route |
| 下载或 checksum 失败 | 不安装该 binary |
| frps 配置验证失败 | 保留旧 frps 配置和进程 |
| frpc 配置验证失败 | 保留旧 frpc 配置和进程 |
| frpc 登录失败 | 不发布新 Caddy route |
| 隧道预验证失败 | 不发布新 Caddy route |
| Caddy 配置验证失败 | 保留当前 Caddy 配置 |
| Caddy reload 失败 | 保留旧运行配置并返回失败 |
| 证书签发超时 | `TLSReady=False/Pending`，Caddy 可继续重试，apply 返回非零 |
| 公网 HTTPS 失败 | `HTTPSReady=False`，报告实际响应，不声称 Ready |
| apply 被中断 | 下次 apply 能从 live state 继续收敛 |

所有写入遵循“临时文件 -> 验证 -> 原子替换 -> 运行验证”。自动恢复只能恢复 OneCat 本次替换前保存的同 owner 配置，不得覆盖来源不明的用户数据。

## 15. 安全要求

- 不在 Git、manifest、managed state、日志、diff、进程参数或错误消息中暴露 secret；bootstrap 环境变量值只可进入当前 OneCat/受控 askpass 进程环境，不得传给远端命令。
- 下载固定版本并验证 checksum；不得运行未固定的 `latest` 下载结果。
- Caddy admin API、frps Dashboard 和 frpc Admin UI 默认关闭或仅限回环；V1 不依赖它们完成远程管理。
- 7000 必须使用 TLS、服务器身份验证和 token authentication。
- frpc `serverAddr` 默认使用声明的 `public.ipv4`；不得自动使用 route domain，也不得生成 `transport.proxyURL`。
- 内部 TLS server name 必须由 gateway 逻辑身份派生，不能依赖公网 route domain 的 DNS 结果。
- 云端 8080 必须只监听回环地址。
- SSH 不得关闭 host key 验证；服务器替换导致 host key 改变时必须明确报告。
- bootstrap 只能修改登录用户 `authorized_keys` 中带精确 `onecat:gateway=<id>` owner 标记的行；写入必须幂等、原子并保留所有其他内容。公钥必须禁止 PTY、agent/X11/端口转发和 user rc。
- 不自动修改用户已有 SSH 私钥、`~/.ssh/config` 或 `known_hosts` 中来源不明的记录。
- 专用私钥必须使用 Ed25519、无交互 passphrase、目录 `0700`、文件 `0600`；无人值守能力依赖 macOS 磁盘加密和本地用户权限边界。
- frpc 只允许访问 manifest 声明的 macOS 回环 origin。
- Caddy 必须保留原始 Host，并设置正确的代理协议头；应用如需信任代理头，应只信任当前受控链路。
- 异常丢失的 gateway 视为可能泄露 token 和私钥，凭证轮换是恢复完成条件之一。

## 16. 可观测性

- Caddy access log 启用并由系统服务收集，不写入 secret。
- frps/frpc 日志默认 `info`，保留可诊断的连接、注册和断线信息。
- `onecat logs gateway/<id>` 聚合云端 Caddy/frps 的近期日志。
- `onecat logs route/<id>` 至少提供对应域名的 Caddy 请求证据和本地 frpc 近期状态。
- status reason 使用稳定 token，例如：
  - `DNS_MISMATCH`
  - `CONTROL_ADDRESS_MISMATCH`
  - `CONTROL_FAKE_IP`
  - `CONTROL_DIRECT_CONNECT_FAILED`
  - `ORIGIN_UNREACHABLE`
  - `OWNERSHIP_CONFLICT`
  - `FRPC_AUTH_FAILED`
  - `TUNNEL_ROUTE_FAILED`
  - `TLS_PENDING`
  - `HTTPS_UNHEALTHY`
- 日志不是 Ready 的唯一证据；真实请求结果是主证据。

## 17. 验收标准

### 17.1 静态和组件验证

- manifest schema 对未知字段、重复域名、无效引用、非法端口严格失败。
- 生成的 Caddyfile 通过 `caddy validate`。
- 生成的 frps/frpc 配置分别通过 `frps verify` 和 `frpc verify`。
- LaunchAgent 和 systemd unit 通过各自的语法和加载检查。
- 所有 secret 输出路径和日志通过泄露扫描。
- schema 拒绝 `identity_file` 与 `bootstrap` 同时存在、非法环境变量名和空 bootstrap；managed manifest 只保存环境变量名。
- bootstrap 远端脚本和 OpenSSH 参数通过组件测试，密码不出现在 argv、输出或生成文件中。

### 17.2 幂等和漂移

- 从干净、受支持的云服务器首次 apply 成功。
- 密码首次登录安装专用 key 后，删除密码环境变量仍可完成 status、diff、重复 apply 和每日 reconcile 等价执行。
- 紧接着第二次 apply 报告零配置变更。
- 手工修改 OneCat-owned 生成文件后，`diff` 能发现，apply 能从 manifest 恢复。
- 非 OneCat 管理的既有 Caddy/frp 部署触发所有权冲突，不被覆盖。

### 17.3 真实 E2E

- 真实云服务器、真实 frps/frpc、真实 macOS origin。
- 使用显式 gateway 公网 IP 和禁用应用层 proxy 的方式执行 HTTP 请求，保留目标 Host 并确认跳转到 HTTPS。
- 使用 `--resolve + --noproxy` 通过 gateway 公网 IP 完成受信任 TLS 握手并访问本地服务，同时保留真实域名 SNI 和 Host。
- 验证证书 SAN、信任链和有效期。
- 同一 gateway 至少以三个不同 route domain 映射不同本地端口，逐域名比对 origin/public 第一跳状态、Location 和响应体。
- 使用同样的直连 IP、真实域名 SNI/Host 和禁用应用层 proxy 方式，对真实 WebSocket 和 SSE 测试服务验证长连接链路。
- 停止 frpc 后观察公网失败，再恢复 frpc 并证明自动恢复。
- 切换本地 origin 端口后重新 apply，证明只更新本地 frpc，远端 Caddy/frps 不发生无关重启；LaunchAgent 切换失败时恢复旧 frpc 配置和进程。
- 在没有 route 的 managed state 下，对独立 Gateway resource 验证幂等 apply、非 purge delete 删除终态、身份/Caddy 数据保留和重新 apply 恢复。
- 在独立临时 Gateway 上验证密码 bootstrap、远端 authorized key owner 标记、本地专用 key 权限、强制 `IdentitiesOnly` key 认证以及普通 delete 保留/恢复语义；只有显式授权时才执行真实 `--purge` 撤销。

### 17.4 TLS 生命周期

- 首次 apply 必须取得公开可信证书，并验证信任链、SAN 和有效期。
- Caddy reload、Caddy 重启和服务器重启后，证书指纹和公网 HTTPS 必须保持有效。
- Caddy 数据目录必须持久化，普通 apply 不得删除或重建该目录。
- 自动续期由固定版本 Caddy 的 Automatic HTTPS 负责，用户不配置证书、ACME 账户或续期任务。
- 短周期续期、ACME 故障注入和全新服务器重建属于需要独立域名或测试 CA 的破坏性演练，不在单个生产域名的 V1.0 发布门禁内；执行时不得反复消耗生产 CA rate limit。

### 17.5 失败路径

- DNS A 错误时 apply 在 ACME 前失败。
- 未声明 IPv6 但存在 AAAA 时 apply 失败并指出记录。
- macOS route domain 解析为 fake IP 时，DNSReady 仍以云服务器侧权威 DNS 为准，frpc 和主 E2E 不进入 fake-IP 路径。
- `control.address` 解析为 fake IP 或非声明公网 IP 时 apply 在启动 frpc 前失败。
- 省略 `control.address` 时，生成的 frpc `serverAddr` 必须等于 `public.ipv4`。
- origin 停止时不发布新 route。
- frpc token 错误时不加载新 Caddy route。
- Caddy 候选配置无效时旧公网 route 保持可用。
- apply 中断后再次执行可以从 live state 继续，不要求手工清理半成品。

## 18. 本次测试目标

目标：

- SSH 可通过声明的 gateway 地址访问短期云服务器。
- `ttyysoso.shop` 是用户已绑定并自行管理 DNS 的测试域名；apply 前其 A/AAAA 必须指向 `47.238.101.14`。
- `ttyysoso.shop` 只作为公网 route 域名和 Caddy 自动 TLS 身份，不作为 frpc 默认 `serverAddr`。
- frpc 默认直连 gateway `public.ipv4:7000`；如果 manifest 显式填写 macOS 本地别名，该别名必须解析到同一公网 IP。
- 首次 SSH 使用 `root` 和 `ssh.bootstrap.password_env=TTYYSOSO_PASS`，成功后只使用 `~/.onecat/.ssh/ttyysoso-edge/id_ed25519`。
- macOS 本地服务监听 `127.0.0.1:8025`。

期望操作：

```bash
onecat apply -f onecat.yaml
```

完成条件：

```text
https://ttyysoso.shop
```

能够通过公开可信 TLS 访问 macOS 本地服务；证书申请、保存和续期均由 Caddy 自动完成；重复 apply 无额外配置变更。

## 19. 依赖的官方能力

- Caddy Automatic HTTPS：<https://caddyserver.com/docs/automatic-https>
- Caddy 配置验证和 reload：<https://caddyserver.com/docs/command-line>
- frp HTTP Host 路由：<https://gofrp.org/en/docs/features/http-https/>
- frp 配置验证：<https://gofrp.org/en/docs/features/common/configure/>
- frp token authentication：<https://gofrp.org/en/docs/features/common/authentication/>
- frp TLS：<https://gofrp.org/en/docs/features/common/network/network-tls/>
- IANA IPv4 Special-Purpose Address Registry：<https://www.iana.org/assignments/iana-ipv4-special-registry/iana-ipv4-special-registry.xhtml>

依赖的具体版本必须由实现锁定并经过验收；Spec 不使用“最新版本”作为可复现依赖标识。

## 20. 实施结果与后续边界

已确认的实施决策：

1. OneCat CLI 使用 Go 实现并交付为 macOS 单二进制。
2. OneCat 调用系统 OpenSSH，继承 `known_hosts` 和 host key 校验语义，不自行实现 SSH 协议栈；可使用用户 identity，或通过一次性密码 bootstrap 安装 OneCat 托管的 Gateway 专用 key。
3. Go module path 为 `github.com/monshunter/onecat`。
4. 聚合 manifest 和 Gateway/Route resource document 使用 Go typed struct 和 strict known-fields 解码；managed manifest 是成功组合状态，不是第二个人工编辑 owner。
5. `~/.onecat` 是唯一默认工作根目录；平台要求的 `~/Library/LaunchAgents` plist 是外部投影，不是第二状态根。

V1.2 已交付远程幂等写入、provenance、同 owner 回滚、macOS LaunchAgent、云端 systemd、内部 PKI 自动轮换、WebSocket/SSE 真实链路验证、每日无人值守 reconcile、独立 Gateway/Route、局部 upsert、显式 route delete、gateway 非 purge delete/恢复、`~/.onecat` 统一本地根目录，以及密码 bootstrap 后强制使用 Gateway 专用 SSH identity 的真实闭环。验收环境最终保持 `ttyysoso-edge`/`ttyysoso-web` 为 `READY`。

以下能力仍在当前版本边界之外：

1. 把 manifest 缺项解释为删除的 `--prune`。
2. Debian、Linux 本地客户端、Intel Mac 和 ARM 云服务器。
3. 自动修改 DNS、安全组、SSH host key 或云服务器生命周期。
4. 多 gateway HA、跨服务器公网证书存储和异常丢失后的自动凭证轮换。
5. 使用独立测试服务器完成真实 gateway `--purge`、ACME 故障注入、短周期续期和全新服务器重建演练。

新增能力必须先更新 Spec，不得由实现静默扩大授权范围。
