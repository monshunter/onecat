# OneCat HTTP Gateway V1 实施计划

## 1. 状态与边界

- 状态：V1.2 Gateway 专用 SSH identity 与 `~/.onecat` 根目录已完成
- 对应 Spec：`docs/spec/onecat-http-gateway-v1.md`
- 目标资源：独立 `Gateway`/`Route` resource document；兼容原聚合 manifest
- 计划日期：2026-07-21

本计划记录已确认 Spec 的 Go CLI 实施顺序和完成结果。真实执行已经遵循先实现 `diff`、严格校验、owner 检查和候选配置验证，再进入云端写入的顺序；验收证据见 `docs/evidence/onecat-v0.1.0-e2e-2026-07-20.md`。

## 2. 已确认技术决策

### 2.1 交付形态

- OneCat 使用 Go 实现。
- V1 交付单个 macOS 可执行文件 `onecat`。
- 首个运行目标为 `darwin/arm64`；代码结构不得阻碍后续构建 `darwin/amd64`。
- 不要求用户安装 Python、Ansible、Docker 或常驻 OneCat daemon。

### 2.2 SSH

- 使用系统 `/usr/bin/ssh`，不在 V1 自行实现 SSH 协议。
- 继承用户已有 key、SSH agent、`known_hosts` 和 host key 校验。
- 使用参数数组调用 OpenSSH，不把 manifest 值拼接进 shell 命令。
- 固定远程程序通过 stdin 传输；结构化数据使用严格编码，不执行用户提供的任意 shell。
- 不全局关闭 `StrictHostKeyChecking`，不自动删除 host key。
- `ssh.bootstrap.password_env` 只用于首次登录；密码值不进入 manifest、日志或 argv。
- 首次 apply 在 `~/.onecat/.ssh/<gateway-id>/` 生成 Gateway 专用 Ed25519 key，只把带 owner 标记和转发限制的公钥写入远端 `authorized_keys`。
- 新 key 独立复连和 `sudo -n` 验证成功后才进入 discovery；后续所有操作强制使用该 key 和 `IdentitiesOnly=yes`，不回退密码。

### 2.3 配置

- Gateway/Route resource 文件是人工期望状态 owner；每个 gateway 的 managed manifest 保存最近一次成功组合结果，供局部 apply 和 reconcile 使用。
- Go typed struct 是运行时解析模型，YAML decoder 必须启用 unknown-field failure。
- 语法校验后执行独立语义校验：资源 ID、引用、域名、端口、IP、特殊用途地址、重复 route 和 owner。
- 不引入 Viper 或第二套自动 merge 配置。

### 2.4 控制连接

- `control.address` 省略时，frpc `serverAddr` 固定使用 gateway `public.ipv4`。
- 本次测试直接使用 `8.210.253.206:7000`。
- `monshunter.local` 只保留为人工 SSH 便利别名，不进入本次 frpc 配置。
- frps TLS server name 从 gateway ID 派生为 `monshunter-edge.gateway.onecat.internal`。
- 公网 route domain `monshunter.xyz` 不参与 frpc 控制地址或内部 TLS 身份推导。

## 3. 2026-07-20 只读预检基线

本节是实施起点快照，不是持续更新的运行状态 owner。实现和交付判断必须重新读取 live state。

### 3.1 macOS

| 项目 | 当前事实 |
| --- | --- |
| 系统 | macOS 14.5，arm64 |
| Go | Go 1.24.5 darwin/arm64 |
| Xcode CLI | `/Library/Developer/CommandLineTools` |
| origin | `http://127.0.0.1:8080/` 返回 200 |
| origin Server | `nginx/1.27.5` |
| origin 首字节 | 约 3ms |
| hosts alias | `monshunter.local -> 8.210.253.206` |
| route domain 本机解析 | `monshunter.xyz -> 198.18.1.7`，属于代理 fake-IP 路径 |

SSH 三轮观测结果：

