import { locale, msg } from './i18n'

// Older subscriptions store a plain text summary, without structured history.
export function subscriptionMessage(value: string) {
  if (locale.value === 'zh-CN') return value
  const git = /^git (\S+) 失败：(.+)$/.exec(value)
  if (git) return msg('git {command} 失败：{reason}', { command: git[1]!, reason: msg(git[2]!) })
  const summary = /^新增 (\d+)，更新 (\d+)，删除 (\d+)，未变 (\d+)，过滤 (\d+)(?:，依赖文件 (\d+))?(?:，占用跳过 (\d+))?(?:；(.*))?$/.exec(value)
  if (!summary) return warning(value)
  const [, created, updated, deleted, unchanged, filtered, dependencies, busy, warnings] = summary
  return msg('新增 {created}，更新 {updated}，删除 {deleted}，未变 {unchanged}，过滤 {filtered}', {
    created: created!, updated: updated!, deleted: deleted!, unchanged: unchanged!, filtered: filtered!,
  }) + (dependencies ? msg('，依赖文件 {count}', { count: dependencies }) : '')
    + (busy ? msg('，占用跳过 {count}', { count: busy }) : '')
    + (warnings ? ' · ' + warnings.split('；').map(warning).join(' · ') : '')
}

function warning(value: string) {
  const match = /^任务 (.+) (的配置文件路径无效，已忽略|的定时表达式无效，已设为手动触发|同时限制日期和星期，面板仅在两者都匹配时执行)$/.exec(value)
  return match ? msg(`任务 {name} ${match[2]}`, { name: match[1]! }) : msg(value)
}
