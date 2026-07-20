# OneCat v0.2.0 多域名闭环验收记录

## 1. 范围与最终状态

- 客户端：macOS arm64。
- gateway：`monshunter-edge`，Ubuntu 24.04 x86_64，公网 IP `8.210.253.206`。
- 验收二进制：`onecat v0.2.0`。
- resource fixture：`test/e2e/monshunter-multi-routes.yaml`。

最终 managed resource set 长期保留四条 route：

| Route | 公网域名 | 本地 origin | 第一跳状态 |
| --- | --- | --- | --- |
| `monshunter-web` | `monshunter.xyz` | `127.0.0.1:8080` | 200 |
| `monshunter-argocd` | `argocd.monshunter.xyz` | `127.0.0.1:8083` | 200 |
| `monshunter-ferry` | `ferry.monshunter.xyz` | `127.0.0.1:8080` | 200 |
| `monshunter-code` | `code.monshunter.xyz` | `127.0.0.1:8929` | 302 |

`ttyysoso.shop` 按用户要求忽略，不属于本次成功链路或最终 managed state。

## 2. Preflight 与实现修复

从 gateway 直接查询权威服务器 `ns43.domaincontrol.com`，四个域名的 A 均为 `8.210.253.206`，没有 AAAA。macOS resolver 返回的 `198.18.x.x` fake-IP 未作为 DNSReady 证据。

首次多子域名 `diff` 暴露了两个真实实现问题：

1. discovery 直接查询完整 route domain 的 SOA，导致普通子域名错误报告 `AuthoritativeDNSUnavailable`。修复后从完整域名逐级向父域查找最近 SOA zone，再向权威服务器查询完整域名 A/AAAA。
2. origin 和公网 HTTPS 探针自动跟随应用重定向，tunnel 探针不跟随，导致 `code` 的同一 `success_statuses` 被解释为 200 和 302。修复后三层都检查声明 path 的第一跳状态。

修复后真实 preflight：

```text
route/monshunter-argocd DNSReady=True OriginReady=True HTTP 200
route/monshunter-code   DNSReady=True OriginReady=True HTTP 302
route/monshunter-ferry  DNSReady=True OriginReady=True HTTP 200
route/monshunter-web    DNSReady=True OriginReady=True HTTP 200
```

## 3. 失败恢复证据

第一轮 apply 使用旧的重定向语义，候选 frpc 已加载四条 route 后，tunnel probe 对 `code.monshunter.xyz` 得到 302 而声明只接受 200：

```text
TUNNEL_ROUTE_FAILED: context deadline exceeded:
SSH script failed: tunnel returned HTTP 302 for code.monshunter.xyz
```

超时退出后，本地 frpc 配置自动恢复为原 `monshunter-web` 单 route，managed manifest 未写入候选；远端状态保持：

```text
frps PID        9025 -> 9025
Caddy PID       9253 -> 9253
frps.toml SHA   bacf33f601fd58ea94062c8a4ec1f2c23ab2b09d30db9eac6cc0c415b14db1d9 -> unchanged
Caddyfile SHA   0452fb652839967bc7d249f45d3593a7f609454432b28d4cd3a76f1898d6c1eb -> unchanged
```

这证明 tunnel 预验证失败不会发布 Caddy route，且本地候选能够恢复。

## 4. 成功 apply 与实时 conditions

使用一致的第一跳状态语义重新 apply：

```text
gateway/monshunter-edge              unchanged
client/monshunter-edge               configured
route/monshunter-argocd              ready
route/monshunter-code                ready
route/monshunter-ferry               ready
route/monshunter-web                 ready
Applied: 1 changed
Result: READY
```

随后 `status` 中四条 route 的 `Valid`、`Control`、`DNS`、`Origin`、`Gateway`、`Tunnel`、`TLS`、`HTTPS` 和 `Ready` 全部为 `True`。`diff` 中 gateway 和四条 route 全部为 `UNCHANGED`。

## 5. 公网内容映射