| 目标 | 观测耗时 |
| --- | --- |
| `8.210.253.206` | 约 0.30-0.46 秒 |
| `monshunter.local` | 约 5.3-5.7 秒 |
| `monshunter.xyz` | 约 6.1-6.3 秒 |

因此本次不能仅因 `/etc/hosts` 已存在就把 `monshunter.local` 当作性能等价物。公网 IP 是当前有证据支持的控制连接 owner。

### 3.2 Ubuntu gateway

| 项目 | 当前事实 |
| --- | --- |
| 系统 | Ubuntu 24.04.4 LTS |
| 架构 | x86_64 |
| systemd | 255 |
| kernel | 6.8.0-124-generic |
| SSH | 22 同时监听 IPv4/IPv6 |
| Caddy | 未安装，无 unit，无 `/etc/caddy` 或 `/var/lib/caddy` |
| frps/frpc | 未安装，无 unit，无 `/etc/frp` |
| OneCat | 无 `/etc/onecat` |
| 80/443/7000/8080 | 当前无服务监听 |
| UFW | inactive |

当前服务器没有发现 Caddy/frp owner 冲突，适合作为 from-zero 测试目标。云安全组对 80/443/7000 的开放状态必须在服务实际监听后从公网重新验证；代理/TUN 环境下本地 `nc` 的 connect 成功不能作为证据。

### 3.3 DNS

| 项目 | 当前事实 |
| --- | --- |
| 权威 NS | `ns44.domaincontrol.com` |
| 权威 A | `monshunter.xyz -> 8.210.253.206` |
| 公共递归 A | `monshunter.xyz -> 8.210.253.206` |
| AAAA | 未发现 |

公网 DNS 满足当前 Spec。macOS fake-IP 结果不用于 `DNSReady`。

### 3.4 apply 前预期失败

- `https://monshunter.xyz` 当前 TLS 握手失败。
- 使用 `--resolve monshunter.xyz:443:8.210.253.206 --noproxy '*'` 也失败。
- 这是符合当前 live state 的结果：远端尚未监听 443，也未安装 Caddy，不得记录为 OneCat 缺陷或历史 PASS。

## 4. Go 工程结构

在确认 Go module path 后建立：

```text
cmd/onecat/
  main.go
internal/
  cli/        # 命令和输出，不承载业务状态
  config/     # 严格解析和语义校验
  model/      # gateway、route、condition
  runner/     # context、超时、脱敏执行
  ssh/        # 系统 OpenSSH adapter
  probe/      # local HTTP、DNS、TCP、TLS、HTTPS
  render/     # frps、frpc、Caddy、systemd、launchd
  pki/        # gateway 内部 CA 和证书生命周期
  plan/       # desired/live diff 和执行图
  apply/      # 分阶段收敛和回滚
  state/      # 本地 secret/provenance/lock
testdata/
  config/
  render/
```

保持 package 边界服务于独立职责；实现前不得为了目录完整创建空 package。

## 5. 依赖策略

- CLI subcommand 可以使用成熟且窄范围的 Cobra；不引入 Viper。
- YAML 使用支持 strict known-fields 的稳定库。
- 证书使用 Go 标准库 `crypto/x509`、`crypto/tls` 和 `crypto/rand`。
- HTTP、DNS、TLS 和下载优先使用 Go 标准库。
- SSH 通过 `os/exec` 调用系统 OpenSSH，不引入 Go SSH server/client 实现。
- 每个依赖必须锁定版本、进入 `go.sum` 并说明不可由标准库替代的理由。
- Caddy 和 frp 版本在首个下载器实现提交中显式锁定，并验证官方 release checksum/signature；禁止 `latest`。

Go module path 已确认为 `github.com/monshunter/onecat`。当前仓库仍未配置 Git remote；这不阻塞本地实现和验证，但发布前必须配置并核对目标 remote。

## 6. 里程碑

### M0：本地只读 CLI 骨架（已完成）

交付：

- `onecat version`
- `onecat diff -f onecat.yaml`
- `onecat status -f onecat.yaml`
- 严格 manifest parser 和语义校验。
- 稳定、脱敏、可测试的文本输出和退出码。

