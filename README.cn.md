# mercurius-connect

[English](README.md) | [Русский](README.ru.md) | **中文**

> 本文由模型翻译，尚未经人工审校；如有出入，以英文版为准。

把你的机器连接到你自己的 [Mercurius](https://github.com/opencck/mercurius) 智能体。你在自己拥有的电脑或服务器上运行它；它通过
WSS 主动连接你的智能体，证明自己的密钥，核对智能体的密钥，然后让智能体在你允许的范围内在这台机器上工作。它不监听任何传入连接。

它不会做的事：隐藏自己、静默安装、提升权限、在程序中内置服务器地址或连接码、关闭 TLS 校验。

## 连接一台机器

让智能体连接一台机器。它会发给你一条适用于 Windows、Linux 或 macOS 的命令。该命令下载本程序、核对 SHA-256 后运行：

```
mercurius-connect join --server https://agent.example --server-key SHA256:... --code ...
```

连接之前，程序会显示智能体的地址和密钥并请你确认。**请核对地址**：群聊里任何人都可能发出这样的命令。之后：

```
mercurius-connect run       # 再次连接
mercurius-connect forget    # 删除这台机器的密钥
mercurius-connect version
```

代理会在这里运行 bash、CMD 或 PowerShell 命令。每条命令在运行前和结束时都会打印出来，并写入密钥旁边的
`actions.log`。如需限制，请在那里放置 `policy.json`：

```
{"shells": ["powershell"], "cwd": ["C:\\Work"], "files": ["C:\\Work"], "network": ["db.corp:5432", "10.0.0.0/8:22"]}
```

`shells` — 允许的 shell；`cwd` — 命令可以开始的文件夹；`files` — 代理可以列出、读取和写入其中文件的文件夹（默认是你的主文件夹）；`network` — 代理可以通过本机连接的地址 `主机:端口`（名称、地址或如 `10.0.0.0/8` 的网段，端口为数字或 `*`；默认不允许任何地址）。`cwd` 只限制起始文件夹：命令仍然可以读取你的用户能读取的
任何内容。没有该文件 — 允许本机所有 shell 和任意文件夹。

使用 `--screen`（用于 `join` 或 `run`）时，代理还可以查看屏幕并使用鼠标和键盘（Windows 和 Linux X11）：每个操作都会打印出来，输入 `stop` 并回车即可结束共享。不加此参数时，屏幕永远不会共享。

按 Ctrl+C 断开。密钥和设置保存在用户设置目录（`mercurius-connect/`）中，只有你能读取。代理取自 `HTTPS_PROXY` 或 `--proxy`。

## 构建

需要 Go 1.24 或更新版本，无需 C 编译器：

```
CGO_ENABLED=0 go build ./cmd/mercurius-connect
go vet ./... && go test ./...
```

发布版包含 Windows、Linux 和 macOS（amd64、arm64）的二进制文件、`SHA256SUMS` 以及构建来源证明：
`gh attestation verify mercurius-connect-linux-amd64 --repo opencck/mercurius-connect`。

协议与设计决定见 [BRIEF.md](BRIEF.md)（俄文）。

## 许可证

MIT
