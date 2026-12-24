## v0.1.0-dev.29 更新内容

这是用于验证「面板在线更新」的升级目标版本，包含完整功能：

- **单一 `fls-go` 二进制**：原 `fls-goctl` 全部命令（安装/更新/卸载、服务控制、备份恢复、数据库校验、proot）已合并进 `fls-go` 子命令。
- **面板在线更新**：在「系统设置 → 面板更新」支持：
  - 拉取 GitHub 版本标签（tag）与对应版本的更新日志，自由选择目标版本。
  - 多 GitHub 加速源一键批量测速，下载失败自动切换备用源。
  - 实时下载进度条与 SHA-256 完整性校验。
  - 更新后自动替换二进制、重启服务，失败自动回滚到原版本，前端自动检测重连。
- **Full 与 Lite 分发版本**：
  - Full 完整包（`.tar.gz` / `.zip`）：含二进制、manifest 与运行文档。
  - Lite 轻量单文件（`*_lite`）：只有单个 `fls-go`（内嵌完整面板），一键安装支持 `--variant lite`。
- **Magisk 模块分包构建**：`packaging/build-magisk-variants.mjs --profile both` 可生成 `full`（全语言环境）和 `lite`（精简 Python 环境）两种模块。
