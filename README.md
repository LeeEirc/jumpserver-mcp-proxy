# JumpServer MCP Proxy

用本地 STDIO 将 WorkBuddy 或 Codex 接入 JumpServer。**首次连接自动打开浏览器，完成登录和授权即可。** 后续连接自动复用和刷新令牌，无需先执行 `check` 或 `login`。

从 [Releases](https://github.com/LeeEirc/jumpserver-mcp-proxy/releases/latest) 下载并解压。将下方地址换成你的 JumpServer 站点地址，代理会自动补全 `/koko/mcp`。自定义路径请填写「个人设置 → Agent / MCP」中的完整地址。若程序不在 PATH 中，请用可执行文件的绝对路径。

## WorkBuddy

打开 [WorkBuddy 的 MCP 配置](https://www.codebuddy.ai/docs/zh/workbuddy/From-Beginner-to-Expert-Guide/Function-Description/MCP-Guide)（`~/.workbuddy/mcp.json`），粘贴以下 JSON，将 `https://jms.example.com` 换成你的站点地址。若已有 `mcpServers`，只需在其中添加 `jumpserver` 条目。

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

Windows 下将 `command` 改为 `jms-mcp-proxy.exe` 或其绝对路径（如 `C:/Tools/jms-mcp-proxy.exe`）。保存后在 WorkBuddy 中启用 `jumpserver`。

也可在界面中新建本地 **STDIO** 服务，命令填 `command` 的值，参数按 `args` 的顺序每行填一项。

## Codex

在 MCP 设置中填写相同的命令和参数，也可直接执行以下命令。

```sh
codex mcp add jumpserver-local -- jms-mcp-proxy https://jms.example.com
```

## 首次授权

首次接入需 JumpServer 开启客户端动态注册（DCR）。令牌保存在系统钥匙串中，Linux 需要已解锁的 Secret Service。

请在运行代理的电脑上完成授权。若 WorkBuddy 提示重连或 Codex 暂时显示空工具列表，请先在原浏览器页面完成授权（限时 5 分钟），再重新连接。若 WorkBuddy 仍缓存旧的空列表，退出并重新打开 WorkBuddy。

若浏览器显示 `127.0.0.1` 拒绝连接，关闭旧页面，在同一台电脑的终端运行 `jms-mcp-proxy login <站点地址>`，沿用客户端的站点和证书参数。待终端提示授权已保存后重新连接。

## 私有证书

建议使用 `--ca-cert /path/to/ca.pem` 指定私有 CA。WorkBuddy 中将 `args` 改为 `["https://jms.example.com", "--ca-cert", "/path/to/ca.pem"]`，替换站点地址和证书路径。

仅限受控测试环境，若要跳过代理的 HTTPS 证书验证，在 WorkBuddy 的 `args` 中将 `"--insecure"`（或 `"-k"`）作为站点地址后的第二项。Codex 可直接使用以下命令。

```sh
codex mcp add jumpserver-local -- jms-mcp-proxy https://jms.example.com --insecure
```

跳过验证可能导致令牌和操作被拦截。浏览器仍独立校验证书。`--insecure` 不能与 CA 或证书指纹参数混用。

## 其他选项

| 参数 | 用途 |
| --- | --- |
| `--issuer https://core.example.com:8443` | 仅当授权站点与 MCP 不同源时指定 |
| `--pin-sha256 <指纹>` | 固定服务器叶证书指纹。不同源的授权站点用 `--issuer-pin-sha256` |
| `--no-browser` | 将授权链接输出到标准错误，供手动打开 |
| `--timeout 3m` | 设置单次 MCP 请求超时，默认 2 分钟 |

旧配置 `serve --url <地址>` 仍可直接使用。需要时可运行 `jms-mcp-proxy check <地址>` 检查配置、`jms-mcp-proxy login <地址>` 重新授权，或 `jms-mcp-proxy logout <地址>` 撤销授权。请沿用客户端的证书和站点参数。
