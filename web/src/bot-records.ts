import { api, ApiError } from './api'
import { isJob, isObject, type Job } from './models'

export const botCommandKinds = ['bots.telegram.command', 'bots.qq.command', 'bots.onebot-v11.command'] as const
export type BotCommandKind = typeof botCommandKinds[number]

export const botCommandKindLabels: Record<BotCommandKind, string> = {
  'bots.telegram.command': 'Telegram',
  'bots.qq.command': 'QQ 官方机器人',
  'bots.onebot-v11.command': 'OneBot v11',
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
