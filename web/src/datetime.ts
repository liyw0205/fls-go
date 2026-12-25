export function formatDateTime(value?: string | null): string {
  if (!value) return '未记录'
  const time = Date.parse(value)
  if (!Number.isFinite(time)) return value
  const d = new Date(time)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}
