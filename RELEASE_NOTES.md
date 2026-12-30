## fls-go v0.1.2 正式版

本版本将平台范围收敛为 4 个发布目标（Linux amd64 / arm64、Termux arm64、原生 Android 模块 ZIP），并为原生 Android 模块交付 chroot rootfs 脚本运行环境。

### 原生 Android 模块（Magisk / KernelSU）

- 模块 ZIP 随包附带 SHA-256 锁定在发布锁文件里的 Debian arm64 rootfs（`rootfs.tar.gz` + `rootfs.json`），安装面板运行环境不需要联网下载。
- 面板以 root 运行，在「运行环境」页点「安装 Linux 运行环境」即可校验并解包到 `/data/linux/fls-go`；随后 Python、Bash、Node.js、Lua 等解释器一键安装（chroot 内 apt），任务脚本自动经 chroot 调用，Python 包经 chroot 内 pip 管理。
- 重启后 `service.sh` 自动补挂载，运行环境与已装解释器保留；模块升级保留业务数据，rootfs 版本变化时面板提示重建并按记录自动重装解释器。旧版位于 `/data/adb/fls-go-native/rootfs` 的环境升级时自动迁移一次。
- `module.prop` 声明 `updateJson`，Magisk / KernelSU 管理器可直接提示模块更新。
- 面板与模块的用户可见提示、报错与日志已统一为中文。

### Termux 与旧版 APP

Linux 运行环境走 proot 路线，仍在开发中；本版继续提供 `termux_arm64` 原生程序包。

### 下载与校验

- 标准包：`fls-go_0.1.2_linux_amd64.tar.gz`、`fls-go_0.1.2_linux_arm64.tar.gz`、`fls-go_0.1.2_termux_arm64.tar.gz`、`fls-go_0.1.2_android_module_arm64.zip`，校验用 `SHA256SUMS`。
- 精简包（3 个裸程序）：`SHA256SUMS-lite` + `lite-manifest.json` 成套校验。
- 完整清单与逐目标验证记录见 `release-manifest.json` 与 `RELEASES.md`。

### 验证范围（诚实说明）

本正式版基于本机（arm64 Android）全量验证发布：31 个 Go 包单元/契约测试、安装脚本套件、发布链集成验证（确定性构建、篡改拒绝、身份绑定），以及真实 Debian 层上的 chroot 运行环境端到端实测（面板内解包、一键 apt 安装解释器、任务脚本执行、篡改归档拒绝、重建后自动重装）。四个目标在干净发行版原生主机上的安装生命周期烟测报告尚未产生，各目标的验证状态以 `release-manifest.json` 为准；请在隔离目录试用后再用于重要工作负载。

## fls-go v0.1.2 stable release

Four release targets (Linux amd64/arm64, Termux arm64, native Android module ZIP). The Magisk/KernelSU module now ships a SHA-256-pinned Debian rootfs: install the Linux runtime from the panel Dependencies page without any download, then install Python, Bash, Node.js, Lua and more with one click (apt inside the chroot); task scripts run through it automatically, reboots re-attach the mounts, and module upgrades preserve your data and offer to rebuild plus reinstall recorded interpreters. `module.prop` publishes `updateJson` so managers can offer in-app updates. All user-facing panel and module messages are unified in Chinese. This stable build is published on local full verification (unit/contract/integration suites plus on-device chroot end-to-end checks); native lifecycle smoke reports on clean distribution hosts have not been produced, see `release-manifest.json` per target, and trial in an isolated directory before critical workloads.

## 平台范围调整

fls-go 不再支持 Windows 和 Docker。从下一个开发预发布起，Release 只提供 4 个目标：Linux amd64、Linux arm64、Termux arm64 和原生 Android 模块 ZIP；精简包相应缩减为 3 个（linux_amd64、linux_arm64、termux_arm64）。已经发布的 `v0.1.2-dev.1` 资产全部保留可下载，包括 Windows 和 Docker 包，但这两个目标此后不再出新版本，相关文档也不再维护。

安卓模块（Magisk / KernelSU）当前仍是原生 Go 面板，不自带 Python 等脚本运行环境；后续版本计划用 chroot rootfs 为模块提供脚本运行环境。Termux 与旧版 APP 的 Linux 运行环境走 proot。这两条路线都在开发中，尚未交付，请以实际安装版本的说明为准。部署和测试今后一律在本机完成，不再依赖远程服务器验证。

fls-go no longer ships Windows or Docker builds. From the next development prerelease, releases provide four targets: Linux amd64, Linux arm64, Termux arm64, and the native Android module ZIP, with three Lite builds. Assets already published for `v0.1.2-dev.1` remain downloadable but receive no further updates. A chroot rootfs for the Android module and the proot runtime for Termux and the legacy app are planned; neither has shipped yet.

## fls-go v0.1.2-dev.1 全平台试用版

本版用于试用，不替代 `v0.1.1` 正式版。安装或更新时，请显式选择 `v0.1.2-dev.1`。不要直接升级生产实例。

下面描述的是这一版自身包含的目标，其中的 Windows 与 Docker 支持此后不再提供。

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
