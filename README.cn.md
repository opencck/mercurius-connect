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

智能体会在这里运行 bash、CMD 或 PowerShell 命令。每条命令在运行前和结束时都会打印出来，并写入密钥旁边的
`actions.log`。如需限制，请在那里放置 `policy.json`：

```
{"shells": ["powershell"], "cwd": ["C:\\Work"], "files": ["C:\\Work"], "network": ["db.corp:5432", "10.0.0.0/8:22"],
 "projects": {"42": "C:\\Work\\game"}}
```

`shells` — 允许的 shell；`cwd` — 命令可以开始的文件夹；`files` — 智能体可以列出、读取和写入其中文件的文件夹（默认是你的主文件夹）；`network` — 智能体可以通过本机连接的地址 `主机:端口`（名称、地址或如 `10.0.0.0/8` 的网段，端口为数字或 `*`；默认不允许任何地址）。`cwd` 只限制起始文件夹：命令仍然可以读取你的用户能读取的
任何内容。没有该文件 — 允许本机所有 shell 和任意文件夹。`projects` — 按项目编号列出你的智能体的项目在本机上的文件夹：它被允许作为起始文件夹和文件文件夹，智能体为该项目在其中工作；键不是编号或路径不是现有本地文件夹的条目会被丢弃，并在输出中说明。

**工作文件夹。** 智能体在你启动客户端时所在的文件夹中（或在 `--dir <文件夹>` 中，用于 `join` 和 `run`）开始命令和文件操作。如果它不在 `files` 之内，客户端会在本次运行中允许它用于文件，并说明这一点。客户端在每次连接时把这个文件夹和各项目的文件夹告诉智能体。

**文件浏览器。** 在智能体的应用中可以查看工作文件夹和各项目的文件夹：目录树、文件，以及安装了 `git` 2.32+ 时的更改、历史、分支以及每行的作者。在那里还可以提交、放弃文件的更改、获取、拉取和推送：使用你自己的 git 的访问凭据和姓名。也可以编辑、新建、重命名和删除文件：删除的内容进入回收站，回收站不接收的保持不动。每次编辑都会打印出来。客户端只在 `files` 之内工作，不启动仓库中的任何程序，并会打印文件夹被查看、发送了哪个文件以及要求 git 做的每件事。项目文件夹也可由在该项目中有写入权限的成员查看和编辑，工作文件夹可由智能体所有者查看；含密钥的文件、名称以点开头的文件和提交仍只属于你。若要停止，请从 `projects` 中移除该文件夹。

使用 `--screen`（用于 `join` 或 `run`）时，智能体还可以查看屏幕并使用鼠标和键盘（Windows 和 Linux X11）：每个操作都会打印出来，输入 `stop` 并回车即可结束共享。不加此参数时，屏幕永远不会共享。

人们可以实时查看这台机器，与智能体分开：`--watch` 显示屏幕（任意显示器），`--listen` 提供麦克风，`--audio-system` 提供电脑正在播放的声音（Windows；Linux 需要 `parecord`）。谁在观看会在开始和结束时打印出来；输入 `watch-off` 并回车即可结束。不加这些参数时，没有人能实时看到或听到任何内容。

使用 `--audio` 时，智能体可以录制麦克风，每次 1 到 120 秒（Windows 原生支持；Linux 需要 `arecord` 或 `parecord`；macOS 需要 `ffmpeg` 或 sox 的 `rec`）：每次录音都会连同音量一起打印出来，输入 `audio-off` 并回车即可结束共享（`stop` 同时结束屏幕和麦克风）。不加此参数时，麦克风永远不会被录制。

智能体会使用工作目录和项目目录中 `.mercurius/skills` 里的技能；`--no-skills` 可将其关闭。它还会使用那里 `.mcp.json`（Claude Code 格式）中的 MCP 条目：客户端自行运行每个条目并打印出来，变量和请求头的值不会离开本机，带地址的条目只能访问网络列表中的方向。`--no-mcp` 可将其关闭。