验证：

- 正常 manifest 解析。
- unknown field、重复域名、错误 gateway、非法端口和特殊用途 IP 失败。
- `diff/status` 不写本地或远程状态。
- Go unit tests、`go vet`、格式检查通过。

### M1：当前环境 read-only discovery（已完成）

交付：

- macOS origin probe。
- direct control address probe。
- 系统 OpenSSH gateway discovery。
- Ubuntu/architecture/systemd/port/service/owner discovery。
- gateway 侧权威 DNS probe。
- `ControlReady`、`DNSReady`、`OriginReady`、`GatewayReady` conditions。

验证：

- 对当前 `onecat.yaml` 复现本计划预检事实。
- Mac fake-IP 不污染 DNSReady。
- `serverAddr` 计划值必须为 `8.210.253.206`。
- 任何输出不包含 SSH 私钥、token 或未来 PKI secret。

### M2：确定性渲染和候选验证（已完成）

交付：

- frps/frpc TOML。
- Caddyfile。
- systemd unit 和 LaunchAgent plist。
- gateway token file 引用。
- gateway 内部 CA、frps cert 和 frpc trust 配置。
- golden tests。

验证：

- 同一输入字节级稳定。
- frpc `serverAddr=8.210.253.206`。
- frpc `transport.tls.serverName=monshunter-edge.gateway.onecat.internal`。
- route domain 只出现在 HTTP Host/Caddy TLS/frp HTTP proxy 语义中。
- 候选配置分别通过对应 binary 的 `verify/validate`。

### M3：云端 gateway apply（已完成）

写入范围：

- OneCat-owned Caddy/frps binary、配置、secret、provenance 和 systemd unit。
- Caddy 持久数据目录。

顺序：

1. live owner 检查。
2. 下载固定 binary 并验证。
3. 上传临时文件。
4. 远端候选配置验证。
5. 原子替换。
6. 启动 frps，验证 7000 和内部 TLS。
7. Caddy 先保持不发布 route，等待 tunnel 预验证。

验证：

- 重复 apply 零漂移。
- 候选失败保留旧服务。
- 从 macOS 对真实公网 IP 验证 7000，不采信 TUN 下的裸 `nc` 假阳性。

### M4：macOS frpc apply 和隧道预验证（已完成）

交付：

- frpc binary、配置、token、CA trust。
- `dev.onecat.frpc.monshunter-edge` LaunchAgent。
- launchd 启动、更新、回滚和日志。
- 从 gateway 回环 8080 以 `Host: monshunter.xyz` 穿透到本地 origin 的真实请求。

验证：

- frpc 不使用 `monshunter.xyz`、`monshunter.local` 或 `transport.proxyURL` 作为默认控制路径。
- TLS server identity 验证失败时不注册 proxy。
- tunnel 预验证通过前不发布 Caddy route。

### M5：Caddy 自动 HTTPS 和公网 E2E（已完成）

交付：

- Caddy route 原子 reload。
- 自动 ACME 申请和续期 contract。
- `TLSReady`、`HTTPSReady`。
- `--resolve + --noproxy` 的直连公网 E2E。

验证顺序：

1. 真实 `monshunter.xyz` 生产证书只在最终候选全部通过后申请。
2. HTTP 到 HTTPS 跳转。
3. 证书 SAN、信任链和有效期。
4. HTTPS 到 `127.0.0.1:8080` 的完整链路。
5. WebSocket、SSE 测试。

### M6：更新与恢复（V1.0 已完成），隐式自动删除（永久不支持）

交付：

- route origin 更新。
- frpc 断开和恢复。
- apply 中断后继续收敛。
- 内部 PKI 无人值守轮换。

V1.0 当时推迟：

- 显式删除资源。
- 短期服务器 from-zero 破坏性重建演练。

origin 更新、frpc 自动恢复、服务器重启恢复和配置漂移修复已经通过真实链路验证；内部 PKI 轮换已经通过可控时间的组件测试。显式删除后来由 M7 交付；manifest 缺项触发隐式删除仍永久不支持。全新服务器破坏性演练不属于当前发布门禁。

