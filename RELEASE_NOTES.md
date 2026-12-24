## v0.1.0-dev.30 更新内容

- **优化面板在线更新下载链路**：`SHA256SUMS` 校验清单与更新包统一优先使用所选加速源下载，并在所选源失败时自动回退其他加速源与直连；国内服务器不再因直连 GitHub 超时卡在第一步。
- **单一 `fls-go` 二进制**：原 `fls-goctl` 全部管理命令已合并进 `fls-go` 子命令。
- **面板在线更新**：支持版本 tag 列表、更新日志、版本选择、GitHub 加速源批量测速、下载进度条、SHA-256 校验、更新后自动重启与失败自动回滚。
- **Full 与 Lite 版本**：Full 为完整 `.tar.gz`/`.zip` 包；Lite 为单个 `fls-go` 二进制（`fls-go_<版本>_<平台>_lite`）。
- **Magisk 分包脚本**：`packaging/build-magisk-variants.mjs --profile both` 可生成 `full`（全语言）与 `lite`（Python 精简）模块包。
