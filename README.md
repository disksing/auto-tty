# auto-tty

[English README](./README_EN.md)

auto-tty 是一个用 Go 写的 TUI 终端协作工具：在同一个 PTY 终端里，你可以让 AI 通过“按键”来操作 shell / `vi` 等交互式程序，也可以随时自己接管。

## 运行模式

- **CONTROL**：你在输入框里描述目标，AI 会直接操作终端来完成任务。
- **OBSERVE**：你自己操作终端，AI 会接收终端输出并给出建议/下一步。
- **STEALTH**：你自己操作终端，但终端输出不会发送给 AI（适合处理敏感信息）。

## 功能

- 基于 PTY 的真实交互式 shell（默认 `bash`，可配置）
- TUI 界面：PTY 区 / Messages 区 / 输入区 / 状态栏
- OpenAI-compatible Chat Completions（支持自定义 `base_url` / `request_headers`）
- 可选 JSONL 消息日志（便于回放/排查）

## 环境要求

- Go 1.22+
- 一个 **OpenAI 兼容接口** 的 API Key（例如 OpenAI、Kimi 等）

## 安装

直接安装（无需 clone 代码）：

```bash
go install github.com/disksing/auto-tty/cmd/auto-tty@latest
```

### 可执行文件安装到哪里？

`go install` 会把二进制安装到以下位置之一：

- 如果设置了 `GOBIN`：`$GOBIN/auto-tty`
- 否则：`$(go env GOPATH)/bin/auto-tty`（通常是 `~/go/bin/auto-tty`）

可以用下面的命令确认安装目录以及是否已在 `PATH` 中：

```bash
go env GOBIN
go env GOPATH
which auto-tty
```

如果 `which auto-tty` 找不到，说明安装目录还没加入 `PATH`。你可以：

- 把 `$(go env GOPATH)/bin`（或你的 `GOBIN`）加到 `PATH`（例如写入 `~/.zshrc` / `~/.bashrc`）；或
- 手动把二进制拷贝到一个已在 `PATH` 中的目录（例如 `/usr/local/bin`、`/opt/homebrew/bin`）。

## 快速开始

第一次运行时，如果配置文件不存在，程序会自动创建配置目录并写入模板，然后退出：

```bash
auto-tty

# Config file created: ~/.auto-tty/config.toml
```

编辑 `~/.auto-tty/config.toml`，填入你的 `[openai].api_key` 等配置后，再次运行即可：

```bash
auto-tty
```

使用自定义配置目录（默认是 `~/.auto-tty`）：

```bash
auto-tty -c ./my-config
```

## 配置

以下示例与程序生成的模板一致：

```toml
[terminal]
# shell = "bash"

[openai]
api_key = "sk-xxxx"
base_url = "https://api.openai.com"
model = "gpt-4o-mini"
# context_token_limit = 32000

[openai.request_headers]
"HTTP-Referer" = "https://example.com"
"X-Title" = "auto-tty"

[logging]
# message_log_file = "messages.log"
```

说明：

- `terminal.shell`：启动的交互式 shell 可执行文件名/路径；为空时默认 `bash`。
- `openai.base_url`：会自动补齐 `/v1`（例如 `https://api.openai.com` -> `https://api.openai.com/v1`）。
- `openai.request_headers`：会在每次 OpenAI API 调用时自动附加。
- `logging.message_log_file`：消息收发日志会以 JSONL 写入该文件；相对路径会相对于配置目录（例如 `~/.auto-tty/messages.log`）。

## 在 TUI 中怎么用

- **在输入框回车**：向 AI 发送消息（CONTROL/OBSERVE 模式下生效）。
- **切到 PTY 区**：像普通终端一样直接输入（OBSERVE/STEALTH 模式下常用，支持 `vi` 等全屏程序）。

快捷键：

- `Ctrl+G`：在 CONTROL <-> OBSERVE 之间切换（也可以点击 PTY 区切到 OBSERVE 并聚焦终端）
- `Ctrl+S`：切换 STEALTH
- `Ctrl+H`：在消息区输出内置帮助
- `Ctrl+Q`：退出

## 注意事项

- 除 STEALTH 模式外，auto-tty 会把终端输出发送给模型作为上下文，以便模型继续规划下一步。
- 本项目当前 **不内置** “危险命令过滤/拦截”，请自行留意 AI 的实际操作与回显。