### M7：独立资源与显式删除（已完成）

交付：

- `Gateway`/`Route` resource document 和多 YAML document strict decode。
- `apply -f` upsert：与 managed resource set 组合，输入缺项不再隐式删除。
- `delete -f`、`delete route/<id>`、gateway `--cascade`/`--purge` contract。
- gateway 基础设施与 route 配置 change plan 分离；route-only 变更不重启远端 frps。
- Caddy route 发布后的公网失败回滚，以及删除最后一条 route 时的无公网 listener 状态。
- CNAME route 的权威 DNS A/AAAA 过滤。

真实环境使用同一 gateway 上的 `monshunter.xyz -> 127.0.0.1:8080` 和 `www.monshunter.xyz -> 127.0.0.1:8083` 完成新增、双 route Ready、局部 apply 保留未声明 route、显式删除和原 route 持续可用验收。测试 route 最终已删除；`ttyysoso.shop` 因用户确认域名丢失，只保留 DNS 缺失时零修改的 fail-closed 证据。

### M8：生产多子域名闭环（已完成）

交付：

- 普通子域名的权威 zone discovery：从完整 route domain 逐级向父域查找最近 SOA，再查询完整主机名的 A/AAAA。
- origin、tunnel 和公网 HTTPS 对 `success_statuses` 采用一致的第一跳状态语义，不跟随应用重定向。
- 四个独立 Route document 的真实 E2E fixture：`test/e2e/monshunter-multi-routes.yaml`。

真实环境在同一 `monshunter-edge` 上长期保留：

- `monshunter.xyz -> 127.0.0.1:8080`
- `argocd.monshunter.xyz -> 127.0.0.1:8083`
- `ferry.monshunter.xyz -> 127.0.0.1:8080`
- `code.monshunter.xyz -> 127.0.0.1:8929`

四条 route 的 DNS、origin、tunnel、TLS、HTTPS 和 Ready condition 均为 `True`；逐 route 的 origin/public 响应体 SHA-256 一致。route-only apply 保持远端 frps PID、Caddy PID 和 frps 配置不变，重复 apply 为零变更。完整证据见 `docs/evidence/onecat-v0.2.0-multi-domain-e2e-2026-07-21.md`。

### M9：独立 Gateway apply/delete 恢复闭环（已完成）

交付：

- 独立 Gateway resource：`test/e2e/monshunter-gateway.yaml`。
- Gateway-only strict validate、status、diff 和幂等 apply。
- managed routes 为空时的真实非 purge `delete -f`。
- 删除终态验证：远端服务、unit、binary、生成配置和监听均消失，本地运行状态与 LaunchAgent 均移除。
- 恢复验证：Gateway ID、内部 PKI、token 和 Caddy 持久数据保持不变，重新 apply 后 Gateway Ready，重复 apply 为零变更。

本轮删除前后 Caddy 持久目录均为 20 个文件、168K，内容摘要保持 `e49a6b396bb5f3146f8f9dc8eae95d40ae9da7992131f64be237ba1acc219015`。重新安装后 `frps.toml`、空 Route Caddyfile、Gateway ID、CA、frps 证书和 token 哈希均与删除前一致。完整证据见 `docs/evidence/onecat-v0.2.0-gateway-lifecycle-e2e-2026-07-21.md`。

### M10：Gateway 密码 bootstrap 与统一本地根目录（已完成）

交付：

- 默认工作根目录从 macOS Application Support/Logs 分散路径统一为 `~/.onecat`；LaunchAgent plist 仍位于系统要求的 `~/Library/LaunchAgents`。
- `ssh.bootstrap.password_env` strict schema、与 `identity_file` 互斥校验及 secret 脱敏。
- Gateway 专用 Ed25519 key 的安全生成、远端 authorized key 原子幂等安装、key 复连验证和失败回滚。
- 普通 SSH 操作强制使用托管 key；每日 reconcile 不继承、不保存 bootstrap 密码。
- 普通 delete 保留 SSH identity；`--purge` 的精确 owner 撤销和本地清理。
- 当前开发机旧 OneCat 根目录做一次受控迁移；不保留两个可写状态 owner。

