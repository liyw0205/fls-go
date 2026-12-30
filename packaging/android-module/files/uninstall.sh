#!/system/bin/sh

MODDIR=${0%/*}
# 管理器会删除模块自身文件；这里只停止服务并保留业务数据（含已解包的 rootfs）。
exec sh "$MODDIR/action.sh" stop
