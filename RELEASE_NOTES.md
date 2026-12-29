## fls-go v0.1.2-dev.1 全平台试用版

本版用于试用，不替代 `v0.1.1` 正式版。安装或更新时，请显式选择 `v0.1.2-dev.1`。不要直接升级生产实例。

### 安装和运行有什么变化

- 新安装默认监听所有 IPv4 网卡。只在同一台设备访问时，用 `--local`。更新保留原有访问范围和端口；不要把面板直接暴露给公网。
- 在运行设备的数据目录读取 `initial-credentials.json` 中的首次登录密码。面板不再把密码写到普通日志中；已有账户不会重置。
- Linux、Termux、Windows 和 Docker 有独立的安装、更新和卸载命令。卸载保留数据；更新前请先备份。
- 「运行环境」按面板所在设备检测解释器。可自动安装时显示安装入口，否则说明如何手动配置。非 Windows 上的 `.bat` 和 `.ps1` 不可运行，已有文件仍可查看和编辑。

### 下载哪些文件

- 标准包和 Lite：Linux amd64 / arm64、Windows amd64 / arm64、Termux arm64。Lite 仍有完整的内嵌网页，但不带归档说明文件。分别使用 `SHA256SUMS` 和 `SHA256SUMS-lite` 校验。
- Magisk / KernelSU：原生 Android ARM64 ZIP，不需要 Termux 或 PRoot。模块以 root 运行，建议仅本机访问。刷入、开机和卸载仍需在实际设备上验证。
- Docker：amd64 / arm64 离线镜像，容器自带 shell、包管理器和证书，安装的运行环境保存在数据卷。详见 [Docker 使用说明](https://github.com/liyw0205/fls-go/blob/v0.1.2-dev.1/docs/DOCKER.md)。

This experimental prerelease does not replace the stable release. Select `v0.1.2-dev.1` explicitly and use a separate data directory for testing. New installs allow network access; use `--local` to restrict the panel to the device. Upgrades keep your data and network settings. Read the initial password on the host instead of in logs. The runtime page lists what the current host can run or install.

## v0.1.1 正式版

这个版本改进了代理选择与直连降级、移动端操作、备份与恢复，以及任务和运行记录页面。参阅 [v0.1.1 发布记录](https://github.com/liyw0205/fls-go/releases/tag/v0.1.1)。
