# OneCat v0.2.0 Resource Lifecycle 验收记录

## 1. 范围与最终状态

- 客户端：macOS arm64。
- gateway：`monshunter-edge`，Ubuntu 24.04 x86_64，公网 IP `8.210.253.206`。
- 保留 route：`monshunter.xyz -> 127.0.0.1:8080`。
- 可逆测试 route：`www.monshunter.xyz -> 127.0.0.1:8083`。
- 验收产物：`onecat v0.2.0`。

测试 route 在验收结束时已通过显式 `delete -f` 删除。最终 managed manifest、frpc 和 Caddyfile 只包含 `monshunter-web`；`monshunter.xyz` 所有 live condition 为 `True`，重复 apply 为零变更。

用户补充的 `ttyysoso.shop` 已确认域名丢失，不作为成功链路门禁。它的预检只用于验证 DNS 缺失时 fail closed，不写入最终状态。

## 2. Resource 和无隐式删除

独立 Route 文件：

```yaml
apiVersion: onecat.dev/v1alpha1
kind: Route
metadata:
  name: www-monshunter-web
spec:
  gateway: monshunter-edge
  domains:
    - www.monshunter.xyz
  origin:
    host: 127.0.0.1
    port: 8083
```

单独 apply 该文件时，OneCat 与 gateway managed manifest 组合出两条 route。成功后再次 apply 只声明原 route 的聚合 `onecat.yaml`：

```text
gateway/monshunter-edge              unchanged
client/monshunter-edge               unchanged
Applied: 0 changed
Result: READY
```

随后直接访问 `www.monshunter.xyz` 仍成功，证明输入文件中未出现既有 route 不会再被解释为删除。

## 3. 同 gateway 双 route 真实链路

新增测试 route 后：

```text
gateway/monshunter-edge              unchanged
client/monshunter-edge               configured
route/monshunter-web                 ready
route/www-monshunter-web             ready
Applied: 1 changed
Result: READY
```

实时状态中两条 route 的 `Valid`、`Control`、`DNS`、`Origin`、`Gateway`、`Tunnel`、`TLS`、`HTTPS`、`Ready` 均为 `True`。

四个响应体 SHA-256 证明公网 Host 分别进入正确本地 origin：

```text
local  127.0.0.1:8080   125ec85095170503fbfea85617634f7b446bdd60de846b968f60f91a90c686c2
public monshunter.xyz    125ec85095170503fbfea85617634f7b446bdd60de846b968f60f91a90c686c2
local  127.0.0.1:8083   758480686502e0901aa1e5742942c6f0669344ada20693119eb9bb8e0e87ae96
public www.monshunter.xyz 758480686502e0901aa1e5742942c6f0669344ada20693119eb9bb8e0e87ae96
```

公开证书：

```text
monshunter.xyz     issuer=Let's Encrypt YE2
SHA-256=34:98:18:20:8A:60:F9:10:B4:BC:17:36:3D:23:C2:A1:C1:64:5C:97:A4:A7:AC:0B:CA:05:72:4A:E6:A6:E6:19

www.monshunter.xyz issuer=Let's Encrypt YE1
SHA-256=FE:8C:82:6C:3E:C2:4C:E0:1C:92:F0:5A:EA:13:81:A6:4B:77:2B:A2:70:91:18:EC:D6:51:D8:1E:B0:BD:C1:A7
```

## 4. 生命周期隔离

route-only apply 前后：

```text
remote frps PID        9025 -> 9025
remote Caddy PID       9253 -> 9253
remote frps.toml SHA   bacf33f601fd58ea94062c8a4ec1f2c23ab2b09d30db9eac6cc0c415b14db1d9 -> unchanged
local frpc PID          26474 -> 75466
```

只有必须承载新 proxy 的本地 frpc 被更新；共享 frps 未重新安装或重启，Caddy 使用 reload 保持 PID。

## 5. 显式 route delete

执行：

```bash
onecat delete -f test/e2e/www-monshunter-route.yaml --timeout 5m
```

结果：

```text
gateway/monshunter-edge              unchanged
client/monshunter-edge               configured
route/monshunter-web                 ready
Applied: 1 changed
Result: READY
route/www-monshunter-web             deleted
```

删除后：

- `www.monshunter.xyz` TLS 握手失败，不再公开服务。
- `monshunter.xyz` HTTPS 保持成功，证书指纹不变。
- frps PID `9025`、Caddy PID `9253` 和 frps 配置 SHA-256 均不变。
- Caddyfile 和 managed manifest 均不再包含测试 route。
- 再次 apply 原 `onecat.yaml` 为 `Applied: 0 changed`，`diff` 为 `UNCHANGED`。

## 6. 失败路径

`ttyysoso.shop -> 127.0.0.1:8083` 预检结果：

```text
route/ttyysoso-web DNSReady=False (AuthoritativeDNSUnavailable)
```

失败前后：

```text
frps PID        9025 -> 9025
Caddy PID       9253 -> 9253
frpc PID        26474 -> 26474
frps.toml SHA   unchanged
Caddyfile SHA   unchanged
```

退出码为 1，证明 DNS 缺失在服务修改前失败关闭。

真实 CNAME route 还暴露并修复了 DNS discovery 问题：权威服务器选择改用 SOA MNAME，A/AAAA 结果只读取 answer 中对应 record type，不再把 CNAME 文本当作 IP。

## 7. 未执行范围

- 未在当前生产 gateway 上执行 gateway delete 或 `--purge`；该破坏性路径需要独立临时服务器，不能用组件测试冒充真实 E2E。
- `ttyysoso.shop` 未执行成功链路，因为用户确认域名已经丢失。
- 未修改 DNS、云安全组、SSH host key 或云服务器生命周期。
