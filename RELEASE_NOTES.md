本版新增青龙生态兼容的三项能力：脚本主动发通知（notify.py / sendNotify.js 兼容）、订阅管理（定时拉库 + 白/黑名单 + 自动增删任务）、环境变量分组与批量导入导出，数据库 schema 升级到 46。

### 本版变化

- **脚本主动发通知**：任务运行时面板注入只对该次运行有效的通知入口（仅监听 `127.0.0.1` 随机端口的 `/run-notify` + 一次性 Bearer token），脚本可直接沿用青龙写法 `from notify import send; send("标题","正文")` 或 `require('./sendNotify').sendNotify('标题','正文')`。兼容文件放在私有 `notify-compat/`（目录 0700、文件 0600、防符号链接），经 `PYTHONPATH`/`NODE_PATH`/`NODE_OPTIONS --require` 注入，脚本仓库里已有的同名文件优先。每条脚本消息按默认通知渠道扇出为一条 `notifications.script` 投递作业，正文按作业身份加密，公开记录只含 `script:{run_id}` 与渠道快照；没有可用渠道返回 503、单运行每分钟 30 次超出返回 429、空正文跳过。运行结束或重启后 token 立即失效，可在 `/notifications` 发送记录里查看「脚本主动通知」并显式重试。chroot 运行环境同样生效，token 不进命令行参数。
- **订阅管理**：schema45 新增 `subscriptions` 与 `subscription_tasks`。按 cron 或手动触发异步同步，把 Git 仓库拉到 `scripts/` 下的目标目录，按扩展名与白名单/黑名单正则筛选脚本，再依据仓库的 `tasks.json`（可关）或目录扫描自动新增、更新、删除托管任务；正在运行的任务不会被自动删除，同一订阅同时只允许一个同步。删除订阅只解除托管关系，已创建的任务保留。`/subscriptions` 页面提供分页列表、新建/编辑（revision 冲突检测）、立即同步、托管任务查看与删除确认，写入沿用原请求幂等与未知结果恢复。接口契约见 `docs/subscriptions-openapi.json`。
- **环境变量分组与批量导入导出**：schema46 新增 `environment_groups`，全局环境变量上限由 200 提升到 2000（任务级仍为 200），变量可归属分组，删除分组只清空 `group_id` 不删变量。`/environment` 支持 `.env` 文本批量导入（`export`、单/双引号、`\n`/`\t`/`\"`/`\\` 转义、多行引号值、`#` 注释，解析错误带行号；同名变量可选跳过或覆盖，可指定目标分组）与导出（含值或仅模板、可按分组），导出回执只记录键名，明文由只读导出接口按需流式下载。所有值继续使用实例密钥加密，不进 Operation 回执、`result_json` 或浏览器存储。契约见 `docs/environment-openapi.json`。
- **schema 升级**：数据库 schema 44 → 46，新增 `subscriptions`、`subscription_tasks`、`environment_groups` 并给 `environment` 增加 `group_id` 列，升级自动迁移，不破坏既有数据。跨 schema 更新请使用新包内、安装根之外的管理器。

### 下载 / Downloads

- 标准包：`fls-go_0.1.10_linux_amd64.tar.gz`、`fls-go_0.1.10_linux_arm64.tar.gz`、`fls-go_0.1.10_termux_arm64.tar.gz`、`fls-go_0.1.10_android_module_arm64.zip`，配 `SHA256SUMS` 校验。
- 精简包（3 个裸程序）：配 `SHA256SUMS-lite` 成套校验。
- 完整清单与逐目标验证记录见 `release-manifest.json`；容器归档仍使用独立的 `runtime-v1` 发布。

### 验证范围（诚实说明）

本正式版基于本机全量验证：`scripts/check-local.sh` EXIT=0（Go 全部包单元/契约/集成，前端 62 文件 721 项单测与构建、类型检查）、Playwright 50 项端到端全部通过。订阅拉库用本机 Git 仓库真实验证了新增/更新/删除任务、白黑名单过滤与运行中任务保护；脚本主动发通知在真实运行进程中验证了 Python/Node 兼容入口、渠道扇出与限流；`.env` 解析、导入冲突策略与「明文不入回执」有定向用例覆盖。新增页面（`/subscriptions` 与环境变量导入导出弹窗）尚无专属浏览器端到端场景，四个目标在干净原生主机上的生命周期烟测也未执行，请先在隔离目录试用再用于重要工作负载。

### English summary

This release adds three Qinglong-ecosystem compatibility features. Scripts can now send panel notifications using the familiar Qinglong entry points (`notify.py` / `sendNotify.js`): each run receives a loopback-only endpoint plus a one-shot bearer token, the compatibility shims are injected through `PYTHONPATH`/`NODE_PATH`/`NODE_OPTIONS`, and every script message fans out to the enabled default channels as an encrypted `notifications.script` job. Subscription management (schema 45) pulls a Git repository into `scripts/` on a cron schedule or on demand, filters discovered scripts by extension and whitelist/blacklist regex, and reconciles managed tasks from `tasks.json` or a directory scan; running tasks are never auto-deleted, one sync per subscription is allowed at a time, and deleting a subscription keeps its tasks. Global environment variables (schema 46) gain groups, a 2000-item global cap (task scope stays at 200), `.env` bulk import with skip/overwrite conflict handling, and on-demand plaintext export streamed through a read-only endpoint whose receipts record key names only. Schema moves 44 → 46 with automatic migration. Verified by full local gates: check-local EXIT=0, 721 web unit tests, 50 Playwright end-to-end tests. The new pages have no dedicated browser end-to-end specs yet, and clean-host native lifecycle smoke reports were not produced.
