# OneCat OpenAPI Schema

[`onecat-v1alpha1.yaml`](onecat-v1alpha1.yaml) 定义当前
`onecat.dev/v1alpha1` 的 `Gateway`、`Route` resource document。统一入口为
`#/components/schemas/Resource`，也可以分别引用
`#/components/schemas/Gateway` 和 `#/components/schemas/Route`。

Schema 描述单个 resource document 的结构、必填字段、枚举、格式、默认值和
`additionalProperties: false` 约束。以下约束依赖多个 resource 或实际运行环境，仍由
`onecat validate`、`diff`、`apply` 校验：

- `Route.spec.gateway` 引用的 Gateway 必须存在；
- domain 在所有已托管 Route 中必须唯一；
- `Gateway.spec.control.address` 的 IP 或解析结果必须匹配声明的公网地址；
- `Gateway.spec.public` 地址必须是可路由公网地址；
- `ssh.identity_file` 必须解析为本地普通文件。

OpenAPI Schema 不替代 CLI 校验。提交 resource 前仍应运行：

```bash
onecat validate -f resource.yaml
```
