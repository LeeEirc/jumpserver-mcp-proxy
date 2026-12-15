# JumpServer MCP Proxy

`jms-mcp-proxy` 让 Codex、WorkBuddy 等本地 MCP 客户端通过 STDIO 访问自建 JumpServer。代理直接连接现有的 Koko 和 Core，支持私有 CA、固定证书指纹，以及显式跳过 HTTPS 证书校验。无需修改 JumpServer 或启动常驻网关。

## 下载与安装

从 [GitHub Releases](https://github.com/LeeEirc/jumpserver-mcp-proxy/releases/latest) 下载对应平台的压缩包及 `SHA256SUMS`。核对压缩包的 SHA-256 后解压，将可执行文件放到固定目录，运行 `jms-mcp-proxy --version` 确认版本。未配置 PATH 时请使用可执行文件的完整路径。

| 平台 | Intel / AMD 64 位 | ARM 64 位 |
| --- | --- | --- |
| macOS | `darwin-amd64.tar.gz` | `darwin-arm64.tar.gz`（Apple 芯片） |
| Linux | `linux-amd64.tar.gz` | `linux-arm64.tar.gz` |
| Windows | `windows-amd64.zip` | `windows-arm64.zip` |

也可使用 Go 1.26 或更高版本从源码构建。macOS 和 Linux 运行 `go build -o jms-mcp-proxy .`，Windows 运行 `go build -o jms-mcp-proxy.exe .`。

## 接入

以下命令中的 `<MCP地址>` 要替换成个人设置中复制的完整 HTTPS 地址，保留路径和端口，去掉占位符的尖括号。

1. 在 JumpServer 开启 MCP。首次登记需要启用客户端自动注册（DCR）。确保当前用户已解锁系统钥匙串。
2. 用 `jms-mcp-proxy check --url <MCP地址>` 检查 MCP 和 OAuth 发现。此命令不登记客户端、不读取令牌、不调用资产工具。
3. 运行 `jms-mcp-proxy login --url <MCP地址>`，在浏览器完成登录、MFA 和授权。浏览器需能访问运行代理这台电脑的 `127.0.0.1` 随机端口。加 `--no-browser` 可手动打开终端提供的授权链接。链接仅供本人使用，五分钟内完成授权。
4. 按下表配置客户端，重新加载并核对工具列表。客户端通过本地进程接入，授权由代理管理。

| 客户端 | 配置 |
| --- | --- |
| Codex | 运行 `codex mcp add jumpserver-local -- <代理绝对路径> --url <MCP地址>`。路径含空格时加引号。 |
| WorkBuddy | 新建本地 STDIO MCP 服务。命令填代理的绝对路径，参数依次填 `--url` 和完整 MCP 地址。每个参数单独一项。 |

### 直接跳过证书验证

**仅在受控环境显式启用。** 加上 `--insecure` 或 `-k` 后，代理仍使用 HTTPS，但无法确认对端身份。中间人可能截获令牌、读取或篡改资产操作。该选项同时影响代理发出的 MCP 请求、OAuth 发现、注册、令牌交换、刷新和撤销。浏览器独立验证登录页证书，系统和其他应用的设置保持不变。

| 操作 | 命令或参数 |
| --- | --- |
| 检查 | `jms-mcp-proxy check --url <MCP地址> --insecure` |
| 授权 | `jms-mcp-proxy login --url <MCP地址> --insecure` |
| Codex | `codex mcp add jumpserver-local -- <代理绝对路径> --url <MCP地址> --insecure` |
| WorkBuddy | 在 STDIO 参数列表末尾增加单独一项 `--insecure` |
| 退出 | `jms-mcp-proxy logout --url <MCP地址> --insecure` |

### 证书与站点选项

默认使用系统信任库并验证证书链、有效期和主机名。优先修复过期证书。私有 CA 或固定证书可用以下选项。

| 选项 | 用途 |
| --- | --- |
| `--ca-cert <PEM文件>` | 在系统信任库基础上加载内部 CA，建议填绝对路径。 |
| `--pin-sha256 <指纹>` | 仅接受与指纹完全一致的服务器叶证书，替代该站点常规证书链、主机名和有效期校验。使用管理员通过可信渠道提供的 SHA-256 十六进制指纹，可含冒号。换证后需更新。 |
| `--issuer <站点源>` | 当授权网站与 MCP 不同源时指定。使用 JumpServer 网站地址的 HTTPS 协议、主机及端口，省略路径和末尾斜杠。 |
| `--issuer-pin-sha256 <指纹>` | 单独固定不同源授权站点的叶证书。同源时沿用 MCP 指纹。 |
| `--timeout <时长>` | MCP 单次请求超时，默认 `2m`。 |

`--insecure` 与 CA、指纹选项互斥。**检查、登录、客户端启动和退出需使用相同的地址和证书选项。** 地址、授权源、CA 文件内容或信任策略改变后，代理不会复用旧凭据。

## 授权和故障排查

- 代理使用 OAuth 授权码与 PKCE S256，申请 `agent:access`，绑定原始 MCP 地址。客户端 ID 和令牌保存在 macOS 钥匙串、Windows 凭据管理器或 Linux Secret Service 中。Linux 需要可用的 D-Bus 用户会话和已解锁的密钥环。代理不会回退到明文令牌文件。
- 同一系统用户、同一配置的多个客户端共用授权。代理自动刷新令牌，JumpServer 授权到期或被撤销后需重新登录。切换账号前先执行 `logout`。它会请求服务端撤销令牌并清除本地令牌，保留客户端 ID。撤销失败时请在 JumpServer 个人设置中核对授权。
- 如果管理员已删除注册，运行 `logout` 并加上 `--forget-client` 清除本地客户端 ID，再执行 `login`。重新登记需要 DCR。
- 发现接口返回 404 时，检查 `MCP_PUBLIC_URL`、`SITE_URL`，以及 Web 入口对 `/koko/mcp/.well-known/oauth-protected-resource` 和 `/.well-known/oauth-authorization-server` 的转发。代理不会跟随 HTTP 重定向。
- 代理只转发 Koko 无状态 Streamable HTTP 的 JSON 请求和响应。每条 STDIO 消息只提交一次，不自动重放失败的操作。提交后连接中断时请先查询执行状态。独立文件字节流接口和通用 SSE 服务不在转发范围内。

## 自动发布

[GitHub Actions](https://github.com/LeeEirc/jumpserver-mcp-proxy/actions/workflows/ci.yml) 在 PR 和 `main` 推送时检查依赖、运行 `go vet` 和竞态测试。推送形如 `vX.Y.Z` 的版本标签后，测试通过才会构建六个平台的安装包并发布 Release。使用附注标签时，标签说明会用作发布说明。
