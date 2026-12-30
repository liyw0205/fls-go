#!/system/bin/sh

SKIPUNZIP=1
[ "$BOOTMODE" = true ] || abort "请在 Magisk 或 KernelSU 管理器内安装本模块"
[ "$ARCH" = arm64 ] || abort "FLS Go 仅支持 64 位 ARM（arm64）Android"

# 管理器已解压并正在执行本脚本，不要替换它自身。
set_perm "$MODPATH" 0 0 0755 || abort "无法保护模块目录权限"
for file in module.prop service.sh action.sh uninstall.sh fls-go rootfs.tar.gz rootfs.json ANDROID.md RUNNING.md LICENSE THIRD_PARTY_NOTICES; do
  unzip -p "$ZIPFILE" "$file" >"$MODPATH/$file" || abort "无法解压 $file"
  case "$file" in
    *.sh|fls-go) mode=0755 ;;
    *) mode=0644 ;;
  esac
  set_perm "$MODPATH/$file" 0 0 "$mode" || abort "无法设置 $file 的权限"
done
"$MODPATH/fls-go" version >/dev/null || abort "原生 FLS Go 程序无法在这台设备上运行"
ui_print "FLS Go 已安装，重启后原生服务自动启动。"
ui_print "本机访问地址：http://127.0.0.1:5700/（未另行设置端口时）。"
ui_print "全新安装默认允许其他设备连接，请仅在可信网络下使用。"
ui_print "如需收紧为仅本机访问，可在授权的 root shell 里运行 action.sh local。"
ui_print "模块已随包附带校验锁定的 Debian rootfs（无需联网下载）。"
ui_print "重启后在面板「运行环境」页点「安装 Linux 运行环境」即可启用 Python 等解释器。"
