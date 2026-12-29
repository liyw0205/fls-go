import type { Runtime, RuntimeCatalog } from '../../../web/src/dependencies'

export const missingPython: Runtime = {
  name: 'python', label: 'Python', status: 'missing', command: '', version: '', error: '',
  install_supported: true, manual_url: '', reason: '请到「运行环境」安装 Python。',
}

export const unsupportedPowershell: Runtime = {
  name: 'powershell', label: 'PowerShell', status: 'unsupported', command: '', version: '', error: '',
  install_supported: false, manual_url: '', reason: 'PowerShell 脚本仅能在 Windows 运行。',
}

export const linuxRuntimes: RuntimeCatalog = { platform: 'linux', items: [missingPython, unsupportedPowershell] }
