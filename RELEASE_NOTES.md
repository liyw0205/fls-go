本版完成订阅、环境账号、自动备份、回执容量和 Web 界面优化，数据库 schema 升级到 52。

### v0.1.12 变化

- 订阅支持历史分页、阶段进度、失败/依赖/占用明细、手动取消和 scheduler 只读投影。
- 青龙仓库清单识别覆盖根目录、`scripts/`、子目录、脚本头部声明和 `dependence` 文件规则；`task -l/-m/conc/desi` 支持账号选择、并发、整批停止/重试和脱敏日志。
- 新增依赖清单审阅与显式安装，安装前绑定清单 digest 和运行环境，支持防重、互斥、失败重试和 partial 结果。
- 全局环境变量支持稳定账号 ID、同名多账号、顺序、启停、JSON 导入导出和范围校验，旧 slot 0 单值 API 保持兼容。
- WebDAV 支持按面板时区自动备份、失败通知、计划归档轮转和隔离恢复；计划写入使用原操作回执幂等重放。
- 回执清理支持独立保留期和逻辑归档，释放活动容量但保留原 Operation、事件和请求身份。
- Web 界面补充中英文响应式字典、共享弹窗焦点管理、订阅/环境/备份/安全/通知等双宽浏览器场景。
- 修复在线脚本任务模板导入误用全目录版本的问题，改用脚本条目独立版本摘要。

### 验证范围

本地 `scripts/check-local.sh` 退出 0：Web typecheck、69 个 Vitest 文件/746 项、Vite 构建、workflow 17 项和全部 Go package 测试通过；全包 vet、actionlint、npm audit、govulncheck 通过。独立隔离 Chromium 全套 87 项通过。当前 Android 用户空间不支持 Go race 的 48-bit VA 要求；Linux/Termux/Android 原生生命周期和 GitHub Actions 当前提交远端验证未执行，详见 `docs/PLATFORM-ACCEPTANCE.md`。