真实验收目标：

- Gateway `ttyysoso-edge`：`root@47.238.101.14:22`，密码变量名 `TTYYSOSO_PASS`。
- Route `ttyysoso-web`：`ttyysoso.shop -> http://127.0.0.1:8025`。
- 首次 apply 必须由密码 bootstrap 成功切换为 `~/.onecat/.ssh/ttyysoso-edge/id_ed25519`；移除命令环境中的密码后，status/diff/reconcile 等价执行和重复 apply 必须成功。
- 公网 HTTP 308、受信任 TLS、SAN、HTTPS 响应与 origin 第一跳状态/响应体一致，且重复 apply 为 `0 changed / READY`。
- 独立 Gateway/Route 普通 delete 后确认远端组件和本地运行投影消失但 identity/authorized key 保留，再 apply 恢复并重新达到 READY；不把未执行的 `--purge` 记录为 PASS。

## 7. 执行图与回滚

```text
parse -> validate -> discover -> diff
                             |
                             v
                  stage gateway candidates
                             |
                             v
                  validate gateway candidates
                             |
                             v
                  start frps + verify direct TLS
                             |
                             v
                  stage/start frpc + verify tunnel
                             |
                             v
                  reload Caddy + wait automatic TLS
                             |
                             v
                  direct public HTTPS E2E -> Ready
```

每次替换都保留同 owner 的上一个有效版本。失败恢复只作用于本次 OneCat-owned 变更，不覆盖来源不明的数据。Caddy reload、frps/frpc restart、LaunchAgent 更新分别建立独立恢复点，不宣称跨 macOS、SSH、systemd 和 ACME 的数据库式事务。

## 8. 测试分层

| 层级 | 故障模式 |
| --- | --- |
| unit | config、特殊 IP、引用、状态归并、脱敏、命令参数 |
| golden | Caddy/frp/systemd/launchd 确定性渲染 |
| local integration | Go CLI、origin、launchd、candidate verify |
| Ubuntu integration | systemd、文件权限、安装幂等、回滚 |
| ACME test | 首次签发、失败重试、续期 |
| real E2E | 真实 DNS、云服务器、frp、Caddy、TLS、macOS origin |

各层只保留覆盖不同故障模式的证据。mock、render、lint 或 binary verify 不得包装成真实 E2E。

## 9. 已解决 blocker 和当前边界

### 9.1 已解决

- Go module path 已确认为 `github.com/monshunter/onecat`。
- 实现已切换到语义分支 `feat/http-gateway-v1`。
- 与本任务不同 owner 的未跟踪 `.agents/` 和 `AGENTS.md` 保持未修改；后续提交不得将它们混入 OneCat CLI owner。

### 9.2 非 blocker

- origin 已健康。
- Ubuntu 版本和架构受支持。
- 服务器无现有 Caddy/frp owner 冲突。
- 权威 DNS A 已正确，未发现 AAAA。
- Go 工具链已安装。

## 10. 实施结论

M0-M10 已完成。当前 live managed state 包含恢复后的 `monshunter-edge`，以及通过密码 bootstrap 创建并恢复后的 `ttyysoso-edge`/`ttyysoso-web`；后者最终所有 readiness condition 为 `True`、diff 为 `UNCHANGED`、重复 apply 为零变更。`ttyysoso-edge` 的普通 cascade delete 已证明远端运行投影会消失而专用 SSH identity、owner 公钥、内部 PKI、token 与 Caddy 数据保持不变，重新 apply 全程无需密码并恢复 `READY`。完整证据见 `docs/evidence/onecat-v0.3.0-password-bootstrap-e2e-2026-07-21.md`。真实 Gateway `--purge`、ACME 故障注入、短周期续期和 from-zero rebuild 仍需独立授权与环境，不得在当前 Gateway 上伪造 PASS。