使用 `--admin`（用于 `join` 或 `run`，Windows）时，客户端向 Windows 请求管理员权限：由 Windows 自己的窗口询问你，客户端随后在新窗口中继续。如果拒绝，它会在没有该权限的情况下工作并说明。智能体的命令、技能和 MCP 条目也将拥有这些权限。在 Linux 和 macOS 上请用 `sudo` 启动客户端。

**连接中断时，** 正在运行的命令会继续：客户端在几秒内重新连接，智能体取回结果（保留 15 分钟，仅在内存中）。退出客户端会结束这些命令。

按 Ctrl+C 断开。连接期间也可以输入一个词并回车：`quit`（断开）、`pause`（拒绝智能体的所有请求，但保持连接）、`resume`、`reload`（重新读取 `policy.json` 并重新连接）、`screen-off`（与 `stop` 相同）。

密钥和设置保存在用户设置目录（`mercurius-connect/`）中，只有你能读取；`--home <文件夹>` 或 `MERCURIUS_CONNECT_HOME` 可以把它们以及 `policy.json`、`actions.log` 和 `link.log`（断连原因与恢复时间）放到别处。代理取自 `HTTPS_PROXY` 或 `--proxy`。

对于运行客户端的程序（Mercurius 桌面客户端就是这样做的），`--events` 会向 stdout 每行写一个 JSON 对象 — `state`、`ready`、`exec`、`file`、`screen`、`net`、`refused`、`paused`、`error`、`notice` — 给你看的文字则写到 stderr。这些行的协议见 [BRIEF.md](BRIEF.md)。

## 保持运行、更新、移除

```
mercurius-connect autostart on [--screen] [--audio] [--watch] [--listen] [--audio-system] [--no-skills] [--no-mcp] [--dir <文件夹>]   # 每次你的用户登录时启动（默认关闭）
mercurius-connect autostart status
mercurius-connect autostart off
mercurius-connect update                    # 安装智能体指定的版本
```

自动启动在 Linux 上是 systemd 用户服务，在 macOS 上是 launchd 的 LaunchAgent，在 Windows 上是当前用户的 Run 键；只有这条命令能开启它，智能体永远不能。它会记住工作文件夹（当前文件夹或 `--dir`）。`update` 从 `opencck/mercurius-connect` 的发布中下载本系统的二进制文件，用智能体指定的 SHA-256 校验（安装了 `gh` 时还会校验构建证明），之后才替换文件；安装更旧的版本需要 `--force`。不会自动更新。

移除：`mercurius-connect autostart off`、`mercurius-connect forget`，然后删除程序及其设置目录（用户设置目录中的 `mercurius-connect/`）。

二进制文件目前尚未签名。Windows SmartScreen 可能提示发布者未知：请核对 SHA-256（智能体发来的命令会做这件事），然后选择“更多信息”→“仍要运行”。在 macOS 上，如果 Gatekeeper 拒绝运行，请在核对校验和后执行 `xattr -d com.apple.quarantine mercurius-connect`。

## Code signing policy（代码签名政策）

Free code signing provided by [SignPath.io](https://signpath.io), certificate by
[SignPath Foundation](https://signpath.org) — 由 SignPath.io 免费提供代码签名，证书由 SignPath Foundation 颁发（已申请；获批前二进制文件未签名）。

- Committers and reviewers: [owners of opencck](https://github.com/orgs/opencck/people?query=role%3Aowner)
- Approvers: [owners of opencck](https://github.com/orgs/opencck/people?query=role%3Aowner)

只有本仓库发布工作流按标签构建的二进制文件才会被签名，每次发布都需批准者确认。

隐私政策：除非用户或安装、运行本程序的人明确要求，本程序不会向其他网络系统传输任何信息。它只连接你通过 `--server` 指定的智能体，并且只在你运行 `update` 时从本仓库的发布中下载更新。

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
