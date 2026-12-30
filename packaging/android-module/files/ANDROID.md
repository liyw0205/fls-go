# FLS Go 原生 Android 模块 / Native Android module

- 在 Magisk 或 KernelSU 管理器里直接安装 ZIP，安装后重启。只支持 64 位 ARM Android，不需要 Termux、PRoot 或网络下载。
- 在本机打开 `http://127.0.0.1:5700/`。新装默认允许其他设备连接；已有模块的本机设置不会自动放宽。如果旧服务占用此端口，请先停用。模块不会自动迁移其他安装的数据。
- 数据保存在 `/data/adb/fls-go-native/`，仅 root 可访问。首次登录密码在该目录的 `initial-credentials.json`，不在服务日志中。卸载保留数据。
- 在授权的 root shell 中运行 `sh /data/adb/modules/fls-go-native/action.sh local` 设为本机访问，使用 `lan` 恢复全网。设置会在重启后保留。用 `status` 查看进程、访问与运行环境状态（或 `action.sh runtime` 单查），用 `start`、`stop`、`restart` 管理进程。通过管理器更新、禁用或卸载后重启。
- 模块随包附带锁定摘要的 Debian Linux rootfs（`rootfs.tar.gz` + `rootfs.json`，校验值固定在发布锁文件里）。面板以 root 运行，在「依赖/运行环境」页点「安装 Linux 运行环境」即可从包内归档解包到 `/data/linux/fls-go/`（旧版曾放在模块数据目录内，升级后自动一次性迁移），无需下载；完成后可在同一页一键安装 Python、Bash、Node.js 等解释器（chroot 内 `apt-get` 安装），任务脚本自动经 chroot 调用它们。
- 重启保留运行环境：`service.sh` 开机自动重新挂载 `/data`、`/proc`、`/sys` 入口；数据与已装解释器都在 rootfs 目录内，不受面板重启影响。
- 模块升级保留：面板数据不受影响；rootfs 摘要未变则不重解，升级换了 rootfs 版本时面板提示「重建」，重建后按面板记录自动重装此前安装过的解释器（需要网络，进度与失败在作业日志可见，可稍后手动重装）。
- rootfs 内默认软件源 `deb.debian.org`、DNS `1.1.1.1`。面板以 root 运行。优先使用本机模式，仅在可信网络开放，只执行可信脚本。

Install the ARM64 ZIP in Magisk or KernelSU and reboot. The native panel runs without Termux or PRoot. Open `http://127.0.0.1:5700/` on the device. New installations allow network access; updates keep the saved setting. In an authorized root shell, `sh /data/adb/modules/fls-go-native/action.sh local` restricts access to this device; run `lan` to restore network access. Prefer local access because the panel runs as root. The root-only directory `/data/adb/fls-go-native/` holds your data and `initial-credentials.json`. It is not deleted when you remove the module.

The module now bundles a Linux rootfs (Debian) whose SHA-256 is pinned by the release lock (`rootfs.tar.gz` + `rootfs.json`). On the panel Dependencies page, "Install Linux runtime" unpacks that verified archive to `/data/linux/fls-go/` (an older copy under the module data directory is migrated automatically once) with no download required; afterwards Python, Bash, Node.js and other interpreters install with one click via `apt-get` inside the chroot, and task scripts run through it automatically. Reboots re-attach the rootfs mounts from `service.sh`, so the environment and installed interpreters persist. Module updates keep your data: if the bundled rootfs version changes, the panel asks you to rebuild it and then reinstalls the previously recorded interpreters (network needed; progress and failures appear in the job log). The rootfs ships the `deb.debian.org` mirror and `1.1.1.1` DNS by default.

## 首次安装的容器选择（音量键）

在管理器里点安装后、解压完成时会提示：音量上键 = 首次开机后台下载 proot 完整档 Linux 容器（Node/Java 等）；音量下键或不按键 30 秒 = 不下载（默认）。默认路径下，面板「运行环境」仍可用模块自带 chroot rootfs 按需安装 Python 等解释器；之后想补完整档容器，随时在 root shell 运行 `action.sh container full`，或点面板「运行环境」相关入口。下载都带 5 源加速回退并最终直连，按发布清单的 SHA-256 校验，失败不影响面板使用。
