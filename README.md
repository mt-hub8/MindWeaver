# MindWeaver

[![Go CI](https://github.com/mt-hub8/MindWeaver/actions/workflows/go-ci.yml/badge.svg)](https://github.com/mt-hub8/MindWeaver/actions/workflows/go-ci.yml)

MindWeaver 在本机保存项目约束、决定、摘录和对话。你可以在浏览器里整理资料，也可以让 Codex 通过 MCP 读写同一个项目的记忆。程序使用 Go、SQLite 和内嵌中文界面。记录、查找和召回都能离线使用。

## 快速开始

用 Go 1.27.0 在仓库根目录构建。首次构建需要下载 Go 模块。Windows 上可使用下方的 PowerShell 命令。

```sh
make build
cd v2
./.build/mindweaver serve -no-browser -context-dir "$PWD/contexts"
```

```powershell
Set-Location v2
go build -mod=readonly -trimpath -buildvcs=false -o .build/mindweaver.exe ./cmd/mindweaver
go build -mod=readonly -trimpath -buildvcs=false -o .build/mindweaver-pdf.exe ./cmd/mindweaver-pdf
.\.build\mindweaver.exe serve -no-browser -context-dir "$PWD\contexts"
```

打开终端输出的一次性本机链接。首次启动会创建配置和资料库。再次启动时请使用相同的工作目录或显式指定 `-config` 和 `-context-dir`。

| 入口 | 可以做什么 |
| --- | --- |
| 项目上下文 | 保存约束和决策、预览召回、手动记录对话，或连接本机 Ollama 进行多轮对话 |
| 资料库 | 导入 TXT、Markdown 和带文本层的 PDF，管理资料集和回收站。每份文件最多 4 MiB |
| 找原文 | 在指定范围查找连续短语，可把原文片段存为项目记忆 |
| 基于资料回答 | 对命中内容进行本地问答，点击引用回看当时保存的原文片段 |

## 接入 Codex

按[接入指南](v2/MCP.md)在目标项目的 `.codex/config.toml` 中注册服务，使用本机绝对路径。

```toml
[mcp_servers.mindweaver]
command = "/absolute/path/to/MindWeaver/v2/.build/mindweaver"
args = ["mcp", "-context-dir", "/absolute/path/to/project-contexts"]
```

客户端会启动自己的 stdio 子进程，可以单独使用。要和网页共享记忆，两边的 `-context-dir` 应指向同一个目录。每个项目使用不同目录。

在一个会话中说“用 MindWeaver 把接口只监听本机回环地址保存成置顶约束”，再开一个会话说“从 MindWeaver 召回项目网络约束”。外部客户端决定何时调用工具，程序不会后台监听聊天。可加 `-read-only` 仅提供读取工具。

## 数据和使用边界

- **项目上下文**保存在 `contexts.sqlite3`，网页和多个 MCP 进程可共享。默认召回上限为 12 条记忆、指定会话最近 6 轮完整对话和 6,000 个 Unicode 字符，元数据另计。
- **资料库**由单一网页进程持有。原文检索使用 FTS5 连续短语，至少 3 个字符，最多 1,024 个 UTF-8 字节。可选模型能建议一个短语，由用户确认后再查。当前不支持 OCR 或语义检索。
- 保存为项目记忆的摘录有一份**独立副本**。MCP 只访问配置的项目上下文，客户端可能把返回内容交给云端模型。请勿保存凭据。
- **备份范围**需要分开看。两套数据均为明文。Windows 上的 Vault 备份只包含资料库。单独备份项目上下文时，先停止该目录的全部客户端和服务，再复制整个目录。恢复到新目录后再切换路径。

## 代码从哪里读

| 要了解的流程 | 从这里开始 | 需要保留的行为 |
| --- | --- | --- |
| 项目记忆 | [HTTP](v2/internal/app/api_contexts.go) 和 [MCP](v2/internal/app/mcp_tools.go) 共用 [上下文服务](v2/internal/contexts/service.go) | 先读最新版本，再保存。冲突时保留其他客户端的修改 |
| 文件和原文检索 | [导入服务](v2/internal/workbench/service.go) → [后台任务](v2/internal/app/worker.go) → [SQLite 检索](v2/internal/store/sqlite/search.go) | 建索引成功后才切换到新版本 |
| 问答和引用 | [查找计划](v2/internal/rag/planned.go) 与关键词提问共用[问答服务](v2/internal/rag/service.go) | 已受理的请求可以重试，引用指向当时的原文快照 |
| 进程和数据安全 | [启动与退出](v2/internal/app/app.go) · [启动恢复](v2/internal/app/startup.go) · [备份](v2/internal/backup/backup.go) | 完成恢复后再接受请求，退出时先等后台任务结束，再关闭数据库 |
| 网页 | [入口](v2/internal/webui/static/app.js) · [各功能模块](v2/internal/webui/static) | 模块各自管理状态，使用同一个本机会话和请求入口 |

## 开发

[v2/](v2/README.md) 是唯一的 Go 模块，已有 MCP 配置路径可以继续使用。当前为开发版本，签名、安装和正式发布验证尚未完成。

| 根目录命令 | 用途 |
| --- | --- |
| `make build` | 编译主程序和 PDF 助手至 `v2/.build/` |
| `make test-fast` | 日常回归，覆盖命令、业务包、前端和 API 契约 |
| `make test` | 全部 Go 包与当前平台可执行的资格测试 |
| `make refresh-fixtures` | 有意改动编译输入后，重新生成并核对构建指纹和测试清单 |
| `make verify` | 检查格式、模块、测试、vet 和双程序构建 |
| `make test-codex` | 在临时项目用两个 Codex 会话验证 MCP，无需模型推理 |

[维护与验证指南](v2/README.md) · [HTTP 接口](v2/openapi/v1/README.md) · [MCP 工具与权限](v2/MCP.md)
