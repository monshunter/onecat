# OneCat v0.2.0 Gateway 生命周期验收记录

## 1. 范围与安全边界

- 客户端：macOS arm64。
- gateway：`monshunter-edge`，Ubuntu 24.04 x86_64，公网 IP `8.210.253.206`。
- 验收二进制：`onecat v0.2.0`。
- resource：`test/e2e/monshunter-gateway.yaml`。
- 验收序列：幂等 apply → 非 purge delete → 删除终态验证 → apply 恢复 → 幂等复核。

执行前 managed state 的 `routes` 为空，因此本次 Gateway 删除不需要 cascade，也不删除任何仍受管的 Route。未执行 `--purge`；Gateway identity、内部 PKI、token 和 Caddy 持久数据必须保留并用于恢复。

旧聚合 `onecat.yaml` 仍声明已经不在 managed state 中的 `monshunter-web`，因此没有用作本次 Gateway 生命周期输入。

## 2. 删除前基线与幂等 apply

独立 resource 通过 strict validate：

```text
resources valid: 1 declared gateway(s), 0 declared route(s); 1 composed gateway(s), 0 composed route(s)
```

Gateway-only status：

```text
gateway/monshunter-edge GatewayReady=True (ComponentsReady)
gateway/monshunter-edge ControlReady=True
gateway/monshunter-edge TunnelReady=True
gateway/monshunter-edge TLSReady=True
gateway/monshunter-edge HTTPSReady=True
```

首次 apply 已是期望状态：

```text
gateway/monshunter-edge              unchanged
client/monshunter-edge               unchanged
Applied: 0 changed
Result: READY
```

删除前远端锚点：

```text
frps PID            9025
Caddy PID           9253
frps.toml SHA       bacf33f601fd58ea94062c8a4ec1f2c23ab2b09d30db9eac6cc0c415b14db1d9
Caddyfile SHA       4c94c6fc394ac5ac2fe1e8afb7c1e545c62a42be29e56e6bb377c33b8434a668
gateway-id SHA      15bc1dcbac59fed71533bc6c32da383e235ca5e6ecb21b56116efcd9e14c2145
CA SHA              b2702866aaf67a8bdf2d8238a1a87e3198e91cda4c4f9f751ccfc65e10ec1b83
frps certificate SHA 1bfa2de35fafc0afcc743e07ab2112a12bffc124ac7525111822ee7472a0b261
token SHA           a806bafc7b497d594bb4b39b30bab9e342305f3f35e8e50adbfb40af6f56872e
Caddy storage       20 files, 168K
Caddy storage SHA   e49a6b396bb5f3146f8f9dc8eae95d40ae9da7992131f64be237ba1acc219015
```

## 3. 非 purge delete 与删除终态

执行：

```bash
onecat delete -f test/e2e/monshunter-gateway.yaml --timeout 5m
```

结果：

```text
gateway/monshunter-edge              deleted
gateway/monshunter-edge identity     retained for recovery
```

远端删除终态：

- `onecat-frps`、`onecat-caddy` 均为 inactive，unit 为 not-found。
- `/usr/local/lib/onecat`、生成的 Caddyfile、frps 配置和 provenance 均不存在。
- 80、443、7000、8080 均无 OneCat listener。
- `onecat` 系统用户、Gateway ID、CA、frps 证书和 token 仍存在，哈希与删除前一致。
- Caddy storage 仍为 20 个文件、168K，整体摘要与删除前一致。

本地删除终态：

- frpc/reconcile LaunchAgent 均已卸载并删除。
- frpc 配置、managed manifest 和 provenance 均不存在。
- CA、frps 证书、frps key、Gateway CA key 和 token 均保留；公开材料与 token 哈希和删除前一致。

只读 status 准确报告：

```text
gateway/monshunter-edge GatewayReady=False (ComponentsAbsent)
gateway/monshunter-edge ControlReady=False
```

## 4. apply 恢复

使用同一 resource 重新 apply：

```text
gateway/monshunter-edge              configured
client/monshunter-edge               configured
Applied: 2 changed
Result: READY
```

恢复后：

- `onecat-frps`、`onecat-caddy` 均为 active + enabled。
- frps 监听公网 7000 和回环 8080；route 集合为空，因此没有 80/443 listener。
- Gateway ID、CA、frps 证书、token、frps.toml 和空 Route Caddyfile 哈希全部与删除前一致。
- Caddy storage 仍为 20 个文件、168K，整体摘要仍为 `e49a6b396bb5f3146f8f9dc8eae95d40ae9da7992131f64be237ba1acc219015`。
- 本地 installed OneCat SHA-256 与本次 `dist/onecat` 完全一致。
- managed manifest 恢复为一个 `monshunter-edge` Gateway 和 `routes: {}`。

实时复核：

```text
gateway/monshunter-edge GatewayReady=True (ComponentsReady)
gateway/monshunter-edge ControlReady=True
gateway/monshunter-edge TunnelReady=True
gateway/monshunter-edge TLSReady=True
gateway/monshunter-edge HTTPSReady=True

gateway/monshunter-edge UNCHANGED desired files and managed live state match
```

紧接着重复 apply：

```text
gateway/monshunter-edge              unchanged
client/monshunter-edge               unchanged
Applied: 0 changed
Result: READY
```

## 5. 最终状态与未执行范围

- 最终状态已恢复为 Ready 的独立 `monshunter-edge` Gateway，managed routes 为空。
- 未执行 `--cascade`，因为删除前没有 managed Route。
- 未执行 `--purge`，因此不能把 identity/Caddy 数据清理路径记录为真实 PASS。
- 未执行新服务器 from-zero 重建、ACME 重新签发或公网 Route 恢复；这些不是本次 Gateway-only 生命周期验收范围。
- 未修改 DNS、云安全组、SSH host key 或云服务器生命周期。