所有请求均使用 `--noproxy '*'` 和 `--resolve <domain>:443:8.210.253.206` 直连公网 IP，并为 origin 请求显式保留相同 Host。第一跳响应体逐字节一致：

| Route | origin/public 状态 | 字节数 | origin/public SHA-256 |
| --- | --- | --- | --- |
| `monshunter-web` | 200 / 200 | 556 | `125ec85095170503fbfea85617634f7b446bdd60de846b968f60f91a90c686c2` |
| `monshunter-argocd` | 200 / 200 | 788 | `758480686502e0901aa1e5742942c6f0669344ada20693119eb9bb8e0e87ae96` |
| `monshunter-ferry` | 200 / 200 | 556 | `125ec85095170503fbfea85617634f7b446bdd60de846b968f60f91a90c686c2` |
| `monshunter-code` | 302 / 302 | 106 | `e03304870e41532f99959aae82273fa54fac3cb35dfb2d70465b6fdc645ec4b0` |

`code` 的 origin/public `Location` 都是 `http://code.monshunter.xyz/users/sign_in`，说明 OneCat 保留了应用响应。Caddy 会把该 HTTP 请求再次 308 到 HTTPS；若希望消除这个额外跳转，应由 GitLab owner 将外部 URL 配置为 `https://code.monshunter.xyz`，不应由 OneCat 改写应用 Location。

## 6. HTTP redirect 与公开证书

四个域名的 HTTP 都返回 308，并分别跳转到自身 HTTPS URL。公开证书均由 Let's Encrypt 签发，SAN 精确包含目标域名：

```text
monshunter.xyz
  expires=2026-10-18T13:15:20Z
  SHA-256=34:98:18:20:8A:60:F9:10:B4:BC:17:36:3D:23:C2:A1:C1:64:5C:97:A4:A7:AC:0B:CA:05:72:4A:E6:A6:E6:19

argocd.monshunter.xyz
  expires=2026-10-18T15:35:30Z
  SHA-256=71:A6:F9:F4:A9:3D:51:6E:7D:58:1B:4B:8E:AC:B2:17:9B:9E:00:FA:9B:F6:95:B5:92:38:18:D1:CA:09:89:7E

ferry.monshunter.xyz
  expires=2026-10-18T15:35:30Z
  SHA-256=5D:28:7C:39:12:E0:61:02:93:3C:86:44:EA:E2:F5:CE:67:81:F8:90:6A:F5:91:B1:DB:B3:00:20:CB:31:A3:63

code.monshunter.xyz
  expires=2026-10-18T15:35:29Z
  SHA-256=7B:C9:07:32:E6:FC:F7:1D:73:7C:AF:66:40:42:F6:AF:00:52:48:8F:C0:1F:45:FD:D1:83:7F:71:81:E3:02:C9
```

## 7. 生命周期隔离与幂等

route-only apply 前后：

```text
remote frps PID        9025 -> 9025
remote Caddy PID       9253 -> 9253
remote frps.toml SHA   bacf33f601fd58ea94062c8a4ec1f2c23ab2b09d30db9eac6cc0c415b14db1d9 -> unchanged
remote Caddyfile SHA   0452fb652839967bc7d249f45d3593a7f609454432b28d4cd3a76f1898d6c1eb -> 178244c37be435b29ccc6ef03ad5d7c035b778d93777d62cc9ba1936ddb8313f
```

frps 和 Caddy 共享进程未重启；Caddy 使用 reload 接收多域名配置，本地 frpc 按完整 route 集合更新。紧接着重复 apply：

```text
gateway/monshunter-edge              unchanged
client/monshunter-edge               unchanged
Applied: 0 changed
Result: READY
```

## 8. 未执行范围

- 四条 route 是本次要求的长期 managed state，验收结束后未删除。
- 未修改 DNS、云安全组、SSH host key、GitLab 外部 URL 或云服务器生命周期。
- 未在当前生产 gateway 上执行 gateway delete、`--cascade` 或 `--purge`。
