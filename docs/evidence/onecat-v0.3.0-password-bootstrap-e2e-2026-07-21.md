# OneCat V0.3.0 Password Bootstrap E2E Evidence

## 1. 结论

2026-07-21 在 macOS arm64 本机与 Ubuntu amd64 云服务器之间完成真实闭环：OneCat 从本地环境变量 `TTYYSOSO_PASS` 读取首次登录密码，为逻辑 Gateway `ttyysoso-edge` 生成并安装专用 Ed25519 key，随后只用该 key 部署、检查、删除和恢复 `https://ttyysoso.shop`。验收结束时 Gateway/Route 均为 `READY`，公网 HTTPS 返回本地 `http://127.0.0.1:8025` 的真实响应。

密码值没有写入 manifest、managed state、LaunchAgent、日志、命令参数或本文证据。测试命令没有内联 `export`；首次 OneCat 进程直接继承本地已配置的变量，后续命令均在该变量缺失时执行。

## 2. 测试对象

- Gateway：`ttyysoso-edge`
- SSH：`root@47.238.101.14:22`
- bootstrap 变量名：`TTYYSOSO_PASS`
- Route：`ttyysoso-web`
- 公网域名：`ttyysoso.shop`
- 本地 origin：`http://127.0.0.1:8025`
- manifest：`test/e2e/ttyysoso-password-bootstrap.yaml`
- OneCat：`v0.3.0-dev`
- binary SHA-256：`871c220e12d2eff776397a85b88fb19bd83dc1b6b5fc6cdc57978310077c58c9`

## 3. 本地根目录迁移

迁移前，现有 `monshunter-edge` 状态位于 `~/Library/Application Support/OneCat`，日志位于 `~/Library/Logs/OneCat`。停止旧 LaunchAgent 后将状态一次性迁移到 `~/.onecat`，日志归并到 `~/.onecat/logs`，再用新 binary 恢复既有 Gateway。

验证结果：

- 旧工作根目录不存在，`~/.onecat` 权限为 `0700`。
- OneCat binary、cache、Gateway 投影、secret、state 和日志均从 `~/.onecat` 派生。
- `~/Library/LaunchAgents` 只保存 macOS 要求的 plist 投影，plist 中的 binary、config 和日志路径均指向 `~/.onecat`。
- `monshunter-edge` 四条既有 Route 均保持 Ready，diff 为 `UNCHANGED`，公网 HTTPS 为 `200`。
- 验证完成后删除一次性迁移备份，不保留两个可写状态 owner。

## 4. 首次密码 bootstrap

首次 apply 的关键结果：

```text
ssh/ttyysoso-edge bootstrapped
gateway/ttyysoso-edge configured
client/ttyysoso-edge configured
route/ttyysoso-web ready
Applied: 2 changed
Result: READY
```

生成 identity：

- 目录：`~/.onecat/.ssh/ttyysoso-edge`，权限 `0700`
- 私钥：`id_ed25519`，权限 `0600`
- 公钥：`id_ed25519.pub`，权限 `0644`
- 指纹：`SHA256:LkqAfa+oRkdIKAEWSYdTdv+XlYr5dNPnPHhk07qIkhE`
- 远端 owner 行：精确 1 行，且包含禁止 agent forwarding、port forwarding、PTY、user rc 和 X11 forwarding 的限制

OpenSSH verbose 证据显示客户端仅 offer 上述 identity，服务端接受后以 `publickey` 完成认证。managed manifest 只保存 `password_env: TTYYSOSO_PASS`，不保存密码或 identity 的运行时绝对路径。

## 5. 无密码稳态与无人值守 reconcile

移除 OneCat 进程环境中的密码变量后执行重复 apply：

```text
gateway/ttyysoso-edge unchanged
client/ttyysoso-edge unchanged
Applied: 0 changed
Result: READY
```

随后手工 kickstart `dev.onecat.reconcile.ttyysoso-edge`。LaunchAgent 未保存密码变量，reconcile 最终退出码为 0，日志同样为 `0 changed / READY`。本地 state、日志和 plist 的 secret-value 扫描无匹配。

## 6. 公网 HTTPS 验收

- 云服务器侧权威 DNS 查询：A 为 `47.238.101.14`，无 AAAA。
- HTTP 第一跳：`308`，Location 指向 `https://ttyysoso.shop/`。
- HTTPS：`200`；origin：`200`；两者响应均为 776 bytes。
- Mailpit 每次请求生成不同 CSP nonce；归一化 nonce 后 origin/public SHA-256 均为 `f16d841291f0c1a2af04f04e3b0ac05c11b8dba4347869bb14160f11625a8098`。
- 证书 subject：`CN=ttyysoso.shop`。
- SAN：`DNS:ttyysoso.shop`。
- issuer：Let's Encrypt `YE1`。
- 有效期：`2026-07-21 02:31:14 UTC` 至 `2026-10-19 02:31:13 UTC`。
- `Valid`、`ControlReady`、`DNSReady`、`OriginReady`、`GatewayReady`、`TunnelReady`、`TLSReady`、`HTTPSReady` 和最终 `READY` 均为 `True`。

远端 Caddy、frps 均为 active；监听 `80`、`443`、`7000` 和 loopback `8080`。Caddy、frps 与 systemd candidate 验证均通过，远端 token 和 frps key 权限均为 `0600`。

## 7. 普通删除与密钥恢复

执行显式普通删除：

```bash
onecat delete --cascade --timeout 5m gateway/ttyysoso-edge
```

```text
gateway/ttyysoso-edge deleted
gateway/ttyysoso-edge identity retained for recovery
route/ttyysoso-web deleted
```

删除后远端 Caddy/frps service、unit、binary、生成配置和 `80/443/7000/8080` 监听均消失，本地 Gateway 运行投影与对应 LaunchAgent 均消失，直接 HTTPS 请求失败。以下恢复状态保持不变：

- Gateway ID
- Gateway 专用 SSH key 与远端 owner 公钥行
- 内部 CA 与 token
- Caddy 持久目录的 8 个文件及内容摘要 `a74de8543edb1123b329caa6bab12edb54139ac5b325386588c1301d20dcd158`

在密码变量缺失时重新 apply，OneCat 仅使用保留 key 恢复 Gateway/Route 并重新达到 `READY`；key、CA、token、authorized key owner 行和 Caddy 数据摘要均未变化。再次 apply 为 `0 changed / READY`。

## 8. 仓库与证据边界

- `go test ./...`：PASS
- `make check VERSION=v0.3.0-dev`：PASS，包含 test、race、vet 和 gofmt
- `git diff --check`：PASS
- config、managed identity、OpenSSH/askpass、authorized key 安装/撤销、普通 delete 保留和 purge 清理均有自动化测试覆盖

本轮没有执行真实 `--purge`：它会撤销远端 authorized key 并删除保留 identity/Caddy 数据，需要独立明确授权。ACME 故障注入、短周期续期和全新服务器重建也未执行，因此不记录为 PASS。
