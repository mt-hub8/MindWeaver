# 用 MindWeaver 在本机续接项目

一个项目使用一个本地目录。网页、Codex 和其他支持标准输入输出的 MCP 客户端都可以指向它。客户端每次启动自己的 `mindweaver mcp` 子进程，项目状态写入 `contexts.sqlite3`。关闭网页或更换会话后，已保存的状态仍然存在。

## 1. 构建本机程序

在 `v2` 目录使用 Go 1.27.0。依赖已缓存时可以离线构建。首次构建可能需要下载 Go 模块。

```sh
make build
./.build/mindweaver version
```

## 2. 为一个项目开启自动交接

自动交接和 MCP 可以独立使用。前者由 Codex 触发，后者提供可按需调用的工具。两者共用一个 `-context-dir` 时，网页和 MCP 可以查看同一批交接记录。

下面的命令在 MindWeaver 的 `v2` 目录运行，项目根目录是它的上一级。为其他项目安装时请修改 `project` 和 `memory`，使用不同的绝对路径。记忆目录的父级必须存在。解压包用户可以将 `mw` 指向固定位置的 `mindweaver` 主程序。

```sh
mw="$(pwd -P)/.build/mindweaver"
project="$(cd .. && pwd -P)"
memory="$(pwd -P)/contexts"
"$mw" codex install -project "$project" -context-dir "$memory"
"$mw" codex status -project "$project" -context-dir "$memory"
```

