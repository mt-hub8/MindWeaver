# 用 MindWeaver 在本机续接项目

一个项目使用一个本地目录。网页、Codex 和其他支持标准输入输出的 MCP 客户端都可以指向它。客户端每次启动自己的 `mindweaver mcp` 子进程，项目状态写入 `contexts.sqlite3`。关闭网页或更换会话后，已保存的状态仍然存在。

## 1. 构建本机程序

在 `v2` 目录使用 Go 1.27.0。依赖已缓存时可以离线构建。首次构建可能需要下载 Go 模块。

```sh
go build -mod=readonly -trimpath -buildvcs=false -o .build/mindweaver ./cmd/mindweaver
./.build/mindweaver version
```

Windows PowerShell 中可以这样构建。

```powershell
go build -mod=readonly -trimpath -buildvcs=false -o .build\mindweaver.exe ./cmd/mindweaver
.\.build\mindweaver.exe version
```

## 2. 在 Codex 项目中注册

将下列配置合并到**需要这些上下文的项目**根目录下的 `.codex/config.toml`。如果已经有 `[mcp_servers.mindweaver]`，请直接修改该段。用实际绝对路径替换示例中的二进制和项目目录。目录的父级需要存在，最后一级会自动创建。使用不经符号链接的真实本机路径。

```toml
[mcp_servers.mindweaver]
command = "/absolute/path/to/MindWeaver/v2/.build/mindweaver"
args = ["mcp", "-context-dir", "/absolute/path/to/MindWeaver/v2/contexts"]
```

Windows 可以用 `C:/work/MindWeaver/v2/.build/mindweaver.exe` 这样的路径。换项目时换一个上下文目录。相同目录意味着共享其中的**全部**记忆和对话，单独的会话名称只用于整理。不要把包含个人路径的配置和数据库提交到代码仓库。

在受信任的工作区中，新开一个 Codex 会话。可以在项目根目录执行 `codex mcp get mindweaver` 检查注册，或直接发出以下请求。

> 调用 MindWeaver 查看项目里有哪些记忆。保存一条置顶约束，标题为“开发环境”，内容为“测试服务只绑定 127.0.0.1”。

在另一个会话中验证。

> 先用 MindWeaver 召回“开发环境”，再告诉我测试服务应该怎么监听。

