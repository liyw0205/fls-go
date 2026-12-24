## 本次更新

- **新增面板在线更新**：在「系统设置 → 面板更新」中可获取 GitHub 全部版本标签与更新日志，选择目标版本升级。
  - 支持多个 GitHub 加速源（gh-proxy、ghfast、ghproxy 等）与一键批量测速。
  - 支持下载进度条、SHA256 校验、失败自动切换备用下载源。
  - 更新后由独立助手自动替换二进制并重启 systemd 服务；新版本启动失败会自动回滚到原版本。
- **合并为单一 `fls-go` 二进制**：原 `fls-goctl` 的所有安装、更新、卸载、服务控制、备份、数据库恢复、proot 等命令全部并入 `fls-go` 子命令（例如 `fls-go backup create ...`、`fls-go service restart`、`fls-go proot pack-runtime ...`），不再需要单独携带 `fls-goctl`。
- **提供 Full 与 Lite 两种分发版本**：
  - **Full 完整包**（tar.gz / zip）：包含 `fls-go`、完整 manifest、说明文档与校验清单，适合常规安装与完整包升级。
  - **Lite 轻量版**：仅包含单个 `fls-go`（内嵌完整中文面板），下载即用，适合手动替换或 `install.sh --variant lite` 一键快速安装。
- **Magisk 模块分包支持**：打包脚本 `packaging/build-magisk-variants.mjs` 支持 `--profile both`（full 全语言运行时 + lite 精简 Python 运行时），可分别生成 `_full.zip` 与 `_lite.zip` 模块包。
- 首次安装自动生成随机初始密码与一键安装自动启动优化。

## 版本选择说明

| 版本类型 | 文件名示例 | 适合人群 |
|---|---|---|
| Full 完整包 | `fls-go_0.1.0-dev.28_linux_amd64.tar.gz` | 使用 systemd 托管、需要完整文档与清单的常规部署 |
| Lite 轻量版 | `fls-go_0.1.0-dev.28_linux_amd64_lite` | 只要单个二进制、手动替换或快速安装 |

Lite 版本同样支持在面板「系统设置 → 面板更新」中进行一键在线更新。
