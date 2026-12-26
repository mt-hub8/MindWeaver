# MindWeaver

[![Go CI](https://github.com/mt-hub8/MindWeaver/actions/workflows/go-ci.yml/badge.svg)](https://github.com/mt-hub8/MindWeaver/actions/workflows/go-ci.yml)

MindWeaver 在本机保存项目约束、决定、摘录和对话。给项目接入 Codex 自动交接后，新会话里说“继续上次”，就能接着上次的进展做。程序使用 Go、SQLite 和内嵌中文界面。记录、查找和召回都能离线使用。

## 在 Mac 上启动

日常开发和 GitHub CI 使用 **Apple 芯片的 Mac** 和 Go 1.27.0。在仓库根目录运行以下命令，首次构建需要下载 Go 模块。

```sh
make run
```

在终端按住 Command 键并点按一次性本机链接。按 Control+C 退出。启动目录固定在 `v2/`，已有的配置、资料库和项目上下文继续使用原来的路径。首次运行会自动创建缺少的配置与数据目录。

也可以用 `make package-mac` 生成 `v2/dist/MindWeaver-macOS-arm64.zip`。解压后双击 `MindWeaver.command`。这个入口把数据保存在 `~/Library/Application Support/MindWeaver`，与源码目录独立。**已有资料请继续用 `make run`**，或显式指定原来的 `-config` 和 `-context-dir`。开发包尚未经过 Apple 开发者签名和公证。

| 入口 | 可以做什么 |
| --- | --- |
| 项目上下文 | 保存约束和决策、预览召回、手动记录对话，或连接本机 Ollama 进行多轮对话 |
| 资料库 | 导入 TXT、Markdown 和带文本层的 PDF，管理资料集和回收站。每份文件最多 4 MiB |
| 找原文 | 在指定范围查找连续短语，可把原文片段存为项目记忆 |
| 基于资料回答 | 对命中内容进行本地问答，点击引用回看当时保存的原文片段 |

## 让 Codex 自动交接

在 MindWeaver 仓库根目录运行以下命令，只给当前项目安装。其他项目请按[接入指南](v2/MCP.md)选择各自的记忆目录。

```sh
make build
v2/.build/mindweaver codex install -project "$(pwd -P)" -context-dir "$(pwd -P)/v2/contexts"
```

在该项目打开 Codex，用 `/hooks` 查看并信任四个项目钩子，然后新开会话。安装命令只写项目的 `.codex/hooks.json`，保留其他钩子。把 `install` 改为 `status` 可检查配置，改为 `uninstall` 可移除钩子，已有记忆会保留。

1. 说“新任务：PDF 导入”，或直接描述要做的工作。每轮结束自动整理短摘要，用户中断时记录尚未核实的状态。
2. 另开会话，说“接着昨天的做”。如果有多项未完成任务，回复“继续 PDF 导入”选择一项。已完成的任务会跳过。
3. 在网页的“项目上下文 → 任务交接”查看、编辑、标为完成或删除。说“本轮不记”可跳过本轮保存。

钩子只处理 Codex 传入的事件，使用本机规则提取摘要，不读取聊天文件，也不额外请求模型。摘要明文存储，恢复时会进入 Codex 的模型上下文。敏感信息识别有局限，涉及凭据时请先停用钩子。

## 通过 MCP 读写记忆

按[接入指南](v2/MCP.md)在目标项目的 `.codex/config.toml` 中注册服务，使用本机绝对路径。

```toml
[mcp_servers.mindweaver]
command = "/absolute/path/to/MindWeaver/v2/.build/mindweaver"
args = ["mcp", "-context-dir", "/absolute/path/to/project-contexts"]
```

客户端会启动自己的 stdio 子进程，可以单独使用。要和网页共享记忆，两边的 `-context-dir` 应指向同一个目录。每个项目使用不同目录。

在一个会话中说“用 MindWeaver 把接口只监听本机回环地址保存成置顶约束”，再开一个会话说“从 MindWeaver 召回项目网络约束”。`handoff_resume` 可以单独查询未完成的任务。MCP 的 `-read-only` 只限制工具写入，自动交接钩子独立启用。

## 数据和使用边界

- **项目上下文**保存在 `contexts.sqlite3`，网页和多个 MCP 进程可共享。默认召回上限为 12 条记忆、指定会话最近 6 轮完整对话和 6,000 个 Unicode 字符，元数据另计。
- **资料库**由单一网页进程持有。原文检索使用 FTS5 连续短语，至少 3 个字符，最多 1,024 个 UTF-8 字节。可选模型能建议一个短语，由用户确认后再查。当前不支持 OCR 或语义检索。
- 保存为项目记忆的摘录有一份**独立副本**。MCP 只访问配置的项目上下文，客户端可能把返回内容交给云端模型。请勿保存凭据。
- **数据备份**。项目上下文和资料库均为明文。Mac 版不提供资料库在线备份。请先关闭网页服务和所有使用同一项目的 MCP 客户端，再分别复制配置文件、完整的资料库和项目上下文目录。

## 代码从哪里读

| 要了解的流程 | 从这里开始 | 需要保留的行为 |
| --- | --- | --- |
| 项目记忆 | [HTTP](v2/internal/app/api_contexts.go) 和 [MCP](v2/internal/app/mcp_tools.go) 共用 [上下文服务](v2/internal/contexts/service.go) | 先读最新版本，再保存。冲突时保留其他客户端的修改 |
| 自动交接 | [钩子入口](v2/internal/app/codex.go) · [任务匹配与摘要](v2/internal/handoff) | 按项目和会话绑定任务。摘要和会话位置在同一事务中更新 |
| 文件和原文检索 | [导入服务](v2/internal/workbench/service.go) → [后台任务](v2/internal/app/worker.go) → [SQLite 检索](v2/internal/store/sqlite/search.go) | 建索引成功后才切换到新版本 |
| 问答和引用 | [查找计划](v2/internal/rag/planned.go) 与关键词提问共用[问答服务](v2/internal/rag/service.go) | 已受理的请求可以重试，引用指向当时的原文快照 |
| 进程和数据安全 | [启动与退出](v2/internal/app/app.go) · [启动恢复](v2/internal/app/startup.go) · [备份](v2/internal/backup/backup.go) | 完成恢复后再接受请求，退出时先等后台任务结束，再关闭数据库 |
| 网页 | [入口](v2/internal/webui/static/app.js) · [各功能模块](v2/internal/webui/static) | 模块各自管理状态，使用同一个本机会话和请求入口 |

## 开发

[v2/](v2/README.md) 是唯一的 Go 模块，已有 MCP 配置路径可以继续使用。前端测试需要 Node.js 20 或更新版本。日常使用无需 Node.js。

| 根目录命令 | 用途 |
| --- | --- |
| `make build` | 编译主程序和 PDF 助手至 `v2/.build/` |
| `make test-mac-package` | 构建压缩包，核对文件与校验和，在临时目录启动、退出并重开 |
| `make test-fast` | 日常回归，覆盖命令、业务包、前端和 API 契约 |
| `make test` | 全部 Go 包、Mac 双程序复现构建和依赖检查 |
| `make refresh-fixtures` | 有意改动编译输入后，重新生成并核对构建指纹和测试清单 |
| `make verify` | 检查格式、模块、测试、vet 和双程序构建 |
| `make verify-standalone` | 从干净提交导出源码，在独立目录重复验证 |
| `make test-codex` | 在临时项目用两个 Codex 会话验证 MCP，无需模型推理 |
| `make test-handoff` | 通过真实 Codex CLI 和本机模拟响应验证保存、恢复、完结、隐私跳过和中断续接 |

[维护与验证指南](v2/README.md) · [HTTP 接口](v2/openapi/v1/README.md) · [MCP 工具与权限](v2/MCP.md)
