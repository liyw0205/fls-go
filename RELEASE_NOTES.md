本版新增「WebDAV 远程备份」与「运行历史自动清理」，数据库 schema 升级到 44。

### 本版变化

- **WebDAV 远程备份**：`/backups` 页新增「WebDAV 远程备份」卡片。可以配置 WebDAV 地址、目录、用户名与密码（密码只写不回显，`password` 传空保持、非空替换、`clear_password` 清空，revision 乐观锁冲突返回 409）；「测试连接」对目标执行 PROPFIND → MKCOL → 写入 64 字节探针 → 读回比对 → 删除探针，结果持久化并给出失败分类；远端列表只展示符合归档命名规则的文件；支持把本地已有备份或新建备份推送到网盘（上传后 HEAD 核对大小），也支持删除远端文件。从网盘恢复时先把归档下载到私有临时文件、校验摘要，再走与本地归档完全相同的暂存 + 重启激活流水线，临时文件无论成功失败都会删除。
- **运行历史与后台作业自动清理**：面板设置页新增「运行历史与作业清理」，可设置保留天数（0..3650，0 为关闭，默认关闭），后台每小时检查一次，也能手动「立即清理一次」。只删除超过保留天数且已进入终态的 runs（`success/failed/timeout/stopped/start_failed` 且 `slot_released=1`、非旧版迁移账本）与 jobs（`succeeded/failed/cancelled/partial`）及其附属明细与不再被引用的日志行/磁盘文件；`unknown`、未释放、未终态、旧版迁移记录、`operations` 回执与 `tasks` 任务定义一律保留。删除按 100 条一批在小事务中完成，事务内暂停并重建保护性触发器，外键完整性校验结果为 0。
- **schema 升级**：数据库 schema 42 → 44，新增 `webdav_backups` 与 `cleanup_settings` 两张表，升级自动迁移，不破坏既有数据。升级后请使用新包内、安装根之外的管理器启动跨 schema 更新。
- **代理与契约**：功能模块代理新增 `backup` scope（WebDAV 默认直连，可在代理总览中单独为该模块绑定）；新增 `docs/webdav-cleanup-openapi.json` 契约，`docs/RUNNING.md` 与 `README.md` 同步说明语义。

### 下载 / Downloads

- 标准包：`fls-go_0.1.9_linux_amd64.tar.gz`、`fls-go_0.1.9_linux_arm64.tar.gz`、`fls-go_0.1.9_termux_arm64.tar.gz`、`fls-go_0.1.9_android_module_arm64.zip`，配 `SHA256SUMS` 校验。
- 精简包（3 个裸程序）：配 `SHA256SUMS-lite` 成套校验。
- 完整清单与逐目标验证记录见 `release-manifest.json`；容器归档仍使用独立的 `runtime-v1` 发布。

### 验证范围（诚实说明）

本正式版基于本机全量验证：`scripts/check-local.sh` EXIT=0（Go 全部包单元/契约/集成、前端 61 文件 711 项单测与构建）、Playwright 50 项端到端全部通过。WebDAV 只在本地内存 fake server 上验证过，未连接真实公网 WebDAV；备份恢复的真实重启激活未在 e2e 中跑通，Go 测试覆盖了待重启标记。四个目标在干净原生主机上的生命周期烟测未执行，请先在隔离目录试用再用于重要工作负载。

### English summary

This release adds WebDAV remote backups and automatic history cleanup. The `/backups` page can save a WebDAV destination (write-only password, revision lock), test it with a probe write/read/delete, list valid remote archives, push local or newly created backups, delete remote files, and restore from WebDAV through the same staged-restore-and-restart pipeline as local archives (download goes to a private temp file that is always removed). The panel settings page adds a retention policy for terminal runs and jobs (0–3650 days, 0 disables, hourly check plus manual run now) that never deletes task definitions, operation receipts, unreleased, unknown or legacy records. Schema moves 42 → 44 with automatic migration. Verified by full local gates: check-local EXIT=0, 711 web unit tests, 50 Playwright e2e tests. Real public WebDAV servers and a live restart activation were not exercised; clean-host native smoke reports remain pending.
