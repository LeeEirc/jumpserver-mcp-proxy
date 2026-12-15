# JumpServer MCP Proxy

`jms-mcp-proxy` 通过本地 STDIO 让 Codex 和 WorkBuddy 接入 JumpServer MCP，自动处理 OAuth 授权和令牌刷新。

从 [Releases](https://github.com/LeeEirc/jumpserver-mcp-proxy/releases/latest) 下载对应平台的压缩包，核对 `SHA256SUMS`，解压后将可执行文件放入 PATH。macOS 选 `darwin`，Apple 芯片选 `arm64`，Intel 或 AMD 64 位选 `amd64`。

## 1. 登录

将下方地址替换为 JumpServer「个人设置 → Agent / MCP」中的完整地址。首次登录需启用客户端自动注册（DCR）。

```sh
jms-mcp-proxy check --url https://jms.example.com/koko/mcp
jms-mcp-proxy login --url https://jms.example.com/koko/mcp
```

在浏览器完成授权。令牌保存在系统钥匙串中。Linux 需要已解锁的 Secret Service。

## 2. 配置客户端

### Codex

```sh
codex mcp add jumpserver-local -- jms-mcp-proxy serve --url https://jms.example.com/koko/mcp
```

### WorkBuddy

新建本地 STDIO 服务。命令填 `jms-mcp-proxy` 或可执行文件的绝对路径，以下参数每行填一项。

```text
serve
--url
https://jms.example.com/koko/mcp
```

## 私有证书与常用参数

**登录和启动时使用相同的地址与证书参数。** 私有 CA 用 `--ca-cert`。手动运行 `login`，由客户端启动 `serve`。

```sh
jms-mcp-proxy login --url https://jms.example.com/koko/mcp --ca-cert /etc/jms/ca.pem
jms-mcp-proxy serve --url https://jms.example.com/koko/mcp --ca-cert /etc/jms/ca.pem
```

受控测试环境可用 `--insecure`（简写 `-k`）跳过代理的 HTTPS 证书验证。此时令牌和操作可能被拦截，浏览器仍独立校验证书。

```sh
jms-mcp-proxy login --url https://jms.example.com/koko/mcp --insecure
codex mcp add jumpserver-local -- jms-mcp-proxy serve --url https://jms.example.com/koko/mcp --insecure
```

WorkBuddy 在参数列表末尾追加 `--insecure`。不要与 CA 或指纹参数混用。

| 用法 | 作用 |
| --- | --- |
| `--issuer https://core.example.com:8443` | 授权站点与 MCP 不同源时，填写 JumpServer 网站地址的协议、主机和端口 |
| `--pin-sha256 <指纹>` | 仅信任指定的服务器叶证书。不同源的授权站点用 `--issuer-pin-sha256` |
| `login --no-browser` | 打印授权链接，手动打开 |
| `serve --timeout 3m` | 设置单次 MCP 请求超时，默认 2 分钟。省略子命令时默认运行 `serve` |
| `jms-mcp-proxy logout --url https://jms.example.com/koko/mcp` | 撤销授权并清除本地令牌。追加 `--forget-client` 可清除客户端 ID |