客户端的加载与审批方式见 [Codex MCP 配置文档](https://learn.chatgpt.com/docs/extend/mcp?surface=cli)。服务使用 [MCP stdio](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/stdio)，支持 [server/discover](https://modelcontextprotocol.io/specification/2026-07-28/server/discover) 和较早版本的 [initialize](https://modelcontextprotocol.io/specification/2025-11-25/basic/lifecycle)。这里实现的是工具接口。其他客户端是否能正确加载，取决于其 MCP 支持与权限设置。

## 3. 选择怎么保存和召回

| 想完成的事 | MCP 工具 | 关键行为 |
| --- | --- | --- |
| 接着上次做 | `context_recall` | 提供 `query` 匹配项目记忆，可加 `session` 带上近期对话。不填查询会优先返回置顶和最近更新的记忆。 |
| 查找记忆 | `context_list` | 标题和正文按字面子串筛选，返回可供修改的 `revision`。 |
| 保存或更新 | `context_save` | 提供 `name`、`kind`、`text`、`pinned`、`expectedRevision`。首次保存用 0，修改时传现有版本。 |
| 删除单条记忆 | `context_forget` | 用标题和当前版本准确删除。删除操作不可撤销。 |
| 查找会话 | `context_sessions` | 列出名称、总轮数和 `lastTurn`。 |
| 回看历史 | `context_history` | 按 `session` 读取，一页内按时间正序，继续翻页获取更早记录。 |
| 留下交接 | `context_append` | 写入一轮 `question` 和 `reply`，不调用模型。新会话的 `expectedTurn` 为 0，此后使用 `lastTurn`。 |
| 清空会话 | `context_clear` | 按 `session` 和 `expectedTurn` 删除全部对话。独立保存的记忆会保留。 |
| 询问本地模型 | `context_chat` | 启动时指定 `-model` 才提供。自动召回并把已有对话按角色交给 Ollama，成功后保存完整的一轮。 |

记忆类型为 `note`、`constraint`、`decision`、`handoff` 或 `source`。记忆名和会话名各最多 100 个字符，记忆正文和问题最多 4,096 个字符，回复最多 16,384 个字符。每页至多 20 条。把返回的非零 `next` 传给下一次调用的 `before` 即可继续。

两个客户端同时修改记忆或会话时，以数据库先提交的结果为准。遇到 `CONFLICT` 或提交结果不明，先读回最新状态再决定是否重试。编辑后的记忆替换旧内容，版本只用于防止覆盖，不提供历史回滚。

### 自动召回的范围

- 问题命中标题、正文连续短语、单词或相邻汉字时，服务会按匹配程度排列候选记忆。置顶条目优先，同分时较新版本在前。每次查询扫描本项目的记忆，适合个人项目规模。
- 每次最多返回 12 条记忆和指定会话最近 6 轮完整对话。`maxChars` 默认 6,000，允许 256 到 12,000。按记忆标题、正文和对话内容的 Unicode 字符数计量，元数据另计。超出预算的条目会被省略，`truncated` 标明是否发生省略。这不是模型的 token 计数。
- 网页里的本机 Ollama 对话和 `context_chat` 每轮都会调用召回。Codex 会收到建议先召回的 MCP 服务说明。实际工具调用由客户端和模型决定。需要确定行为时请明确要求使用 MindWeaver。
- 服务不会后台抓取 Codex 聊天记录。可以在任务结束时说“把今天已确认的决策和下一步写为 MindWeaver 交接记忆，避免保存原始日志和凭据”。

## 4. 管理上下文和本地多轮对话

在 `v2` 目录启动网页。`serve` 默认把上下文保存在配置文件旁的 `contexts` 目录里。若 MCP 使用其他目录，请给网页端传相同的 `-context-dir`。

```sh
./.build/mindweaver serve -no-browser -context-dir "$PWD/contexts"
```

打开终端的一次性本机链接。进入“项目上下文”可编辑、置顶、删除记忆，预览召回，切换会话或手动记录一轮。其他客户端更改数据后点击“刷新”或“刷新对话”。“找原文”中的结果和已完成的资料问答也可以整理为记忆。摘录会作为独立副本保存，原文删除后仍需单独管理。

在“设置”中配置本机 Ollama 后，可在项目对话中选择“本机 Ollama”。如果希望 Codex 也能通过工具调用本地模型，将 MCP 配置的 `args` 改成下面的形式，并选择本机已经安装的模型。示例配置只在模型服务已运行时可用。

```toml
args = ["mcp", "-context-dir", "/absolute/path/to/MindWeaver/v2/contexts", "-model", "qwen2.5:1.5b", "-ollama", "http://127.0.0.1:11434"]
```

网页和 MCP 分别配置模型。两者都限制为带端口的 HTTP 回环 IP 地址。此工具不会替换 Codex 自己的推理模型。用 `-read-only` 替换上述模型参数可将 MCP 限制为四个读取工具。该选项限制工具操作，打开目录时仍可能初始化数据库和 WAL 文件。

## 5. 数据与备份

- MCP 工具只能操作启动参数指定的项目。没有通用文件读取、命令执行、Vault 查询或模型地址修改工具。
- 数据保存在本机明文数据库中。使用个人控制的本地目录，避免同步盘。外部客户端可以把工具结果提供给其使用的云端模型。需要完全离线时，请使用本机模型及本机界面。
- 项目上下文与原有文档 Vault 分开存储。现有 Vault 备份只涵盖资料库。备份上下文时请先关闭指向该目录的网页服务和 MCP 客户端，再复制整个目录。恢复时将副本放在新的本地目录并指向它。不要在写入过程中单独复制数据库主文件。

## 验证

在 `v2` 目录构建程序后，运行下面的检查。Codex 冒烟测试需要 Node 和带 `app-server` 功能的 Codex CLI，可以用 `MW_CODEX` 指定二进制文件。测试在临时目录创建两个临时线程，执行保存、召回、删除和回读，不发起模型推理。

```sh
node scripts/test-codex.cjs
go test -mod=readonly ./internal/contexts ./internal/app ./internal/webui ./openapi/v1
```

macOS 上若系统临时目录经过 `/var` 符号链接，可为 Go 测试命令设置 `TMPDIR=/private/tmp`。部分测试需要允许本机回环端口。仓库的 Windows 发布资格验证仍需 Windows amd64 环境。
