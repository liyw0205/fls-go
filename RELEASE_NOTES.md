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

---

本版让「订阅管理」真正吃得下青龙仓库：任务定时自动换算、可直接读取青龙脚本自带的任务声明，并补上「依赖文件」，数据库 schema 升级到 47。

### 本版变化

- **青龙定时自动换算**：仓库里声明的 cron 在写入任务前先归一化，`?` 视为 `*`（青龙/Quartz 常用 `0 0 1 * * ?`），Quartz 的第 7 段通配年份会被丢弃，数字星期按青龙/Quartz 的「0 与 7 都是周日」重映射到面板沿用的「Monday=0」约定，范围/列表/步长/跨周区间都会展开。例：`0 0 8 * * 1` 落到周一、`0 0 8 * * 0` 或 `* * … 7` 落到周日、`0 0 8 * * 1-5` 落到周一至五、`0 0 2 1 * ? *` 落到每月 1 日 02:00；`MON-FRI` 这类名字写法保持原义。无法安全重写的写法原样保留，仍不合法时照旧「建为手动任务并在同步结果里告警」。**注意**：订阅自身的拉库定时只清理 `?` 与年份，数字星期仍按面板语义（`1` 为周二），以免已保存的订阅被悄悄挪时间；订阅表单里也加了这条提示。
- **读取青龙脚本的任务声明**：没有 `tasks.json` 时，订阅会读取仓库自带的声明——`sample_task.py`/`sample.js` 之类的并列数组 `task_name`/`taskname`、`task_cron`/`taskcron`、`task_command`、`task_category`（Python 赋值和 JS `const` 都支持，按下标对齐，缺名字时回退为脚本名），以及每个脚本头部注释里的 `name:`/`cron:`（同时支持中文 `任务名称:`/`定时规则:`、全角冒号、`#`/`//`/`/* */` 与三引号 docstring；注释块结束即停止查找，代码里出现的 `cron:` 不会被误当声明）。任务来源顺序为 `tasks.json` → 青龙声明 → 目录扫描；声明文件本身以及它指向的脚本不会重复生成一条扫描任务。青龙「靠脚本调面板 API 建任务」的仓库需要自带 `tasks.json` 或写头部注释。
- **依赖文件**：订阅新增 `dependence`（对应 `ql repo` 的第 4 个参数，schema47 为 `subscriptions` 增加该列）。命中的文件照常随仓库复制到目标目录，但永不生成任务；同步结果以 `dependence` 计数并写入订阅的 `last_message`。白名单/黑名单/依赖三个正则会同时比对任务名、完整命令、脚本在仓库内的相对路径与文件名，因此青龙的关键词写法（`a|b`）和锚定路径写法（`^(GLaDOS/GLaDOS|V2EX/V2EX)\.py$`、`^notify\.py$`）都能直接沿用。
- **不参与转换的青龙特性**：定时类型为「间隔」的声明（面板只有 cron）、`task_private`/多用户白名单（面板为单账户）、脚本自带的 `task_env` 变量列表（订阅不会覆盖任务上的环境变量，需要按仓库同步变量请改用环境变量页的导入功能）。
- **schema 升级**：数据库 schema 46 → 47，仅新增 `subscriptions.dependence` 列（默认空字符串），升级自动迁移，不改动既有订阅与任务数据。跨 schema 更新请使用新包内、安装根之外的管理器。

### 下载 / Downloads

- 标准包：`fls-go_0.1.11_linux_amd64.tar.gz`、`fls-go_0.1.11_linux_arm64.tar.gz`、`fls-go_0.1.11_termux_arm64.tar.gz`、`fls-go_0.1.11_android_module_arm64.zip`，配 `SHA256SUMS` 校验。
- 精简包（3 个裸程序）：配 `SHA256SUMS-lite` 成套校验。
- 完整清单与逐目标验证记录见 `release-manifest.json`；容器归档仍使用独立的 `runtime-v1` 发布。

### 验证范围（诚实说明）

本正式版基于本机全量验证：`scripts/check-local.sh` EXIT=0（Go 全部包单元/契约/集成，含 schema 46→47 迁移与数据库一致性；前端 62 文件 722 项单测、类型检查与构建）、Playwright 50 项端到端全部通过。青龙兼容部分用真实本地 Git 仓库夹具验证了「`sample_task.py` 并列数组 + 脚本头部注释 + 依赖文件」的组合：声明任务的星期数字被正确重映射（周一/周日用例逐一断言，且断言归一化后的表达式仍被面板调度器接受）、声明文件与其指向的脚本不重复建任务、`notify.py` 随仓库复制但没有生成任务。青龙 cron 的星期映射、`?`、通配年份共有 14 个专项用例。青龙 API 集成型仓库（脚本自己调面板接口建任务）与真实公网青龙仓库的实测拉取未在本版验证，四个目标在干净原生主机上的生命周期烟测也未执行，请先在隔离目录试用再用于重要工作负载。

### English summary

This release makes subscriptions actually work with Qinglong repositories. Cron expressions coming from repository content are normalized before they reach a task: `?` becomes `*`, an unrestricted Quartz year field is dropped, and numeric weekdays are remapped from the Qinglong/Quartz convention (0 and 7 are Sunday) to the panel's Monday=0 convention, including ranges, lists, steps and wrapped ranges — so `0 0 8 * * 1` fires on Monday and `0 0 8 * * 0` on Sunday. A subscription's own pull schedule only has `?` and the year cleaned up, so existing schedules keep their meaning. When a repository has no `tasks.json`, the panel now reads Qinglong declarations: parallel `task_name`/`task_cron`/`task_command`/`task_category` arrays in a `sample_task.py`-style file (Python or JS) and `name:`/`cron:` lines in each script's leading comment block. A new `dependence` pattern (schema 47, the fourth `ql repo` argument) copies matching files with the repository but never schedules them, and whitelist/blacklist/dependence regexes are matched against the task name, the full command and the repository-relative script path, so both Qinglong keyword style and anchored path patterns work as-is. Qinglong interval-type schedules, `task_private`/multi-user options and per-script `task_env` lists are not mapped. Schema moves 46 → 47 by adding one column with an empty default. Verified by full local gates: check-local EXIT=0 (including the 46→47 migration), 722 web unit tests, 50 Playwright end-to-end tests, plus fixture-based Qinglong tests and 14 dedicated cron-mapping cases. Real public Qinglong repositories and clean-host native lifecycle smoke reports were not exercised.
