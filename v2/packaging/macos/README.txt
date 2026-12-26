MindWeaver · Apple 芯片 Mac 开发版

第一次使用
解压整个目录，双击 MindWeaver.command。在终端按住 Command 键并点按
一次性链接。窗口保持打开，结束时按 Control+C。再次使用时重新启动。
保留同一目录中的 mindweaver 和 mindweaver-pdf 以便导入带文字层的 PDF。

双击启动会在 ~/Library/Application Support/MindWeaver 中保存配置、
资料库和项目上下文。更新程序时保留这个目录。两个数据库均为明文。
备份前请先关闭网页服务、Codex 会话以及使用同一上下文的 MCP 客户端。

只给一个项目接入 Codex 自动交接
先把解压后的目录放在固定位置。请在这个目录中执行以下命令，替换项目路径。
示例使用双击启动时的记忆目录。其他项目应使用各自独立的目录。

  ./mindweaver codex install -project "/项目的绝对路径" -context-dir "$HOME/Library/Application Support/MindWeaver/contexts"

进入该项目的 Codex，在 /hooks 核对并信任四个钩子，然后新开会话。
试试“新任务：PDF 导入”，另开会话说“继续上次”。“本轮不记”可跳过本轮。
网页的“项目上下文 → 任务交接”可以编辑、完成或删除记录。
交接会包含任务和回复的简短片段，恢复时会交给 Codex 使用的模型。
请勿保存凭据。将 install 换成 uninstall 可移除钩子，保留已有记忆。

如果你已经从源码运行过 MindWeaver
双击启动使用独立的数据目录。已有项目请在终端切换到原来包含
mindweaver.v1.json 的目录，再运行解压后的程序。例如

  cd "/原仓库的绝对路径/v2"
  "/解压后的绝对路径/MindWeaver-macOS-arm64/mindweaver" serve -no-browser

若使用自定义项目目录，请继续传入 -context-dir 和原来的绝对路径。
只允许一个服务进程同时打开同一个资料库。

此开发版未经 Apple 开发者签名和公证。若系统阻止运行，可从源码构建。
源码和 MCP 接入指南见 https://github.com/mt-hub8/MindWeaver
