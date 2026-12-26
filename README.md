# MindWeaver · 本地上下文管理平台

MindWeaver 把项目约束、决策、资料摘录和工作进度保存在自己的电脑上。换一个 AI 会话时，可以先取回相关记忆和最近的对话，再继续上次的工作。

当前实现位于 [v2](v2/README.md)，使用 Go、SQLite 和内嵌中文界面。一个程序提供两个入口。

| 入口 | 适合的工作 |
| --- | --- |
| `mindweaver mcp` | 由 Codex 等支持 stdio MCP 的客户端启动，读取项目记忆、按关键词召回、保存交接记录和管理会话。 |
| `mindweaver serve` | 在本机网页里检查和编辑记忆，整理原文摘录，手动记录对话，或使用本地 Ollama 进行带上下文的多轮对话。 |

两个入口使用同一个上下文目录即可共享数据，可以同时运行。MCP 可以独立启动。保存、查找、召回和手动记录均可离线使用。

## 从 Codex 开始

连接服务后，在项目里试试这条指令。

> 用 MindWeaver 把“本项目的接口只监听本机回环地址”保存成置顶约束，标题叫“网络边界”。

再开一个新会话继续。

> 从 MindWeaver 召回项目约束，告诉我启动服务时应该绑定哪个地址。

[本机接入与使用指南](v2/MCP.md) 包含编译方式、项目级 Codex 配置、工具和权限说明，以及真实客户端的双会话测试。

## 数据如何流动

- **一个目录对应一个项目。** `contexts.sqlite3` 保存这个项目的记忆和对话。不同项目应分别指定 `-context-dir`。目录由启动者决定，工具参数不能改选目录。
- **召回有明确范围。** 先考虑置顶内容，再按连续短语、单词及相邻汉字匹配，最多选取 12 条记忆和指定会话最近 6 轮完整对话。默认正文预算为 6,000 个字符。网页里的项目对话每轮自动召回。外部 Agent 通过工具请求上下文，MindWeaver 不会监听或导入它的全部聊天记录。
- **资料库独立。** 现有 Vault 仍由一个网页进程独占。可以从“找原文”或“基于资料回答”手动保存内容。摘录作为独立记忆保留，删除原文不会删除摘录。MCP 无权通过这些工具浏览整个 Vault。
- **选择谁能看到数据。** MCP 只通过子进程标准输入输出通信。工具返回的内容会交给调用方。如果客户端使用云端模型，模型也可能收到这些内容。完全离线的对话可以使用网页和本机 Ollama。
- **保存和备份。** 数据库与备份均为明文。Vault 的备份不包含项目上下文。备份项目前，先关闭使用该目录的客户端与网页服务，再复制整个上下文目录。切勿将密钥、令牌或密码写入共享记忆。

## 资料库与原文问答

- 上传最大 4 MiB 的 TXT 和 Markdown。可选的独立 PDF 辅助程序支持带文本层的 PDF。
- 管理资料集、回收站和恢复，或永久清理资料。支持 SQLite FTS5 连续原文检索。
- 原文搜索至少需要 3 个 Unicode 码点，最多 1024 个 UTF-8 字节。可选的本地助手能在指定资料集中先建议一个检索短语，确认后执行。原文问答有命中才调用回答模型，引用可以回看对应的原文片段。
- 资料库的检索与带引用问答同项目记忆的召回规则各自独立。当前均未使用向量检索、重排或远程搜索。

## 开发状态

当前为开发构建。既有 Windows 10/11 x64 打包和资格验证流程继续保留。Windows 专属的 Vault 在线备份不能在 macOS 上使用。历史重写和验收记录见 [验收总账](docs/rewrite/acceptance-ledger.md) 及 [Java 领域迁移记录](docs/rewrite/java-domain-backend-completion.md)。新增上下文流程的运行边界和测试见 [MCP 指南](v2/MCP.md)。

## Windows 开发构建与运行

