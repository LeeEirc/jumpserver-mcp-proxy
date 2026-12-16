# JumpServer MCP Proxy

从 [Releases](https://github.com/LeeEirc/jumpserver-mcp-proxy/releases/latest) 下载并解压 `jms-mcp-proxy`（Windows 为 `jms-mcp-proxy.exe`）。若程序不在 PATH 中，请使用绝对路径。

将 `https://jms.example.com` 换成你的 JumpServer 站点地址，代理会自动补全 `/koko/mcp`。首次连接需 JumpServer 开启客户端动态注册（DCR），按浏览器提示登录并授权即可。

## Codex

编辑 `~/.codex/config.toml`，添加以下配置。若已有 `[mcp_servers.jumpserver-local]`，直接更新该条目。

```toml
[mcp_servers.jumpserver-local]
command = "jms-mcp-proxy"
args = ["https://jms.example.com"]
```

跳过证书验证（仅限测试环境）时，将 `args` 改为 `["https://jms.example.com", "--insecure"]`。

## WorkBuddy

编辑 `~/.workbuddy/mcp.json`。若已有 `mcpServers`，只需在其中添加 `jumpserver` 条目。保存后在 WorkBuddy 中启用该服务。

```json
{
  "mcpServers": {
    "jumpserver": {
      "type": "stdio",
      "command": "jms-mcp-proxy",
      "args": ["https://jms.example.com"]
    }
  }
}
```

跳过证书验证（仅限测试环境）时，将 `args` 改为 `["https://jms.example.com", "--insecure"]`。

---

<details>
<summary>高级证书配置（Codex 和 WorkBuddy）</summary>

在 Codex 和 WorkBuddy 中，将选项和值分别追加到 `args` 数组。私有 CA 和证书指纹均不能与 `--insecure` 同时使用。

- `--ca-cert /path/to/ca.pem` 指定私有 CA 的 PEM 文件。
- `--pin-sha256 <指纹>` 固定服务器叶证书的 SHA-256 十六进制指纹。更换证书后需更新指纹。
- 授权站点与 MCP 不同源时，用 `--issuer https://core.example.com:8443` 指定授权站点，可用 `--issuer-pin-sha256 <指纹>` 单独固定其证书。

</details>
