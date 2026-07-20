# OneCat v0.1.0 真实环境验收记录

## 1. 范围

- 客户端：macOS 14.5 arm64。
- 本地服务：`http://127.0.0.1:8080/`。
- gateway：Ubuntu 24.04 x86_64，公网 IP `8.210.253.206`。
- 公网 route：`monshunter.xyz`。
- 控制链路：frpc 直连 `8.210.253.206:7000`，不经过本机代理域名解析。
- 验收产物：`onecat v0.1.0`，SHA-256 `51fbee4cf89cef3c77bcafe3dd135b7139b064735d28a24e8ec31aaae00c72c2`。

本记录只保留可复核的结果，不保存 token、私钥或完整运行日志。

## 2. 构建和组件门禁

以下命令在当前源码上通过：

```bash
make check VERSION=v0.1.0 OUTPUT=dist/onecat
```

覆盖范围包括普通测试、race detector、`go vet`、`gofmt`，以及真实 Caddy/frp binary 对生成配置的 `validate`/`verify`。Caddy 固定为 `2.11.3`，frp 固定为 `0.70.0`，发布资产下载后校验内置的官方 SHA-256。

## 3. 创建、更新和幂等

干净 Ubuntu 服务器上的首次 apply 成功安装并启动 Caddy、frps 和 macOS frpc，最终输出 `Result: READY`。紧接着重复 apply 为零变更。

最终 `v0.1.0` 产物升级时，只更新了本地 OneCat binary 和 reconcile 状态：

```text
gateway/monshunter-edge              unchanged
client/monshunter-edge               configured
route/monshunter-web                 ready
Applied: 1 changed
Result: READY
```

升级前后 frps PID `796`、Caddy PID `807`、frpc PID `8960` 均未变化；远端 Caddyfile 和 frps 配置哈希也未变化。再次执行同一个产物：

```text
gateway/monshunter-edge              unchanged
client/monshunter-edge               unchanged
Applied: 0 changed
Result: READY
```

将 origin 临时更新为测试服务 `127.0.0.1:18080` 后，只有 frpc 被更新，远端 Caddy/frps 未重启。测试结束后 manifest 已恢复为 `127.0.0.1:8080`，再次 apply 为零变更。

## 4. 公网链路和 TLS

`status --watch` 读取 live state 后，`Valid`、`Control`、`DNS`、`Origin`、`Gateway`、`Tunnel`、`TLS`、`HTTPS` 和 `Ready` 均为 `True`。

使用显式公网 IP、真实 SNI/Host 和禁用代理的请求结果：

```text
HTTP :80   -> 308 Location: https://monshunter.xyz/
HTTPS :443 -> HTTP/2 200
Origin     -> server: nginx/1.27.5
Proxy      -> via: 1.1 Caddy
```

公网证书：

```text
subject: CN=monshunter.xyz
issuer: Let's Encrypt YE2
SAN: DNS:monshunter.xyz
valid: 2026-07-20 13:15:21 UTC to 2026-10-18 13:15:20 UTC
SHA-256: 34:98:18:20:8A:60:F9:10:B4:BC:17:36:3D:23:C2:A1:C1:64:5C:97:A4:A7:AC:0B:CA:05:72:4A:E6:A6:E6:19
```

Caddy reload、Caddy 服务重启和 Ubuntu 整机重启后，证书指纹保持不变，公网 HTTPS 恢复为 200。Caddy 数据目录未被普通 apply 清理。

## 5. WebSocket 和 SSE

测试服务通过同一条真实公网链路完成 WebSocket upgrade、echo 和增量 SSE：

```text
WEBSOCKET_E2E_OK
SSE_E2E_OK
```

SSE 验证读取前两个事件的间隔不小于 900ms，避免把最终完整响应误报为流式通过。

## 6. 故障和恢复

- 卸载 frpc LaunchAgent 后，公网 route 返回 404；普通 apply 识别缺失的 live job，重新安装并恢复 200。
- 卸载每日 reconcile LaunchAgent 后，普通 apply 恢复该 job，frpc PID 保持不变。
- 直接终止 frpc 进程后，launchd 自动拉起新进程，未执行 apply 也恢复 200。
- 重启 frps 后，frpc 自动重连并恢复 200。
- 停止 Caddy 后，公网 HTTPS 无法连接；普通 apply 恢复服务和 200，公开证书指纹不变。
- 重启 Ubuntu 后，两个 systemd unit 自动启动，所有 condition 恢复为 `True`。
- 手工漂移 OneCat-owned Caddyfile 后，`diff` 报告 `UPDATE drift: remote:caddy_config`；apply 恢复声明状态，证书指纹不变。
- 一次真实 LaunchAgent bootstrap 错误触发了本地回滚，旧 frpc 配置和运行中 route 保持可用；修复重试后成功收敛。
- 初次部署时，真实 `frpc verify`、`frps verify` 和 Caddy 文件权限检查分别拦截过无效候选；失败发生在 route 发布前，修正后普通 apply 完成收敛。

最终产物还复跑了三条修改前失败路径：

```text
错误 DNS       -> DNSReady=False，退出码 1
不可达 origin  -> OriginReady=False，退出码 1
fake-IP 控制别名 -> ControlAddressMismatch，退出码 1
```

三次失败后，远端 PID、配置哈希和最终 `diff=UNCHANGED` 保持一致。

## 7. 当前不声称已验证的范围

- 未使用第二个 gateway 做并行多服务器 E2E；代码和 manifest 支持多个 gateway，但本记录只证明一个真实 gateway。
- 未在当前生产域名上做 ACME 故障注入或短周期续期，避免消耗 CA 限额。无人值守续期由 Caddy Automatic HTTPS 承担。
- 未销毁当前服务器做 from-zero 重建演练。
- V1.0 不提供自动删除、`--prune`、DNS/安全组修改或 SSH host key 清理。

这些项目不是本次 `v0.1.0` 的完成声明；后续要纳入发布门禁时，需要独立测试域名或测试 CA，并更新 Spec。