下面的 Windows 构建使用 Go 1.27.0 Windows/amd64 工具链。`go.mod` 保留 Go 1.26
语言/模块指令。首次构建需要联网下载模块；`go.sum` 校验模块内容，下载完成后
可复用 Go 模块缓存。构建时联网不改变应用运行时的本地优先边界。

```powershell
Set-Location .\v2
$go = 'C:\path\to\go1.27.0\bin\go.exe'
New-Item -ItemType Directory -Force .\dist | Out-Null
& $go mod download
& $go mod verify
& $go build -mod=readonly -trimpath -buildvcs=false -o .\dist\mindweaver.exe .\cmd\mindweaver
& $go build -mod=readonly -trimpath -buildvcs=false -o .\dist\mindweaver-pdf.exe .\cmd\mindweaver-pdf
& .\dist\mindweaver.exe serve -config .\mindweaver.v1.json -vault .\vault
```

首次 `serve` 会创建缺失的版本化配置。打开程序输出的一次性
`127.0.0.1` URL；PDF 摄取要求两个 PE 位于同一目录。Ollama 是可选的，
未配置或不可用时文档管理和连续短语检索仍可使用。

备份恢复是 startup-only 模式，永不覆盖或合并已有 Vault：

```powershell
& .\dist\mindweaver.exe recovery verify -backup C:\absolute\backup
& .\dist\mindweaver.exe recovery restore -backup C:\absolute\backup -vault C:\absolute\new-vault
```

备份目标和恢复目标应是用户明确提供、由当前账户控制的本地固定卷绝对路径。

## 构建验证

从 `v2/` 运行：

```powershell
.\scripts\ci.ps1 -Go C:\path\to\go1.27.0\bin\go.exe
.\scripts\verify-standalone.ps1 -Go C:\path\to\go1.27.0\bin\go.exe
.\scripts\test-browser.ps1 -GoExecutable C:\path\to\go1.27.0\bin\go.exe -SelfTest
```

这些脚本先执行 `go mod download` 与 `go mod verify`，再以
`-mod=readonly` 验证 Go 格式、测试、vet、双 PE 构建与 tracked-only 独立
抽取。CI 可缓存由 `go.sum` 绑定的模块；首次构建或缓存未命中需要网络。
通过开发门禁不等于安装、签名、真实浏览器或 clean-VM 发布资格已经完成。

## 明确未实现或未发布

当前没有 OCR、向量索引、自动监听外部对话、云同步或内置模型下载器。MCP 服务当前面向本机标准输入输出，优先验证 Codex 接入。其他客户端需要各自验证兼容性。

签名 MSI、项目许可证、最终 SBOM/NOTICE、Authenticode/ICE、N-1/N-2
升级/回滚以及 clean non-admin VM 安装/卸载矩阵尚未闭合。仓库中的开发构建
不得被称为已安装、已签名或可发布产品。

## 冻结的历史目录

全部旧 Java 时代材料已经集中到
[`legacy/java/`](legacy/java/README.md)：包括 Java/Spring、Maven、Python
worker、旧 Compose 拓扑、旧开发/面试/API 文档和 IDE 元数据。该目录仅用于
删除式审查、需求溯源和历史恢复，不进入 Go 构建、运行、CI 或发布，也不是
受支持的数据迁移入口。目录内说明和配置可能描述已删除能力或不安全旧默认值，
不能作为现行产品说明或执行指令。

不要运行 Maven、旧 Docker Compose 或 Python worker 来启动 MindWeaver。
不要从旧数据库、队列、向量库或历史文件导入用户数据；应在新的 Go Vault 中
重新上传受支持的源文件。

现行架构决策与验收总账位于 [`docs/rewrite/`](docs/rewrite/README.md)，并由其
链接到 `v2/` 中的资格测试、包测试、OpenAPI 合同与脚本；开发入口、限制与
命令以 [`v2/README.md`](v2/README.md) 为准。
