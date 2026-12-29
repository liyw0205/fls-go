# FLS Go 原生 Android 模块 / Native Android module

- 在 Magisk 或 KernelSU 管理器里直接安装 ZIP，安装后重启。只支持 64 位 ARM Android，不需要 Termux、PRoot、Python 或网络下载。
- 在本机打开 `http://127.0.0.1:5700/`。新装默认允许其他设备连接；已有模块的本机设置不会自动放宽。如果旧服务占用此端口，请先停用。模块不会自动迁移其他安装的数据。
- 数据保存在 `/data/adb/fls-go-native/`，仅 root 可访问。首次登录密码在该目录的 `initial-credentials.json`，不在服务日志中。卸载保留数据。
- 在授权的 root shell 中运行 `sh /data/adb/modules/fls-go-native/action.sh local` 设为本机访问，使用 `lan` 恢复全网。设置会在重启后保留。用 `status` 查看进程和设置，或用 `start`、`stop`、`restart` 管理进程。通过管理器更新、禁用或卸载后重启。
- 面板以 root 运行。优先使用本机模式，仅在可信网络开放，只执行可信脚本。本版本模块不自带 Python 等脚本运行环境，需要时按面板提示自备兼容 Android 的解释器。后续版本计划通过 chroot rootfs 为模块提供 Python 等运行环境；该能力尚未实现。

Install the ARM64 ZIP in Magisk or KernelSU and reboot. The native panel runs without Termux or PRoot. Open `http://127.0.0.1:5700/` on the device. New installations allow network access; updates keep the saved setting. In an authorized root shell, `sh /data/adb/modules/fls-go-native/action.sh local` restricts access to this device; run `lan` to restore network access. Prefer local access because the panel runs as root. The root-only directory `/data/adb/fls-go-native/` holds your data and `initial-credentials.json`. It is not deleted when you remove the module. This build ships no script runtime, so bring your own Android-compatible interpreter; a later version is planned to provide Python and other runtimes through a chroot rootfs, which has not shipped yet.