安装器把四个命令合并到项目的 `.codex/hooks.json`。重复安装会复用相同配置，发现冲突时保留原文件。配置含本机路径，请勿提交。进入受信任的项目，用 Codex CLI 的 `/hooks` 核对命令、程序路径和记忆目录，信任后新开会话。**配置齐全仍需要首次信任**。安装器不会改变全局设置或替你授予信任。参见 [Codex 钩子和信任说明](https://learn.chatgpt.com/docs/hooks)。

| 使用场景 | 你可以说 | 实际行为 |
| --- | --- | --- |
| 开始工作 | 新任务：PDF 导入 | 以“交接/PDF 导入”记录进展。首次也可以直接描述任务。同一会话默认延续已选任务，换任务时请明确说“新任务”。 |
| 换个窗口 | 接着昨天的做 | 查找未完成的任务，附上相关约束、决策和可用的 Git 提交标识。多项匹配时先选任务。 |
| 只查进度 | 上次做到哪了？ | 读回任务和最近进展，不把这轮回答写回任务。 |
| 指定任务 | 继续 PDF 导入 | 优先匹配完整标题，也可输入唯一的部分标题。无法确定时保留原记录。 |
| 跳过保存 | 本轮不记，帮我检查这段文字 | 本轮不生成或更新交接摘要。已经载入的上下文和 Codex 自身的记录不受影响。 |
| 结束工作 | 标记这个任务已完成 | 已完成的记录可在网页查看，恢复时自动跳过。也可在网页点击“标为完成”。 |

新会话开始时，`SessionStart` 只给出候选标题和状态。已绑定的线程在恢复和压缩时可取回任务正文。`UserPromptSubmit` 识别续接请求或新目标，把选中的历史资料标为待核实的信息。对照实际工作树检查旧结论。Git 提交变化会提醒复核，同一提交下的未提交更改仍需自己核对。

`Stop` 从本轮最终回复提取简短进展，更新时至多带上一轮进展。单独写“验证 …”“阻塞 …”“下一步 …”有助于准确提取。只有整个任务做完时才写“状态 已完成”。`Interrupt` 记录用户中断，提醒下次检查工作树。崩溃、强制退出和缺失事件可能使最新一轮来不及落盘。钩子不会阻止 Codex 结束或要求它再执行一轮。

网页“项目上下文 → 任务交接”可以筛选、查看、编辑和删除记录。手工创建或修改的交接仍可恢复，自动更新会暂停，保护原文。并发冲突时以先提交的版本为准。要继续自动记录，可用新任务名另开一条。手工交接请用 `handoff` 类型，第一行写“状态 进行中”“状态 阻塞”或“状态 已完成”。

**本机存储与隐私**。钩子只使用事件提供的文本，不打开 `transcript_path`。项目库会保留短目标和提取出的回复片段。新建中的目标最多 240 个字符，结束后会清除临时副本。会话和轮次标识存为摘要值。下次调用时清理超过一天的未结束状态和超过 30 天的空闲绑定，交接记忆本身会保留到删除。处理完全在本机执行，没有额外模型调用。恢复的内容会进入 Codex 的模型请求。本机规则会跳过部分疑似凭据及代码块，无法保证识别全部敏感内容。涉及敏感数据时请先禁用钩子。

停用可在 `/hooks` 操作。卸载请在移动主程序前执行以下命令，仅移除本次安装的命令组，已保存的记忆仍在。

```sh
"$mw" codex uninstall -project "$project" -context-dir "$memory"
```

## 3. 注册 MCP 服务

将下列配置合并到**需要这些上下文的项目**根目录下的 `.codex/config.toml`。如果已经有 `[mcp_servers.mindweaver]`，请直接修改该段。用实际绝对路径替换示例中的二进制和项目目录。目录的父级需要存在，最后一级会自动创建。使用不经符号链接的真实本机路径。

```toml
[mcp_servers.mindweaver]
command = "/absolute/path/to/MindWeaver/v2/.build/mindweaver"
args = ["mcp", "-context-dir", "/absolute/path/to/MindWeaver/v2/contexts"]
```

使用 Mac 解压包时，`command` 应指向解压后主程序的绝对路径。若要共享双击启动的网页数据，`-context-dir` 应填写 `~/Library/Application Support/MindWeaver/contexts` 展开后的绝对路径。换项目时换一个上下文目录。相同目录意味着共享其中的**全部**记忆和对话，单独的会话名称只用于整理。不要把包含个人路径的配置和数据库提交到代码仓库。

在受信任的工作区中，新开一个 Codex 会话。可以在项目根目录执行 `codex mcp get mindweaver` 检查注册，或直接发出以下请求。

> 调用 MindWeaver 查看项目里有哪些记忆。保存一条置顶约束，标题为“开发环境”，内容为“测试服务只绑定 127.0.0.1”。

在另一个会话中验证。

> 先用 MindWeaver 召回“开发环境”，再告诉我测试服务应该怎么监听。

客户端的加载与审批方式见 [Codex MCP 配置文档](https://learn.chatgpt.com/docs/extend/mcp?surface=cli)。服务使用 [MCP stdio](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/stdio)，支持 [server/discover](https://modelcontextprotocol.io/specification/2026-07-28/server/discover) 和较早版本的 [initialize](https://modelcontextprotocol.io/specification/2025-11-25/basic/lifecycle)。这里实现的是工具接口。其他客户端是否能正确加载，取决于其 MCP 支持与权限设置。

## 4. 选择怎么保存和召回

| 想完成的事 | MCP 工具 | 关键行为 |
| --- | --- | --- |
| 接着上次做 | `handoff_resume` | 可传 `task` 标题。返回唯一未完成的交接及至多 3 条相关约束或决策，或返回至多 6 个候选和 `more` 标记。独立于普通召回上限。 |
| 召回项目背景 | `context_recall` | 提供 `query` 匹配项目记忆，可加 `session` 带上近期对话。不填查询会优先返回置顶和最近更新的记忆。 |
| 查找记忆 | `context_list` | 标题和正文按字面子串筛选，返回可供修改的 `revision`。用 `kind: "handoff"` 可只看交接，含已完成记录。 |
| 保存或更新 | `context_save` | 提供 `name`、`kind`、`text`、`pinned`、`expectedRevision`。首次保存用 0，修改时传现有版本。 |
| 删除单条记忆 | `context_forget` | 用标题和当前版本准确删除。删除操作不可撤销。 |
| 查找会话 | `context_sessions` | 列出名称、总轮数和 `lastTurn`。 |
| 回看历史 | `context_history` | 按 `session` 读取，一页内按时间正序，继续翻页获取更早记录。 |
| 记录对话 | `context_append` | 写入一轮 `question` 和 `reply`，不调用模型。新会话的 `expectedTurn` 为 0，此后使用 `lastTurn`。 |
| 清空会话 | `context_clear` | 按 `session` 和 `expectedTurn` 删除全部对话。独立保存的记忆会保留。 |
| 询问本地模型 | `context_chat` | 启动时指定 `-model` 才提供。自动召回并把已有对话按角色交给 Ollama，成功后保存完整的一轮。 |

记忆类型为 `note`、`constraint`、`decision`、`handoff` 或 `source`。记忆名和会话名各最多 100 个字符，记忆正文和问题最多 4,096 个字符，回复最多 16,384 个字符。每页至多 20 条。把返回的非零 `next` 传给下一次调用的 `before` 即可继续。

两个客户端同时修改记忆或会话时，以数据库先提交的结果为准。遇到 `CONFLICT` 或提交结果不明，先读回最新状态再决定是否重试。编辑后的记忆替换旧内容，版本只用于防止覆盖，不提供历史回滚。

### 自动召回的范围

- 问题命中标题、正文连续短语、单词或相邻汉字时，服务会按匹配程度排列候选记忆。置顶条目优先，同分时较新版本在前。每次查询扫描本项目的记忆，适合个人项目规模。
- 每次最多返回 12 条记忆和指定会话最近 6 轮完整对话。`maxChars` 默认 6,000，允许 256 到 12,000。按记忆标题、正文和对话内容的 Unicode 字符数计量，元数据另计。超出预算的条目会被省略，`truncated` 标明是否发生省略。这不是模型的 token 计数。
- 网页里的本机 Ollama 对话和 `context_chat` 每轮都会调用召回。Codex 会收到建议先召回的 MCP 服务说明。实际工具调用由客户端和模型决定。需要确定行为时请明确要求使用 MindWeaver。
- 仅使用 MCP 时，可以在任务结束时说“用 context_save 把已确认的进展和下一步保存为交接记忆，类型用 handoff，避免保存原始日志和凭据”。

## 5. 管理上下文和本地多轮对话

在 `v2` 目录启动网页。`serve` 默认把上下文保存在配置文件旁的 `contexts` 目录里。若 MCP 使用其他目录，请给网页端传相同的 `-context-dir`。

```sh
./.build/mindweaver serve -no-browser -context-dir "$PWD/contexts"
```

打开终端的一次性本机链接。进入“项目上下文”可编辑、置顶、删除记忆，预览召回，切换会话或手动记录一轮。其他客户端更改数据后点击“刷新”或“刷新对话”。“找原文”中的结果和已完成的资料问答也可以整理为记忆。摘录会作为独立副本保存，原文删除后仍需单独管理。

在“设置”中配置本机 Ollama 后，可在项目对话中选择“本机 Ollama”。如果希望 Codex 也能通过工具调用本地模型，将 MCP 配置的 `args` 改成下面的形式，并选择本机已经安装的模型。示例配置只在模型服务已运行时可用。

```toml
args = ["mcp", "-context-dir", "/absolute/path/to/MindWeaver/v2/contexts", "-model", "qwen2.5:1.5b", "-ollama", "http://127.0.0.1:11434"]
```

网页和 MCP 分别配置模型。两者都限制为带端口的 HTTP 回环 IP 地址。此工具不会替换 Codex 自己的推理模型。用 `-read-only` 替换上述模型参数可将 MCP 限制为五个读取工具。该选项只限制 MCP 操作，打开目录时仍可能初始化数据库和 WAL 文件。要同时停用自动写入，请禁用或卸载项目钩子。

## 6. 数据与备份

- MCP 工具只能操作启动参数指定的项目。没有通用文件读取、命令执行、Vault 查询或模型地址修改工具。
- 数据保存在本机明文数据库中。使用个人控制的本地目录，避免同步盘。外部客户端可以把工具结果提供给其使用的云端模型。需要完全离线时，请使用本机模型及本机界面。
- 项目上下文与原有文档 Vault 分开存储。Mac 版暂不提供在线备份。备份前请先关闭使用该目录的 Codex 会话、网页服务和 MCP 客户端，再复制整个目录。恢复时将副本放在新的本地目录并指向它。不要在写入过程中单独复制数据库主文件。

## 验证

在 `v2` 或仓库根目录运行以下检查。跨会话测试需要 Node.js 和带 `app-server` 功能的 Codex CLI，可以用 `MW_CODEX` 指定二进制文件。测试在临时目录创建两个临时线程，执行保存、召回、删除和回读，不发起模型推理。

```sh
make test-fast
make test-codex
make test-handoff
```

`make test-handoff` 另需支持上述钩子的 Codex CLI。它用隔离的 HOME、临时 Git 项目、经过逐条比对的测试钩子和本机模拟响应验证真实跨会话流程，不读取个人配置，也不发起云端推理。Makefile 会解析 macOS 临时目录中的符号链接。部分测试需要允许本机回环端口。
