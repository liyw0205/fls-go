import { msg } from './i18n'

// Friendly labels for technical operation and job identifiers shown in the UI.
export const operationStateLabels: Record<string, string> = {
  prepared: '已准备', accepted: '已接收', queued: '排队中', running: '运行中', succeeded: '已成功',
  failed: '已失败', cancelled: '已取消', partial: '部分完成', unknown: '结果未知', rejected: '已拒绝',
}

export const operationKindLabels: Record<string, string> = {
  'tasks.bulk': '批量任务操作', 'tasks.run': '运行任务', 'tasks.stop': '停止任务', 'tasks.copy': '复制任务',
  'tasks.create': '新建任务', 'tasks.update': '保存任务', 'tasks.delete': '删除任务', 'tasks.enabled': '启用或停用任务',
  'tasks.pinned': '置顶或取消置顶任务', 'tasks.retry': '重试任务', 'tasks.collection': '调整任务合集',
  'tasks.cron': '更新任务定时规则', 'tasks.config.update': '更新任务配置', 'tasks.file-references.update': '更新任务文件路径',
  'collections.create': '新建合集', 'collections.update': '保存合集', 'collections.delete': '删除合集',
  'collections.members.add': '添加任务到合集', 'collections.members.remove': '从合集移除任务',
  'scripts.repo_pull': '下载脚本仓库', 'scripts.online_install': '安装在线脚本', 'scripts.online_refresh': '刷新在线脚本目录',
  'scripts.debug': '调试脚本', 'scripts.create': '新建脚本', 'scripts.update': '保存脚本', 'scripts.copy': '复制脚本', 'scripts.change': '重命名、移动或删除脚本',
  'scripts.change.verify': '确认脚本变更', 'scripts.directory.create': '新建目录', 'scripts.import': '导入脚本',
  'dependencies.install': '安装 Python 包', 'runners.install': '安装运行环境', 'chrootenv.prepare': '安装或重建 Linux 运行环境',
  'environment.create': '新建变量', 'environment.update': '修改变量', 'environment.delete': '删除变量',
  'environment.group.create': '新建环境变量分组', 'environment.group.update': '修改环境变量分组', 'environment.group.delete': '删除环境变量分组',
  'environment.import': '批量导入环境变量', 'environment.export': '导出环境变量',
  'environment.batch.move': '批量移动变量', 'environment.batch.delete': '批量删除变量',
  'environment.account.create': '新增变量账号', 'environment.account.update': '修改变量账号',
  'subscriptions.install': '安装订阅依赖',
  'subscriptions.create': '新建订阅', 'subscriptions.update': '保存订阅', 'subscriptions.delete': '删除订阅', 'subscriptions.sync': '同步订阅',
  'logs.delete': '删除日志', 'logs.policy.update': '更新日志清理设置',
  'notifications.create': '新建通知渠道', 'notifications.update': '保存通知渠道', 'notifications.delete': '删除通知渠道',
  'notifications.test': '测试发送通知', 'notifications.defaults': '更新默认通知策略', 'notifications.event': '系统通知提醒', 'notifications.script': '脚本主动通知', 'notifications.page_open': '页面打开提醒',
  'proxies.create': '新建代理', 'proxies.update': '保存代理', 'proxies.delete': '删除代理', 'proxies.check': '检测代理',
  'service.control': '服务控制', 'operations.reconcile': '确认操作结果', 'jobs.cancel': '取消后台任务',
  'bots.telegram.test': '测试 Telegram 机器人', 'bots.qq.test': '测试 QQ 机器人', 'bots.onebot-v11.test': '测试 OneBot 机器人',
  'bots.telegram.configure': '保存 Telegram 机器人配置', 'bots.qq.configure': '保存 QQ 机器人配置', 'bots.onebot-v11.configure': '保存 OneBot 机器人配置',
  'bots.configure': '保存机器人配置', 'bots.binding.create': '生成机器人身份绑定', 'bots.binding.delete': '删除机器人身份绑定',
  'bots.telegram.command': 'Telegram 指令响应', 'bots.qq.command': 'QQ 机器人指令响应', 'bots.onebot-v11.command': 'OneBot 指令响应',
  'backups.restore': '恢复备份', 'backups.create': '创建备份', 'backups.delete': '删除备份',
  'backups.webdav_auto': 'WebDAV 自动备份',
  'backups.webdav.schedule': '保存 WebDAV 自动备份计划',
  'proxies.check_retry': '重新检测代理', 'service.restart': '重启服务', 'settings.panel.update': '保存面板设置', 'onboarding.skip': '跳过首次配置', 'onboarding.configure': '保存首次配置',
  'onboarding.skip.notification': '跳过通知配置', 'onboarding.skip.bots': '跳过机器人配置',
  'onboarding.configure.notification': '保存通知配置', 'onboarding.configure.bots': '保存机器人配置',
}


export function operationKindLabel(kind: string): string { return msg(operationKindLabels[kind] ?? kind) }

const targetPageNames: Record<string, string> = {
  dashboard: '仪表盘', onboarding: '首次配置', service: '服务状态', operations: '操作记录', operation: '操作记录',
  tasks: '任务', 'task-new': '新建任务', 'task-edit': '编辑任务', 'task-config': '任务配置', scripts: '脚本文件',
  collections: '合集', collection: '合集详情', runs: '运行记录', run: '运行详情', proxies: '代理',
  notifications: '通知渠道', bots: '机器人', environment: '环境变量', backups: '备份与恢复', settings: '系统设置',
  security: '账户安全', logs: '日志管理', dependencies: '运行环境', 'online-scripts': '在线脚本', subscriptions: '订阅管理',
}

export function referenceTargetLabel(target?: string): string {
  if (!target) return msg('未命名操作')
  if (target.startsWith('subscriptions.sync.sub_')) return msg('同步订阅')
  const pageMatch = target.match(/^notifications\.page_open\.(.+)$/)
  if (pageMatch) return msg('页面打开提醒（{page}）', { page: msg(targetPageNames[pageMatch[1]] ?? pageMatch[1]) })
  if (target === 'jobs.proxy_check') return msg('代理连接/质量检测')
  if (target === 'jobs.proxy_check_retry') return msg('重新检测代理')
  return operationKindLabel(target)
}
