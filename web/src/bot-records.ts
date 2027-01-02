import { api, ApiError } from './api'
import { isJob, isObject, type Job } from './models'

export const botCommandKinds = ['bots.telegram.command', 'bots.qq.command', 'bots.onebot-v11.command'] as const
export type BotCommandKind = typeof botCommandKinds[number]

export const botCommandKindLabels: Record<BotCommandKind, string> = {
  'bots.telegram.command': 'Telegram',
  'bots.qq.command': 'QQ 官方机器人',
  'bots.onebot-v11.command': 'OneBot v11',
}

export const botCodeLabels: Record<string, string> = {
  bot_unauthorized: 'Token 或密钥无效',
  bot_forbidden: '连接被拒绝',
  bot_consumer_conflict: '已有其他程序在接收消息',
  bot_connection_unavailable: '连接不可用',
  bot_rate_limited: '请求过于频繁',
  bot_command_pending: '命令保存失败',
  bot_changed: '配置已更新',
  bot_stopped: '已停止接收消息',
  bot_not_connected: '未连接',
  bot_identity_mismatch: '机器人身份不匹配',
  bot_identity_revoked: '机器人身份绑定已撤销',
  bot_reply_failed: '机器人回复失败',
  bot_reply_unknown: '无法确认机器人回复是否送达',
  invalid_configuration: '配置无效',
}

export interface JobPage {
  items: Job[]
  page: number
  page_size: number
  total: number
}

const pageSize = 100

export async function listBotCommandJobs(kind: BotCommandKind, signal?: AbortSignal): Promise<JobPage> {
  if (!botCommandKinds.includes(kind)) throw new ApiError('invalid_request')
  return api.request('jobs', (value, status): value is JobPage => status === 200
    && isObject(value) && Object.keys(value).length === 4
    && Array.isArray(value.items) && value.items.length <= pageSize && value.items.every(isJob)
    && value.items.every(job => job.kind === kind && job.resource_type === 'bot_command')
    && Number.isSafeInteger(value.page) && value.page === 1
    && value.page_size === pageSize
    && Number.isSafeInteger(value.total) && Number(value.total) >= value.items.length,
  { query: { kind, page: 1, page_size: pageSize }, signal })
}
