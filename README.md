# mercurius-connect

**English** | [Русский](README.ru.md) | [中文](README.cn.md)

Connects your machine to your own [Mercurius](https://github.com/opencck/mercurius) agent. You run it on a computer
or server you own; it dials out to your agent over WSS, proves its key, checks the agent's key, and then lets the
agent work on the machine within what you allowed. Nothing listens for incoming connections.

What it does not do: hide, install itself silently, raise its privileges, carry a server address or a code inside
the binary, or switch off TLS checks.

## Connect a machine

Ask your agent to connect a machine. It sends you a command for Windows, Linux or macOS. The command downloads this
program, checks its SHA-256 and runs:

```
mercurius-connect join --server https://agent.example --server-key SHA256:... --code ...
```

Before connecting it shows the agent's address and key and asks you to confirm. **Check the address**: anyone can
post a command in a group chat. After that:

```
mercurius-connect run       # connect again later
mercurius-connect forget    # delete this machine's key
mercurius-connect version
```

The agent runs commands here in bash, CMD or PowerShell. Every command is printed before it runs and when it ends,
and written to `actions.log` next to the key. To limit it, put `policy.json` there:

```
{"shells": ["powershell"], "cwd": ["C:\\Work"], "files": ["C:\\Work"], "network": ["db.corp:5432", "10.0.0.0/8:22"],
 "projects": {"42": "C:\\Work\\game"}}
```

`shells` — the shells allowed; `cwd` — the folders a command may start in; `files` — the folders whose files the
agent may list, read and write (by default your home folder); `network` — the addresses `host:port` the agent may
connect to through this machine (a name, an address or a network like `10.0.0.0/8`, a port or `*`; by default none). `cwd` limits only the starting folder:
a command still reads whatever your user may. No file — every shell of this machine and any folder. `projects` — the
folder of a project of your agent on this machine, by the number of the project: it is allowed as a starting folder
and for files, and the agent works there for that project; an entry that is not a number and an existing local
folder is dropped with a line in the output.

**Working folder.** The agent starts its commands and files in the folder you start the client in, or in
`--dir <folder>` (on `join` and `run`). If it is outside `files`, it is allowed for files in this run, and the client
says so. The client tells the agent this folder and the folders of projects at each connection.

**Explorer.** In the app of your agent you can look at the working folder and the folders of projects: the tree, files,
and, when `git` 2.32+ is installed, changes, history, branches and who wrote each line. There you can also commit, discard the changes of a file, fetch,
pull and push: with the access and the name your own git has. You can edit, make, rename and delete files as well: what
is deleted goes to the recycle bin, and what the bin does not take stays. The client works only inside `files`, starts no program of
a repository, and prints when the folders are looked at, which file is sent, every edit and everything git is asked to do.
The folder of a project is also seen and edited by the members who write in that project, and the owner of the agent
looks at the working folder; files with keys, names with a dot and commits stay yours. Take the folder out of
`projects` to end it.

With `--screen` (on `join` or `run`) the agent may also see the screen and use the mouse and keyboard (Windows and
Linux X11): every action is printed, and typing `stop` and Enter ends the sharing. Without the flag the screen is
never shared.

People may look at this machine live, apart from the agent: `--watch` shows the screen (any monitor), `--listen` gives
the microphone, `--audio-system` what the computer plays (Windows; Linux with `parecord`). Who watches is printed when
it starts and ends; type `watch-off` and Enter to end it. Without these flags nobody sees or hears anything live.

With `--audio` the agent may record the microphone, 1 to 120 seconds at a time (Windows natively; Linux with
`arecord` or `parecord`; macOS with `ffmpeg` or sox `rec`): every recording is printed with its level, and typing
`audio-off` and Enter ends the sharing (`stop` ends both). Without the flag the microphone is never recorded.

The agent uses the skills in `.mercurius/skills` of the working folder and of the folders of projects; `--no-skills`
turns that off. It also uses the MCP entries of `.mcp.json` there (the format of Claude Code): the client runs each
entry itself and prints it; values of variables and headers never leave the machine; an entry with an address reaches
only a direction of the network list. `--no-mcp` turns that off.

With `--admin` (on `join` or `run`, Windows) the client asks Windows for the rights of an administrator: its own window
asks you, and the client goes on in a new window. Refuse, and it works without them and says so. The commands of the
agent, the skills and the MCP entries then have these rights too. On Linux and macOS start the client with `sudo`.

**When the link is lost,** a running command goes on: the client reconnects in seconds and the agent takes the result
(kept for 15 minutes, in memory only). Quitting the client ends the commands.

Press Ctrl+C to disconnect, or type a word and Enter while connected: `quit` (disconnect), `pause` (refuse every
request of the agent, staying connected), `resume`, `reload` (read `policy.json` again and reconnect), `screen-off`
(the same as `stop`).

The key and settings live in your user's settings folder (`mercurius-connect/`), readable by you only; `--home <folder>`
or `MERCURIUS_CONNECT_HOME` puts them, `policy.json`, `actions.log` and `link.log` (why the link was lost and when it came back) elsewhere. A proxy is taken from `HTTPS_PROXY`
or `--proxy`.

For a program that runs the client (the desktop client of Mercurius does), `--events` writes one JSON object per line
to stdout — `state`, `ready`, `exec`, `file`, `screen`, `net`, `refused`, `paused`, `error`, `notice` — and the text
for you to stderr. The protocol of these lines is in [BRIEF.md](BRIEF.md).

## Keep it running, update, remove

```
mercurius-connect autostart on [--screen] [--audio] [--watch] [--listen] [--audio-system] [--no-skills] [--no-mcp] [--dir <folder>]   # start at each login of your user (off by default)
mercurius-connect autostart status
mercurius-connect autostart off
mercurius-connect update                    # install the version your agent names
```

Autostart is a systemd user service on Linux, a launchd agent on macOS and the Run key of your user on Windows; only
this command turns it on, never the agent. It remembers the working folder (the current one, or `--dir`).
`update` downloads the binary of this system from the releases of
`opencck/mercurius-connect`, checks its SHA-256 against the one your agent names (and the build attestation when
`gh` is installed), and only then replaces the file; an older version needs `--force`. Nothing updates by itself.

To remove: `mercurius-connect autostart off`, `mercurius-connect forget`, then delete the program and its settings
folder (`mercurius-connect/` in your user's settings folder).

The binaries are not signed yet. Windows SmartScreen may say the program is from an unknown publisher: check the
SHA-256 (the agent's command does it) and choose "More info" → "Run anyway". On macOS, if Gatekeeper refuses it,
run `xattr -d com.apple.quarantine mercurius-connect` after checking the sum.

## Code signing policy

Free code signing provided by [SignPath.io](https://signpath.io), certificate by
[SignPath Foundation](https://signpath.org) (applied for; until then the binaries are not signed).

- Committers and reviewers: [owners of opencck](https://github.com/orgs/opencck/people?query=role%3Aowner)
- Approvers: [owners of opencck](https://github.com/orgs/opencck/people?query=role%3Aowner)

Only binaries built by the release workflow of this repository from a tag are signed, and each release is approved
by an approver.

Privacy policy: this program will not transfer any information to other networked systems unless specifically
requested by the user or the person installing or operating it. It connects only to the agent you name with
`--server`, and downloads an update from the releases of this repository only when you run `update`.

## Build

Go 1.24 or newer, no C compiler:

```
CGO_ENABLED=0 go build ./cmd/mercurius-connect
go vet ./... && go test ./...
```

Releases carry binaries for Windows, Linux and macOS (amd64, arm64), `SHA256SUMS` and build provenance:
`gh attestation verify mercurius-connect-linux-amd64 --repo opencck/mercurius-connect`.

The protocol and the design decisions are in [BRIEF.md](BRIEF.md) (in Russian).

## License

MIT
