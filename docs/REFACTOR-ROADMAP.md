# FLS 到 fls-go 重构方案与进度

> 平台范围（2026-12-29 起）：Windows 与 Docker 目标已取消，其实现、脚本与验收项已从计划中移除；下文保留的历史阶段与验收记录仅作过程存档。当前发布目标为 Linux amd64/arm64、Termux arm64 和原生 Android 模块 ZIP。安卓模块的 chroot rootfs 脚本运行环境已随 v0.1.2 交付（ZIP 附带锁定层，面板「运行环境」一键解包/装解释器，真机刷入验收仍列 D13）；Termux 与旧版 APP 走 proot 路线，容器归档自 runtime-v1 起独立于程序版本发布（见 RUNNING.md「容器发布与加速源」），一键脚本与模块音量键在首次安装时选择档位，后续环境经面板补装。

本文统一记录旧版 `fls` 的功能迁移和 `fls-go` 的后续开发，不另建重复清单。旧版范围参考 `fls/README.md`、`fls/docs/COMMANDS.md` 和 `fls/fls_manager/routes/`；实现边界见[项目说明](PROJECT.md)与[运行说明](RUNNING.md)。

导航：[已实现](#已实现) · [待开发](#待开发) · [待验收](#待验收) · [推进顺序](#当前推进顺序) · [验证依据](#已实现项的验证依据) · [推进规则](#推进与验收规则)。

## 状态口径

- 下方旧 D01–D13 进度表为旧版功能迁移口径，日期和计数保持历史口径，不包含 2027-01-02 用户要求的新一轮“交接优化”子项。当前优化进度与本地证据单独记在本节，避免把 release/platform 未验算成已交付。
- **2027-01-02 交接优化轮次状态**：P0 可本地验证的工作流空矩阵保护、Web 双宽/交互覆盖、共享弹窗焦点与多语言已落地；P1 订阅历史、青龙命令/多账号、依赖清单显式安装已接通；P2 环境多账号、WebDAV 自动计划/只归档本计划的轮转、回执保留配额、订阅批量同步扫描优化和英文界面已落地。已随 `v0.1.12` 发布（本机构建校验后手工发布，11 个资产已回读核对；tag 指向 `2c3b889`）。`GO_TEST_PARALLEL=2 bash scripts/check-local.sh` 退出0（全仓 Go 包串行测试、Web 70文件/747项、typecheck/build、工作流17项），完整 Chromium 91 项通过，全包 vet、`npm audit`、actionlint、govulncheck 均通过。仍未完成的是：受支持 48-bit VA runner 上的 race、远端 Actions 关闭导致当前提交没有远端 CI/Playwright/发布资产验证、以及各目标干净原生主机生命周期。平台硬件项参见[平台验收记录](PLATFORM-ACCEPTANCE.md)。
- **2027-01-02 发布后补充**：按路由盘点发现 `/bots` 与 `/setup` 是没有 Chromium 端到端覆盖的主页面，新增 `tests/web/e2e/bots.spec.ts`（本机假 Telegram API 下真实保存/启用/`getMe` 身份检测、一次性绑定码经真实 `/bind` 消息完成绑定、撤销绑定、保存丢响应后按原回执恢复且 PUT 只发一次，并核对令牌与绑定码不落浏览器存储、360/1280 宽度不溢出）与 `tests/web/e2e/setup.spec.ts`（首次初始化页面的输入校验、创建成功但响应丢失后确认已存在并转登录且不重复提交、随后正常登录，360/1280 两宽）。同时发现并修复共享弹窗焦点管理未覆盖手写弹窗：`dialog-focus` 改为按层记录各自持有的 `inert`（确认弹窗关闭后下层弹窗恢复可交互，嵌套不泄漏），并为通知、在线脚本、运行/脚本/任务详情与删除、代理检测、更新日志、日志/选择/搜索浮窗、备份弹窗接入 Esc、Tab 循环、背景不可交互和归焦；新增 `tests/web/unit/dialog-stack.test.ts` 覆盖嵌套关闭。全量 Chromium 91 项与 Web 747 项单测重跑通过。
- 核对日期：2027-01-01；D03.2 的重命名/删除、任务配置引用显式映射及账本生命周期、D03.4 仓库拉取、D03.5 脚本调试、D04 在线脚本、D05 业务备份与恢复、D08 全局环境变量、D09 面板设置和 D10 账户安全界面已有定向实现和验证。D03.2 的重命名/删除、丢响应恢复、任务配置路径映射与窄/宽视口，以及 D03.4 本机 HTTP Git 仓库拉取、进度、丢响应恢复、目标发布和 URL 不落本地存储，已完成 Termux Chromium 真实浏览器联验；其余浏览器流程及平台核验仍按待验收边界记录。未知结果通过原请求核验，不重发、不重新发布、不自动回滚。平台原生验收与发布门禁仍未通过。
- `[x]` 为源码已实现且有针对性验证证据的能力；“待开发”中的 `[ ]` 为尚未实现的能力或部分实现模块的剩余缺口。已有实现但尚缺的端到端或发布验收单列“待验收”，不重复列成开发任务。
- 部分实现的模块拆开记录：已经可用的能力保留在“已实现”，剩余能力只列入“待开发”，不把整个模块提前标为完成。
- 只有实际代码开发已开始才标注“开发中”，调查或设计不算实现。“开发中”仍归入待开发，已有但未验证的代码不能标记 `[x]`；源码完成、验收、提交和发行状态分别记录。
- 本清单描述源码能力，不代表最新发行包或正式平台验收；条目大小不同且包含新增能力，不据此计算旧版迁移百分比。
- `fls-go` 是独立实现，不会自动读取旧实例；导入数据不等于相关业务功能已经交付。

## 进度总览

| 分类 | 清单项数 | 内容与下一步 |
| --- | --- | --- |
| 已实现 `[x]` | 72 | 基础工程、认证与通知/Bot 向导、任务与合集、执行与历史、代理、日志管理、脚本读写、D03.1 文本创建、D03.2 预览/目录创建/重命名删除/引用映射及变更账本生命周期、D03.3 通用文件导入、D03.4 仓库拉取、D03.5 脚本调试、D04 在线脚本、D05 业务备份与恢复、D06 依赖与运行器、D08 全局环境变量、D09 面板配置、D10 账户安全界面、D11 系统安装与服务控制、D12 更新流程、通知、旧数据导入、三适配器 Bot 接入与通知目标 |
| 待开发 P2 `[ ]` | 1 个可交付子项 | D13：Android 旧部署链路 |
| 待验收 `[ ]` | 2 | D03.2、D08 及代理/通知流程的真实浏览器联验，以及平台原生验收；已通过阶段核验的 Bot 流程不重复列入 |

共72项已实现、1个可交付开发子项待完成（P2 1项）、2项待验收。待开发只按可交付子项统计；D03 无剩余开发子项，D04–D12 源码已实现，D13 剩余1项。D11 已有源码和定向证据，原生主机核验移到待验收；D12 补齐 Windows helper 及原结果查询后移到已实现。曾经实现的视频源收藏能力已于 2026-12-20 整体移除（见阶段表），不计入当前已实现项。这不是完成百分比，也不是发行包功能统计。

此前“11项待开发”统计的是 D03–D13 共11个模块，已实现却按更细的能力项累计，粒度不一致。统一为可交付子项后，D03 内完成子项会减少待开发总数，不再停留在11。按当前子项口径回看，D03.3 完成前剩余13项、完成后剩余12项；D03.4 完成后剩余11项；D03.5 完成后剩余10项；D04 完成后剩余9项；D05 完成后剩余8项；D06 完成后剩余7项；D07 完成后剩余6项；D08 完成后剩余5项；D09 完成后当时剩余4项。统计变化来自已实现子项转移，未新增开发范围。

| 同一口径下的阶段 | 已实现能力项 | 剩余开发子项 | 变化依据 |
| --- | --- | --- | --- |
| D03.3 完成前 | 58 | 13 | D03.3–D03.5 共3项，D04–D13 共10项 |
| D03.3 通用导入完成后 | 59 | 12 | `5017bce` 完成一个子项，已实现加一、待开发减一 |
| D03.4 仓库拉取完成后 | 60 | 11 | 完成并验证一个子项，已实现加一、待开发减一 |
| D03.5 脚本调试完成后 | 61 | 10 | 完成并验证一个子项，已实现加一、待开发减一 |
| D04 在线脚本完成后 | 62 | 9 | 完成本项并验证两个恢复/路径边界，已实现加一、待开发减一 |
| D05 业务备份与恢复完成后 | 63 | 8 | 完整归档、预览校验和隔离恢复已实现并验证，已实现加一、待开发减一 |
| D06 依赖与运行器完成后 | 64 | 7 | 运行器检测、Python 包管理、受管安装作业和未知结果恢复已实现并验证，已实现加一、待开发减一 |
| D07 日志管理完成后 | 65 | 6 | 日志搜索/尾读/版本校验删除及账户保留策略已实现并验证，已实现加一、待开发减一 |
| D08 全局环境变量完成后 | 66 | 5 | 加密存储、修订保护、受控增改删 API/Web 管理及旧密文兼容已实现并验证，已实现加一、待开发减一 |
| D09 面板配置完成后 | 67 | 4 | 时间与运行参数修订保护、API/Web、原请求恢复和容量调整已实现并验证，已实现加一、待开发减一 |
| D10 账户安全界面完成后 | 68 | 3 | 复用认证后端的安全设置、敏感信息内存处理和会话撤销后重新登录流程已实现并验证，已实现加一、待开发减一 |
| D11 系统安装与服务控制源码完成后 | 69 | 2 | systemd/SCM、CLI 及面板控制已实现并有定向证据，原生验收独立保留；按统一口径移出待开发 |
| D12 更新流程源码完成后（当前） | 70 | 1 | 在线更新、受管服务协调、Windows 外部 helper 与原结果查询已实现并定向验证；Windows 原生验收独立保留 |
| 视频源收藏能力移除后（当前） | 69 | 1 | 该能力为本项目新增功能，不属于旧版迁移范围；2026-12-20 移除其源码、API、界面、契约与烟测，schema10 的 `video_favorites` 表仅作为不可变迁移历史保留，无对应 API 或界面 |

后续只在清单中的待开发子项完成并验证后转移计数；调查、代码草稿和已有能力的修复不算新完成项。拆分、合并或新增范围须另外说明，不能冒充开发进展。

阶段状态速览如下，只作导航，不增加清单计数：

| 阶段 | 标记 | 当前边界 |
| --- | --- | --- |
| D01 通知首次配置 | `[x]` 已实现 | 源码与阶段验证完成；剩余浏览器验收单列。 |
| D02.1–D02.6 Bot 接入、通知目标与首次配置 | `[x]` 已实现 | 全部子项源码与阶段验证完成，D02 开发关闭。 |
| D03.1 文本文件创建 | `[x]` 已实现 | `b008167` 已提交推送，含 API、界面、原请求恢复、契约和阶段验证。 |
| D03.2 只读预览与路径互斥基础 | `[x]` 已实现 | 认证预览、引用识别和创建/更新的父子路径互斥已验证，已随 `b05a42b` 推送；不含变更执行。 |
| D03.2 空目录创建 | `[x]` 已实现 | schema32 API、持久账本、无覆盖发布、Web 预览/确认和原请求恢复入口已接通；Web 专项、类型检查及构建通过。 |
| D03.2 重命名/删除执行 | `[x]` 已实现 | schema33 账本、执行路由、跨平台暂存/发布、任务/Run 协调、原请求查询和显式核验入口已接通；关键生命周期/恢复边界有定向验证。Termux Chromium 已联验 rename/delete、丢响应恢复、任务配置路径显式映射及360/1280像素视口；其他浏览器流程和平台原生验收仍另列。 |
| D03.2 完整生命周期与中断恢复 | `[x]` 已实现 | 账本关键状态与恢复边界已有定向验证；未知结果不自动重发、发布或回滚。真实浏览器和平台原生验收另列。 |
| D03.1–D03.5 脚本生命周期剩余能力 | `[x]` 已完成 | 脚本创建、变更/引用映射、通用导入、仓库拉取及调试均已实现；D03 不再有待开发子项，真实浏览器与平台原生验收仍单列。 |
| D04 在线脚本 | `[x]` 已实现 | 在线目录刷新、任务模板导入、安装作业、停止及日志恢复已接通并完成定向验证；目录条目新增可选 `category` 分类（源缺字段/超长/含控制字符按空分类降级，不拒绝目录），支持按分类精确筛选与分类汇总，旧缓存条目仍可读且快照哈希继续可核验；真实浏览器和平台原生验收另列。 |
| D05 业务备份与恢复 | `[x]` 已实现 | CLI 支持创建、全量预览校验及恢复到新运行根；平台原生验收仍另列。 |
| D06 依赖与运行器 | `[x]` 已实现 | 运行器检测、Python 包管理、受管安装作业及未知结果恢复已完成阶段验证；真实浏览器和平台原生验收另列。 |
| D07 日志管理 | `[x]` 已实现 | 列表检索、受限尾读、版本校验删除及账户保留策略已接通并完成定向验证；真实浏览器和平台原生验收另列。 |
| D08 全局环境变量管理 | `[x]` 已实现 | 加密存储、查询和受控增改删 API/Web 管理已接通并完成定向验证；真实浏览器和平台原生验收另列。 |
| D09 面板配置 | `[x]` 已实现 | 可写设置 API、配置页面、修订冲突、原请求恢复和容量变化已完成定向验证；真实浏览器和平台原生验收另列。 |
| D10 账户安全设置界面 | `[x]` 已实现 | `/security` 接通既有密码、TOTP 和认证通知 API；未知写入保持锁定，敏感信息不持久化，会话撤销后引导重新登录。类型检查、Web 定向用例、构建及 SPA 路由测试通过；真实浏览器和平台原生验收另列。 |
| D11–D12 系统安装与更新 | `[x]` 源码已实现 | systemd/SCM 安装、CLI 与面板控制、在线更新和 Windows 外部 helper/原结果查询已接通；平台原生验收仍未完成。 |
| D13 Android 旧部署链路 | `[ ]` 待原生验收 | 源码阶段已完成：独立根下 Linux 包校验/原子准备、runtime 清单/ELF 校验及无覆盖原子安装、proot 进程树监管、healthz 就绪确认、实例绑定状态/停止、来源锁定与双档 runtime，以及 Magisk/KernelSU 模块载荷和生命周期接入均已实现。arm64/armv7 既有组装与隔离根联验证据沿用。剩余交付门禁是具备 Magisk 或 KernelSU 的 root 测试设备上验证 `/data/adb` 安装、重启启动、模块升级/恢复和数据保留；普通 Termux app 无 root 权限，不能替代该验收。 |

源码完成不等于发行完成。`v0.1.0-dev.20` 是源码检查点，不代表正式发行；真实浏览器及平台原生发布门禁仍待验收。

## 已实现

### 基础工程与交付

- [x] Go 服务内嵌 Vue Web 前端，提供健康检查、服务信息、独立运行根与单实例锁。
- [x] SQLite 事务迁移与 checksum 校验、独立实例密钥、秘密加密；坏库或不匹配的密钥拒绝启动。
- [x] 基础 user 模式离线安装、更新、卸载；Linux/Termux 一键脚本下载并校验后调用离线管理器。
- [x] Linux x86_64/ARM64 与实验性 Termux ARM64 发行链路（Windows 发行链路已随平台收缩取消）。
- [x] schema 升级前的数据库一致性检查点，以及停止状态下恢复到全新运行根的管理器入口；不等于完整业务备份恢复。
- [x] D05 业务备份与恢复：打包数据库、匹配实例密钥、脚本、日志和业务数据；清单摘要、SQLite/schema/密钥校验及新运行根暂存发布均已接通，归档本身不加密。
- [x] **WebDAV 远端备份**：`/backups` 页新增「WebDAV 远程备份」卡片，支持配置（端点/目录/用户名/密码只写不读，revision 乐观锁）、连接测试（PROPFIND+MKCOL+64 字节探针读写删，结果持久化，失败分类）、远端列表（只列合法归档名）、从本地新建或已有备份推送（HEAD 核对大小）、删除远端文件、以及从 WebDAV 下载归档走与本地归档恢复完全相同的 `backups.restore` 暂存+重启激活闭环（临时文件必删、同一时间一个备份/恢复操作）。网络默认直连，可在功能代理绑定 `backup` scope。HTTP 契约见 `docs/webdav-cleanup-openapi.json`；Go/HTTP/前端单测与 360px 浏览器场景通过，真实公网 WebDAV 服务未验。
- [x] **运行历史与后台作业自动清理**：schema 44 `cleanup_settings`；面板设置页可设保留天数（0..3650，0 为关闭）并一键立即清理（0 时 400 `cleanup_disabled`）；每小时检查一次。仅删除超期的终态 runs（`success/failed/timeout/stopped/start_failed` 且 `slot_released=1`、非 legacy）与终态 jobs（`succeeded/failed/cancelled/partial`）及其附属明细（`run_submissions`/`run_schedules`/`run_notification_policies`/`job_submissions`/`proxy_checks`/`preflights`/`restores`/`deliveries`/`backups`），以及不再被引用的非 legacy 日志行和磁盘文件（复用 logmanage `DeleteExpired` 的文件身份校验）；`unknown`、未释放、未终态、legacy 迁移记录与 `operations` 回执、`tasks` 任务定义永不删除。删除在 100 条/批的小事务中进行，事务内暂停并重建保护性触发器，`PRAGMA foreign_key_check` 为 0。
- [x] 测试集中在仓库根目录 `tests/`，Go 包内测试通过 `scripts/go-tests.mjs` overlay 运行。

### 账户与认证

- [x] 本机账户初始化、用户名/密码登录、Cookie/Bearer 会话、退出撤销及 CSRF/Origin 校验。
- [x] TOTP 注册/确认/禁用、密码轮换 API，以及浏览器二次验证流程。
- [x] Telegram 登录验证码、渠道确认、持久冷却与显式重新发送；仅覆盖认证通知。
- [x] **D10 账户安全设置界面**：`/security` 接通密码轮换、TOTP 注册/确认/停用及 Telegram 验证配置/注册/停用；成功敏感变更撤销全部会话并返回重新登录。未知结果锁定、不自动重试；密码、TOTP 密钥和 Bot Token 只保留在页面内存。前端类型检查、密码轮换成功/响应丢失锁定用例、构建与 Go SPA 路由测试通过；真实浏览器和平台原生验收另列。
- [x] 旧令牌账户的停止状态本机 CLI 显式迁移，保留 MFA、业务数据和密钥。
- [x] 首次配置步骤与显式跳过状态持久化，兼容旧账户无需向导的状态；跳过不宣称已配置，通知与 Bot 成功确认分别见 D01、D02.5–D02.6。
- [x] **D01 首次配置通知接入**：向导内复用普通渠道管理、测试及投递历史，只能用同主体、原渠道修订及 Job version 匹配的成功 `notifications.test` 确认配置；确认不发送新通知，任务/系统事件和 unknown 不能冒充成功测试。schema25 保存配置证据，状态/revision 与原回执同事务提交；渠道后来变更或删除不改写原确认及重放结果。浏览器先保存原请求引用，不缓存秘密或配置正文；未知请求跨重挂载恢复，当前状态已完成也不能替代原回执，存储失败不发送，会话变化取消旧请求。认证和向导路由边界不放宽，旧 `skipped/not_required` 不改变，通知完成不提前完成 Bot。有效 Go/Web 用例、构建及独立程序升级/实际测试/强制重启联验通过；真实浏览器和平台原生验收另列。

### 任务与合集

- [x] 任务列表、搜索、筛选、分页、创建、编辑、复制、启停、置顶、删除和加密任务环境变量。
- [x] **任务级环境变量编辑**：对齐旧版任务编辑能力。`tasks.Input.Env` 改为按键补丁（字符串新增/覆盖、`null` 删除、未提及键保留原密文），空对象不再清空全部变量，避免一次无关保存把只写秘密抹掉；补丁沿用既有实例密钥加密、200 项/键名与值长度上限，超限整体回滚。Web 任务编辑页新增环境变量分区，展示既有键并支持覆盖值、删除与恢复、新增行，值只写不回显、不进草稿，未改动时请求体不含 `env`。任务复制与在线脚本导入改为逐键 upsert，行为不变。Go 服务/回执/密文重绑、HTTP 契约、Web 组件与模型单测及 360px 真实浏览器端到端（改备注不清空、覆盖/删除/新增后真实执行输出验证）通过；其他浏览器与平台原生验收另列。
- [x] **任务编辑页分区导航与浮窗选择器**：长表单拆为“基本信息/命令与配置/定时规则/代理与环境变量/通知/其他设置”分区并提供粘性分区导航，启用与置顶开关上移至名称备注之后；编辑页标题栏不再提供“新建任务”跳转。代理选择、通知自定义渠道、合集选择（筛选与批量移动）与功能代理/加速源选择统一改用叠加浮窗（触发行 + 对话框，支持搜索、分页、清除、Esc/遮罩关闭并归还焦点），不再在卡片内向下展开挤开后续字段；逐项排查后保留的内联展开只有纯信息披露：操作面板的后台任务输出、代理检查历史、依赖检测详情，以及在线脚本对话框内的“添加源”两字段小表单——它们只在原地展开一两行、不承担多选/分页浏览，改为浮窗反而多一层跳转。既有搜索/分页/延迟测试/未知请求恢复逻辑与窄屏不溢出约束一并迁移，e2e 校验编辑页在 360/1280 视口无横向滚动。
- [x] 单项及当前页批量操作的真实预览、确认、幂等回执、逐项作业状态与显式取消。
- [x] 原请求恢复和限定于未知 `tasks.bulk` 的原事务证据核对；不根据当前任务状态猜测历史结果。
- [x] **D08 全局环境变量管理**：变量名/值受严格长度和字符校验，值使用实例密钥加密存储；列表只返回 `value_set`、修订和时间，不返回秘密。创建、更新、删除均绑定版本和原请求回执，删除后同名重建保留修订代数，避免旧确认误删新值；执行时继续复用既有解密读取，旧导入密文兼容。Web 提供查询、增改删和未知请求恢复入口；定向 API、迁移、OpenAPI、Web 专项、类型检查、构建及受影响 Go 检查通过，真实浏览器和平台原生验收另列。
- [x] **D09 面板配置**：`/settings` 与 `/api/v1/settings/panel` 读写固定 UTC 时区、面板时间校准、全局超时、默认随机延迟、最大并发和排队上限；全部字段在同一修订事务中保存，范围严格校验，写入绑定原操作回执。未知结果保持锁定，跨挂载查询原请求，不自动重发；时间变化只请求异步 Cron 重载，回执 `scheduler_pending` 不冒充计划应用成功。容量缩小时不终止运行或删除已排队任务，新的 admission 按新上限执行；重启从持久设置初始化 Runner。Go HTTP/回执/CAS、Runner 排队容量、旧时间读取/超时/延迟兼容、Web 未知结果恢复、OpenAPI 1.2.0、类型检查和构建通过；真实浏览器及平台原生验收另列。
- [x] 合集 CRUD、搜索分页、成员管理、任务归属筛选与跨合集移动。
- [x] 合集成员整批原子变更 API，以及 Web 使用的逐项作业变更流程；两者的成功与回滚边界分别保留。

### 执行、历史与仪表盘

- [x] 手动与 Cron 执行、排队、延迟、超时、失败重试、停止和启动恢复；重启不接管旧 PID，也不自动重跑未知执行。
- [x] 原生运行历史筛选、分页、详情、原执行回执读取、认证日志下载和同条件完整 CSV 导出。
- [x] **D07 日志管理**：账户隔离搜索、身份校验后的有界尾读、版本绑定删除和自动保留策略；清理跳过活动/未知作业与迁移日志，只解除日志关联并保留 Run/Job 历史。
- [x] 仪表盘任务与当前主体运行统计、调度状态和最近运行记录。
- [x] 任务、原请求、作业及文件写入的未知结果恢复；恢复不自动重发业务动作。

### 依赖与运行器

- [x] **D06 依赖与运行器**：认证运行器检测及 Python 包搜索、分页、安装/卸载已接通；安装使用幂等 Job、4 MiB 输出上限及本人有界日志。取消和超时反映可能的部分副作用，退出码保留；重启不重跑，未知目标锁定并要求显式核对，未释放进程使用原受管句柄回收。

### 代理管理与执行

- [x] 代理分页搜索、CRUD API 与 Web 管理、任务表单代理选择；密码保留/替换/清除、加密存储、修订冲突和绑定任务的删除保护。返回 `password_set` 而非密码，变更与原回执同事务提交；浏览器只持久保存请求标识，未知请求跨重挂载保持锁定，不根据当前配置猜原结果。API、界面定向用例与隔离服务联验已通过；真实浏览器窄屏及端到端验收另列待验收。
- [x] 任务认领事务捕获选定代理，覆盖 HTTP/HTTPS/ALL_PROXY 的大小写变量并清除继承的 NO_PROXY；支持 HTTP/HTTPS、SOCKS4/5/5h 的标准环境注入，外部脚本须支持相应协议。排队与重试沿用原环境快照，代理停用拒绝新执行，不回退直连。GitHub 类型追加 Git 的 `insteadOf` 环境配置，保留既有配置，不解析或改写任意 Shell 命令，也不是通用 HTTP 代理。真实认证 HTTP 请求、排队后配置变化和 GitHub 前缀下的实际 Git 请求已验证；不宣称强制代理不读取这些变量的程序。
- [x] **代理连接/质量诊断与恢复**：保存配置和未保存草稿的诊断 API、Web 检测入口、分页结果/详情、取消和版本绑定的显式重试已接通。最多3个目标，连接模式每目标1次、质量模式3次，保存非秘密配置快照及每次结果；复用 `jobs` Input/Progress/Result 和原事务回执，不另维护 `proxy_checks` 表状态。草稿密码绑定诊断 Job ID 加密，不进入响应、日志、浏览器存储或进程参数；保存配置在执行前复核原 revision，变化或删除不偷偷检测新版本。curl 8.4+ 验证 HTTP/HTTPS、SOCKS4/5/5h，GitHub 资源/Git 请求经显式前缀；每次超时10秒，HTTP 采样最多64 KiB，超限不算完整成功，缺客户端不回退直连。取消回收受管进程树，重启 unknown 不重跑，显式重试新建作业且保留原证据。定向用例、构建及隔离程序 API 联验已通过，真实浏览器及平台验收仍另列。

### 脚本与配置文件

- [x] 脚本目录浏览、分页、搜索、文件读取和版本化下载。
- [x] 既有文本的摘要预览、确认、受控更新与文件发布证据恢复；未知或清理未决时保留路径占用。
- [x] 任务配置文件读写、原任务绑定持久化、修订冲突处理；任务删除或改绑不改写原写入回执。
- [x] **D03.1 文本文件创建**：schema31 `script_creates` 与原 `scripts.create` 回执同事务认领，和脚本/配置更新共用4个路径占用；暂存与无覆盖发布在 SQL 事务外，父目录须已存在，空文本有效。终态与账本同事务保存，成功版本核对原文件身份/内容；同键重放不重建已删除目标。启动/显式 verify 不发布暂存，只凭原证据确认已发布/未发布；外来、缺失或混合证据保持 unknown，清理只删除归属证据，未决占用不能换键绕过。Web 复用 FileEditor、摘要预览/确认、原请求列表与显式核验；浏览器不缓存路径、正文或令牌，丢响应跨刷新保持锁定。创建202严格限定 `file_create_unknown`，核验审计沿用原文件响应协议；OpenAPI 1.3.0及说明同步。有效 Go/HTTP/迁移/Web 专项、类型检查、受影响 vet、Web/本机/Windows构建通过；独立 schema30 到31、真实浏览器创建丢响应且POST仅1次、360/1280布局、强制重启恢复已发布空文件及SQLite完整性通过。Windows仅交叉构建，平台原生发布门禁另列。
- [x] **D03.2 已实现：只读变更预览与路径互斥**：认证 `GET /api/v1/scripts/change-preview` 支持 rename/delete 预览，提供全树摘要、目标检查、配置子路径映射、字面 `task` 引用及未释放 Run 原快照；其他 Shell 行保留不透明/人工检查提示，不自动改写命令。既有创建/更新共用的持久与内存占用已支持双向父子路径互斥。有效定向用例、OpenAPI 1.4.0、受影响 vet、本机/Windows 交叉构建及独立程序只读联验通过，已随 `b05a42b` 提交推送。该能力本身只负责只读预览和路径占用。
- [x] **D03.2 已实现：空目录创建 API 与 Web 入口**：schema32 `script_directories` 与原 `scripts.directory.create` 回执事务认领，和文本创建、脚本/配置更新共用4个父子路径互斥槽；在已有父目录中暂存并无覆盖发布，目录 mode 0700。终态与账本同事务提交；启动/显式 verify 只按父目录、暂存目录和目标身份核对，不发布暂存；同键重放不重建后来删除的目录，未决占用不能换键绕过。Web 在当前脚本目录提供路径预览、显式确认、请求标识先持久化、未知结果跨重挂载查询和显式 verify；不保存路径或令牌。HTTP/迁移/OpenAPI 及 Web 客户端和丢响应恢复专项通过，受影响 overlay vet、Web 类型检查及构建通过。真实浏览器和平台原生验收另列。
- [x] **D03.2 已实现：重命名/删除执行与界面**：schema33 `script_changes` 账本、`scripts.change` 执行路由、跨平台暂存/无覆盖发布、任务/Run 协调、原请求查询和显式核验入口已接通；`ChangeEditor` 提供引用展示、人工检查、确认与结果恢复。基本 rename/delete、目标内容和引用保护失败后的路径占用清理已有定向验证；账本生命周期和中断恢复的验证见下一项。真实浏览器和平台原生验收另列。
- [x] **D03.2 已实现：账本生命周期与中断恢复**：定向验证覆盖暂存后中断恢复、发布后终态提交失败及显式 verify、终态清理失败后的启动恢复，以及旧 schema33 回执保持原样的清理恢复。原请求重放不改变终态；未知结果不自动重发、发布或回滚。Windows 当前仅有交叉构建，不代表平台原生验收。
- [x] **D03.2 已实现：任务配置引用显式变更后端**：`tasks.file-references.update` 仅更新用户明确提交的结构化 `config_path`，不改写任意 Shell command；绑定成功的 rename Operation ID/version、源/目标路径、引用预览版本、任务 revision 和当前路径，按主体隔离并在同一 SQL 事务中整体回滚。`POST /api/v1/tasks/file-references`、`operations/preview`、OpenAPI 1.8.0 契约及服务级定向用例已接通。
- [x] **D03.2 已实现：任务配置引用 Web 选择、确认与原请求恢复**：`ChangeEditor` 仅展示纯结构化且非活动引用，用户勾选后预览并显式确认；Shell command 不自动改写。刷新/响应丢失时查询原 rename Operation，再从只读接口重载引用影响，并要求其版本与原结果一致后才允许映射。受影响 Go/API/OpenAPI、Web 22 项定向用例、类型检查及构建通过；不宣称已完成真实浏览器或平台验收。
- [x] **D03.3 通用文件导入与传输**：`POST /api/v1/scripts/import` 接受单文件及 ZIP/TAR/TAR.GZ/TGZ multipart 上传，限制 64 MiB/10000 条目/256 MiB 展开量，拒绝路径穿越、链接/特殊文件、重复目标及不安全名称；作业提供阶段进度、显式取消、逐项冲突不覆盖结果，并复用 schema34 导入账本、路径互斥、文件身份校验和无覆盖发布。`/scripts` 页面已提供入口，OpenAPI 1.9、归档安全定向测试、受影响 overlay 测试、vet、Web 类型检查和构建通过；unknown 不自动重放或删除证据，真实浏览器/平台原生验收另列。
- [x] **D04 在线脚本**：认证页面支持在线目录分页/搜索、显式刷新、目录版本绑定的任务模板导入和安装确认。raw 脚本最多32 MiB并暂存后无覆盖发布；仓库克隆及可选安装命令在隐藏暂存目录内成功后才无覆盖发布。安装作业支持取消、主体隔离的有界日志恢复，重启未决保持 unknown 且不自动重放；停止后的部分副作用保留并提示人工检查。定向服务/HTTP/文件路径测试、受影响 Go 测试及 vet、Web 类型检查/构建、OpenAPI JSON 与引用检查通过；真实浏览器和平台原生验收另列。

### 普通通知渠道与投递

- [x] **13种渠道管理**：渠道 Schema、分页搜索、CRUD API/Web `/notifications` 已接通；逐字段保留/替换/清除、切换渠道显式清空、秘密加密及修订冲突检查。兼容旧版导入的大写配置密文，保护认证绑定渠道和任务/默认策略引用，普通入口不能绕过 MFA。
- [x] **默认通知策略管理**：API/Web 支持选择及清空默认渠道，核对选定渠道的启用状态和修订。schema22 独立策略修订与成员变更同事务更新，冲突全部回滚；旧导入选择可读取，不自动删改。
- [x] **全部渠道的真实测试投递**：覆盖 `bark/serverj/pushplus/telegram/qywxbot/dingding/feishu/smtp/ntfy/wxpusher/gotify/pushdeer/webhook`，包括钉钉/飞书签名、SMTP SSL/STARTTLS、结构化 Webhook 模板及有界 HTTP 发送；认证 Telegram 复用原 transport。测试入口发送固定消息，接收端确认接受不等于用户已阅读；任务/系统事件不在本项完成范围。
- [x] **测试投递记录与恢复**：主体隔离的分页记录/详情、原回执取消及版本绑定显式重试已接通，复用 `jobs` 唯一状态，不另维护 `deliveries` 状态。发送前复核渠道修订；响应不明或重启未完成保留 unknown，不自动重发。显式重试核对原 Job version 和明确提供的当前渠道 revision，新建作业保留旧证据。API、有效定向用例及旧 schema21 到22的隔离程序升级/恢复联验已通过；业务投递历史、真实浏览器及平台原生验收不在本项完成范围。
- [x] **运行通知认领与策略快照**：运行认领事务捕获 `none/default/custom`、默认策略修订及渠道 ID/名称/类型/修订/日志模式，不复制渠道秘密。排队和失败重试沿用不可变原快照；禁用或认证绑定渠道拒绝认领。schema23 事件证据与 Run 终态同事务提交，每运行/渠道唯一；事务外复用 `jobs` 原子认领与投递，不维护第二套发送状态。已关联作业的 unknown 不自动重发，未认领事件可在重启后继续认领；服务级发送、回滚、恢复及独立程序升级/重启联验通过。
- [x] **任务终态通知、业务正文与精简日志**：接通完成、启动失败、超时、停止、待执行取消及启动恢复 unknown 通知；仍有下一次失败重试时不发送中间失败。正文关联原 Run、状态、重试次数、原因及实际日志，事件与作业正文分别绑定身份加密，不进入公开回执或浏览器存储。`full` 为有界日志，`trimmed` 保留首尾并明确截断，日志无法验证时标记不可用；不承诺全文件发送或自动识别脚本输出中的秘密。应用已注入通知服务，任务执行不再统一拒绝 `default/custom`；实际程序两种策略与业务正文投递已验证，系统事件不在本项范围。
- [x] **业务投递历史与显式重试**：既有 API/Web 投递列表、详情同时展示测试和业务作业，返回原 Run/事件关联及待认领数量，按主体隔离。显式重试绑定原 Job version 和明确提供的当前渠道 revision，新建作业、重新绑定正文密文并保留原事件及旧结果；发送前渠道版本不符则拒绝，不偷用新版配置。服务级真实发送、秘密隔离、Web 工作流及真实程序 API/重启联验通过；真实浏览器仍待验收。
- [x] **任务表单通知策略选择**：创建/编辑支持 `none/default/custom`、默认策略展示、自定义渠道搜索与真实分页、跨页选择/移除及最多100项限制。禁用或认证渠道不可选，缺失引用保留并提示，不自动删改；保存前重读渠道与默认策略，修订变化要求显式刷新确认。预检期间锁定输入、重复提交和离开；会话/实例变化取消旧校验，通知选择不进入浏览器持久存储。原请求未知时跨页面保持锁定，执行失败展示停用/认证渠道原因；首次任务读取完成不丢失原通知策略或覆盖本地基础字段。没有新增后端策略字段，最终版本由执行认领事务固定，保存预检不承诺配置以后不变。有效 Web 工作流、类型检查、构建及使用生产客户端的隔离程序保存/执行联验通过；真实浏览器另列待验收。
- [x] **系统事件通知**：接通认证页面打开与按来源累计3次实际凭证失败、锁定300秒的单次告警，成功登录或锁定到期重置。schema24 保留旧 Run 事件 ID、密文及 Job 关联，系统事件不伪造 Run；锁定和告警同事务提交、跨重启保留，认证尝试限流不充当失败计数。页面事件在 `main.ts` 的真实入口按认证路径变化发起显式 POST，GET、查询参数变化和局部刷新不发送；先保存原请求引用，unknown 不自动重发，旧会话请求取消且不污染新会话。服务端获取实际 TCP peer 和有界 IP/UA，正文加密且不进入公开回执。使用全部启用的普通渠道，排除认证绑定，不套用任务默认策略或截成前100项；每事件最多4096渠道，系统写入后全局未认领事件不超过4096，容量不足整体回滚。复用原 dispatcher、历史及版本绑定显式重试；页面事件未知不锁住渠道编辑，系统详情不生成 Run 链接。有效 Go/Web 用例、构建和独立程序升级/实际投递/强制重启联验通过；真实浏览器另列待验收。旧 `send_system_failure` 无业务调用，不虚构额外触发点，安全验证码仍属于原认证链路。

### 旧版数据导入

- [x] `import-legacy` 默认只预览，显式 `--apply` 才写入；JSON 数据阶段冲突跳过并报告，单事务提交，按源摘要幂等，源文件保持只读。脚本文件使用下述独立可恢复阶段。
- [x] 合集、任务及全局环境变量的数据导入，秘密使用目标实例密钥重新加密。
- [x] 代理、通知渠道、默认通知策略的数据导入，以及可映射的任务代理/自定义通知引用；这里只标记导入能力，代理管理/执行/诊断及普通渠道/任务/系统投递和表单选择见上文。
- [x] 旧任务配置路径与 `task` 命令路径重定位到新 `scripts/` 根目录，兼容安装目录移动和 Windows 绝对路径；默认只转换引用，脚本文件复制须显式启用下述迁移能力。
- [x] **旧运行历史导入**：导入 `task_history.json`，schema20 显式归属目标管理员，旧 ID 稳定映射 Run ID；列表、详情、CSV 和仪表盘共用主体隔离的读取链路。重复导入不覆盖，任务删除保留快照；旧活跃状态转为已释放的 `unknown`，不伪造 Operation、进程或日志。无时区时间按源时区解释，默认 UTC+8，不推算历史面板校准。
- [x] **旧任务/合集 ID 兼容**：前端模型、API 白名单、路由、仪表盘链接、执行引用和后端 SPA 路径接受旧32位小写十六进制 ID，保留原类型前缀 ID；Run/Operation 的 ID 格式不放宽。真实导入后的任务编辑/配置、合集详情及历史详情已完成浏览器联验。
- [x] **常规脚本文件迁移**：`import-legacy --include-scripts` 预览文件清单、摘要及冲突，追加 `--apply` 才复制；保留相对路径，支持嵌套父目录、空文件及二进制内容。相同内容跳过，不覆盖冲突或不安全目标；源目录保持只读。独立逐文件账本记录暂存与发布身份，使用无覆盖的原子移动，显式重放恢复中断；未决时拒绝服务启动。只复制常规文件和必要父目录，不复制空目录、链接或特殊文件，不改写脚本内容中的绝对路径。
- [x] **旧运行日志迁移**：`import-legacy --include-logs` 只预览历史明确引用的常规日志，追加 `--apply` 才复制。旧绝对路径重定位到源 `log/`，不读取记录指向的其他目录；共享日志只复制一次，保留完整原字节，不虚构重试片段。schema21 的不可变日志证据和历史绑定提供列表、详情、CSV、仪表盘及认证下载投影，不改写 `runs.log_id` 或伪造 Operation、进程、开始时间。缺失、非法引用、主体/来源不匹配和冲突均报告，不生成虚假链接；相同私有文件可绑定，已有文件不覆盖。复用文件发布与恢复账本，未决阻止服务启动；完成事务失败时保留已发布文件、回滚绑定并支持显式重放。旧 JSON 源摘要须与原历史归属一致，变更后的源不猜测旧记录归属。
- [x] **其他旧数据盘点与运行设置迁移**：CLI 输出固定持久化路径的类别、数量、状态和迁移策略，以及目标数据迁移前后的实际计数；损坏、超限或不安全数据不当成空记录。`--include-settings` 仅显式迁移有效的时区、面板时间偏移、全局超时及随机延迟，目标已配置字段不覆盖；设置与独立完成账本同事务提交，失败完整回滚，可在 JSON 已导入后单独启用。原 JSON 摘要算法不变，不破坏旧历史及日志归属。旧通知投递、代理诊断、调试、安装/刷新/文件/备份作业、签名回执及调度状态只盘点不迁移、不重放；缓存由新版重新建立，专用秘密文件、会话、PID 和备份归档只查路径元数据，不读内容。配置中的认证秘密不导入或输出。具体策略与计数单位见运行说明；不等于这些业务模块已交付。

### Bot 接入与通知目标

- [x] **D02.1 Telegram 基础接入**：schema26、独立加密凭证、配置 API、显式 `getMe` 测试、长轮询、持久游标、一次性身份绑定/撤销、用户与聊天双方白名单及 `/help`、`/status`、分页 `/tasks` 只读命令已接通。游标和命令 Job 同事务认领，重复及 unknown 不自动重发，配置变化/禁用取消旧轮询与回复；不把聊天文本当 Shell。Web `/bots` 支持秘密保留/替换/清除、启停、白名单、测试作业、绑定及原请求恢复，并复用于 Bot 向导；严格校验 Operation/Job，拒绝公开结果携带秘密，旧会话不能清空新输入。已随 `b3e07ab` 提交推送；专项、构建、独立程序及真实浏览器证据统一见下方验证依据。本项为 D02 基础能力之一。
- [x] **D02.2 QQ 官方 Bot 基础接入**：GoQQBot v0.3.0 接通官方 API v2、独立加密 `app_id/client_secret/sandbox` 配置、身份测试、WebSocket 鉴权/心跳/resume、一次性绑定/撤销、双方白名单及只读命令；群与私聊身份隔离，不接个人账号接口，不用 OneBot 冒充官方 Bot。按 epoch/message_id 持久去重，认领与原回执同事务，明确拒绝与不明回复分别保留 failed/unknown，不自动重发。Web QQ 专用表单、未保存切换保护、绑定及原请求恢复、严格客户端/契约和使用说明已接通。有效 Go/HTTP/Web 专项、构建、独立升级/实际协议/强制重启、浏览器配置恢复、撤销/禁用和一致性核验通过；本项不包含后续的首次配置成功确认。
- [x] **D02.3 OneBot v11 基础接入**：schema28 保留 Telegram/QQ 数据，同面板端口反向 WebSocket `/ws` 使用独立 Bearer Token、明确 TCP peer IP/CIDR 白名单、`X-Self-ID` 与 `X-Client-Role: Universal`；通过 `get_login_info` 确认身份后才允许回复。用户/私聊/群授权隔离，复用一次性绑定、只读命令、事务认领及持久去重，echo 关联回复，明确失败与未知结果分开且不自动重发。连接、事件、pending echo、帧及读写等待有界。HTTP 配置/测试/绑定、严格 Web 客户端、专用身份/来源/Token 表单、接入地址、切换保护及原请求恢复已接通。实际 WebSocket、HTTP、迁移及参数化 UI 定向验证、类型检查、OpenAPI/说明、受影响 vet 和 Web/本机/Windows 构建通过；独立升级/绑定/只读回复、强制重启不重发、撤销/禁用与一致性，以及360/1280像素真实浏览器配置/检测/丢失响应恢复均通过。已随 `eb19b70` 提交推送，本项为 D02 基础能力之一。
- [x] **D02.4 三适配器通知目标与共用管理**：schema29 增加 `bot` 渠道，仅引用适配器、同主体真实绑定和明确 Bot 修订，不复制凭证；由启动入口注入 Bot 发送接口，复用默认策略、运行快照、通知事件、Job、历史、取消与显式重试。保存、认领和发送前核对修订、binding epoch 与双方白名单，配置/撤销取消原授权，不偷用新版凭证或连接；QQ 主动通知不复用旧 `msg_id`，OneBot 使用已验证的原连接。正文最多2000 UTF-8字节并明确截断，不自动拆分或重发。失效目标可停用、移除引用及删除，旧事件/Job 保留。Web `/notifications` 已接通真实绑定选择、增改删、启停、修订显式更新和原请求恢复，刷新不自动重绑；目标契约、基础 Bot 契约更新与使用说明已补齐。三适配器实际协议、schema28 到29引用/密文保留、UI 工作流、类型检查、受影响 vet、Web/本机/Windows 构建、独立程序与360/1280真实浏览器阶段核验通过，已随 `fcae739` 提交推送；不等于平台原生验收或发行，向导成功确认由 D02.5–D02.6 单独提供。
- [x] **D02.5–D02.6 Bot 首次配置成功确认与契约**：schema30 在首次配置向导内加入明示的 Bot 配置确认，复用同主体成功 `bots.<kind>.test` Job、同适配器有效绑定及其原 revision/version；五字段证据、`configured` 状态/revision 和原操作回执同一事务提交。严格校验未知/额外字段、Bot 类型、绑定 epoch、主体、双方白名单、检测 Job 的状态/版本/输入/结果及 OneBot `self_id`；排队/运行/unknown/命令/通知投递均不能替代成功身份检测。确认只保存证据，不再次检测、发送、建绑定或改凭证；以后撤销绑定或修改 Bot 配置不改写原确认/重放。通知与 Bot 配置证据各自严格校验，保留旧 `skipped/not_required`，未知写入跨重挂载只恢复原请求，存储故障不发送，会话变化取消旧请求。OpenAPI、前端严格客户端、专用绑定选择/确认控件、中英文 README 与项目/运行说明已同步。有效 Go 服务、迁移、HTTP CSRF/Origin/原回执、OpenAPI 和 Bot UI 定向用例通过；类型检查、受影响包 vet、Web/本机/Windows 构建通过（Windows 仅交叉构建）。独立 schema29 到30保留旧跳过、原 Bot 绑定与 unknown 测试；真实 OneBot 身份检测和绑定选择、丢失确认响应跨刷新恢复且仅一次 PUT、撤销/改配置后原回执不变、重开与 SQLite 完整性通过。真实浏览器 360/1280 布局已检查。具体验收证据见下方验证依据；平台原生验收另列，不代表发行。

- 三适配器通知投递统一归入 D02.4；Bot 成功确认与配置状态由 D02.5–D02.6 提供，已随 `06fac5d` 提交推送。上述 D02.1–D02.6 均已实现，平台原生验收/发行不在源码完成标记范围内。

### 部署与运维

- [x] **D11 系统安装与服务控制**：Linux systemd system 安装固定使用 `/opt/fls-go`、`/var/lib/fls-go` 和 `/usr/local/bin`，校验 sudo 调用者作为非 root 服务身份；Windows system 安装固定使用 Program Files/ProgramData，校验管理员令牌，以 `NT SERVICE\FLSGo` 专属虚拟服务账户和 unrestricted service SID 注册 SCM 服务，数据 ACL 只授予该 SID、Administrators 与 SYSTEM。两端均提供 CLI 状态/安装/卸载/启停/重启，服务命令与安装身份绑定；面板 `/service` 已提供受实例绑定的 stop/restart 控制和原操作回执，服务宿主会优雅退出并由 systemd/SCM 恢复策略重启。定向 manager/app/CLI/service-control 用例、受影响 vet、Web 类型检查/构建及 Windows 交叉编译通过；Linux/Windows 原生主机验收单列待验收；此处只标记源码和阶段验证完成。
- [x] **D12 完整更新流程**：GitHub Releases 在线稳定/预发布选择、精确平台资产、HTTPS 跳转限制、大小限制与 SHA256SUMS 校验已接通，复用离线 manifest/二进制/schema 校验及持久更新事务。systemd/SCM 更新先预检并停止已确认的活动服务，成功后核验注册且恢复原活动状态；失败仅在程序快照、数据归属及无未决事务均可证明时恢复。Windows 已安装管理器复制经过快照校验的自身及更新包至私有 ACL 目录，helper 确认原进程退出后重新核对安装身份再执行事务；`scheduled` 只表示受理，`update-status --operation ID` 查询绑定原安装且不可覆盖的终态，未确认不自动重发。有效 manager/CLI 定向测试、回执并发发布验证、受影响 vet 和 Windows CLI/测试交叉编译通过；Windows 发布 smoke 已接入安装内管理器更新和原结果轮询，平台原生运行仍另列待验收。

### 新增能力

- [x] **脚本主动发通知（青龙 notify.py / sendNotify.js 兼容）**：Runner 为每个任务运行注入只对该 Run 有效的 loopback 通知入口和 `FLS_NOTIFY_URL`/`FLS_NOTIFY_TOKEN`；启动时在数据目录生成私有 `notify-compat/`（0700/0600，防符号链接）并通过 `PYTHONPATH`/`NODE_PATH`/`NODE_OPTIONS --require` 注入，仓库已有 `notify.py`/`sendNotify.js` 优先。每个脚本消息按当前默认策略或全部启用普通渠道扇出为 `notifications.script` 作业，正文按作业身份加密，公开记录只含 `script:{run_id}` 与渠道快照；无可用渠道返回 503 `no_channel`、单 Run 每分钟 30 次、超限 429。仅 loopback、Bearer token 为唯一凭据；token 不写入数据库、回执或运行结果。已在 `/notifications` 发送记录展示并支持显式重试。定向 Go/HTTP/runner 用例与类型检查、构建通过；真实浏览器和平台原生验收另列。
- [x] **订阅管理（schema45，schema47 追加 `dependence`）**：cron 或手动 `subscriptions.sync` 异步 Job 拉取 Git 仓库到 `scripts/` 下目标目录，按扩展名与白/黑名单筛选，任务来源按 `tasks.json` → 青龙声明（`sample_task.py` 并列数组、脚本头部 `name`/`cron` 注释）→ 目录扫描的顺序自动新增/更新/删除托管任务；`dependence`（对应 `ql repo` 第 4 参数）命中的文件只复制不建任务，仓库 cron 的 `?`、Quartz 年份与数字星期（0/7=周日）归一化为面板 Monday=0 语义，订阅自身定时保留面板星期语义；运行中任务不删除（`busy_skipped`），同一订阅同时只允许一个同步。删除订阅保留已创建任务（`tasks_retained:true`）。Web `/subscriptions` 提供分页列表、新建/编辑（revision 冲突检测）、立即同步、托管任务查看、删除确认及原请求持久化与未知结果恢复。接口契约见[订阅管理 OpenAPI 3.1](subscriptions-openapi.json)；定向 Go/前端用例与全量门禁通过，真实浏览器和平台原生验收另列。
- [x] **环境变量批量导入导出与分组（schema46）**：全局环境变量上限提升到 2000（任务级仍为 200）；新增 `environment_groups`，变量可归属分组且删除分组只清空 `group_id`。`.env` 解析支持 `export`、单/双引号、转义、多行引号值、行尾注释与带行号错误；导入支持文本/结构化条目与 `skip`/`overwrite`，回执只含键名/状态/revision；导出回执只记键名，明文由只读 GET 接口按需流式下载，不进 Operation 回执或浏览器存储。Web `/environment` 提供分组筛选/管理、导入与导出对话框，接口契约见[环境变量 OpenAPI](environment-openapi.json)；定向 Go/前端用例与全量门禁通过，真实浏览器和平台原生验收另列。
- 原第三方视频站点页面入口及按账户隔离的面板本地收藏能力已于 2026-12-20 移除；其能力计数同步从已实现项转出。

## 待开发

以下只记录尚未实现的能力；D03.1–D03.5、D04–D12 已实现的源码能力都列在上方，D03 无剩余开发子项。真实浏览器和平台原生核验另列“待验收”。复用已有实现；能力完成并验证后移入“已实现”，保留编号供历史核对，不必等整个模块全部完成才更新标记。只缺端到端或发布核验的功能放入“待验收”，不重复排为开发任务。

### P1：其他业务能力

P1 当前没有剩余可交付子项；D10 已实现并验证。D03.1–D03.5、D04–D12 均已从待开发移出，后续按顺序进入 D13。

- **D03 脚本生命周期（分组，不单独计数）**：D03.1 文本创建、D03.2 预览/目录创建/重命名删除/引用映射及账本生命周期、D03.3 通用文件导入、D03.4 仓库拉取、D03.5 脚本调试均已实现；无剩余开发子项，真实浏览器与平台原生验收单列。

| 子项 | 状态 | 剩余工作与完成标准 |
| --- | --- | --- |
| D03.3 通用文件导入与传输 | `[x]` 已实现 | multipart 单文件/ZIP/TAR/TAR.GZ/TGZ 导入、冲突不覆盖、路径及容量限制、异步作业、进度/取消、账本恢复和 `/scripts` 页面入口已接通；平台原生及真实浏览器验收仍按待验收边界执行。 |
| D03.4 仓库拉取 | `[x]` 已实现 | HTTP(S) 拉取 API、`/scripts` 入口、异步进度/显式取消、持久账本及显式核验已接通；URL 不落入账本或 Job，重启不自动重拉。文件清理/发布证据、HTTP 幂等与隐私、Web 路径校验、OpenAPI、类型检查/构建、受影响 vet 和 Windows x86_64 交叉构建及定向验证通过。Termux Chromium 已用本机 HTTP Git 仓库联验进度、丢响应后原请求恢复、目标内容发布、360/1280像素布局及 URL 不进入响应/浏览器存储；其他浏览器流程和平台原生验收另列。 |
| D03.5 脚本调试 | `[x]` 已实现 | `/scripts` 选中文件后复用 Runner 执行 taskless Run；接通幂等提交、本人隔离的停止及256 KiB/1200行日志尾、source=debug 历史/原 Operation、跨挂载原请求恢复和轮询。共用全局超时/容量，不继承任务重试/延迟/代理/通知；未完成真实浏览器及平台原生验收另列。 |
| D04 在线脚本 | `[x]` 已实现 | 在线目录刷新、任务模板导入、安装确认、异步安装/停止及本人日志恢复已接通；raw/仓库目标无覆盖，安装输出和日志有界。暂存路径隐藏及非零退出日志采集顺序有定向回归用例。真实浏览器与平台原生验收另列。 |

D03.4 仓库拉取的已实现范围与验证边界：

- `POST /api/v1/scripts/repo-pull` 支持 HTTP(S) 地址、可选分支/标签和代理；目标父目录必须存在，目标必须不存在。Git 使用受管进程，禁用终端提示，超时15分钟。
- 拉取仅暂存到隐藏保留目录，限制10000个普通文件及512 MiB，拒绝链接/特殊项后无覆盖发布。完整仓库 URL 只在内存保留；重放绑定原意图，不能换地址复用请求身份。
- 作业提供阶段进度和显式取消。启动后未完成作业保持 unknown，不重跑；verify 仅核对原暂存/目标身份和 HEAD，不拉取、发布或回滚。进程释放、清理或发布证据不足时保留 unknown。
- 有效定向文件测试、HTTP 幂等/URL 不落盘用例、受影响 Go 编译检查、Web 路径与接口专项、类型检查、构建及 OpenAPI JSON/引用检查通过。尚无真实浏览器和平台原生验收记录。

D03.3 的已实现范围与验证边界：

- 支持单文件及 ZIP、TAR、TAR.GZ/TGZ 上传；用户选择目标后创建异步作业。上传文件最多 64 MiB、归档条目最多 10,000、展开后总量最多 256 MiB。
- 作业结果逐项报告目标、大小、摘要和处理结果；相同内容跳过，冲突或不安全目标明确报告，任何情况下都不覆盖已有文件。绝对路径、目录穿越、链接/特殊文件、重复目标及不安全文件名会被拒绝。
- `/scripts` 页面已提供上传入口与认证 API。multipart 请求单独处理主体、请求身份和幂等回执；上传暂存于实例私有目录并在已确认终态清理，unknown 保留证据。
- 导入作为通用 Job 提供阶段进度和显式取消，逐文件复用导入账本、路径互斥、文件身份校验及无覆盖发布；取消或失败不隐式回滚已发布文件。
- 重启后未决作业为 `unknown`，不自动重新发布或重放请求；显式核验只按账本和文件身份确认已发布/未发布。暂存清理失败或证据不足时保留 unknown 与路径占用。
- OpenAPI 1.9、运行说明、定向归档安全测试、受影响 overlay 测试、vet、Web 类型检查和构建已通过；真实浏览器及平台原生验收仍按待验收边界执行。

D03.5 脚本调试的已实现范围与验证边界：

- `POST /api/v1/scripts/debug-runs` 使用脚本相对路径和原请求身份，在同一事务认领 `scripts.debug` Operation、taskless Run、日志记录及主体绑定；同键只返回原 Run。执行直接复用 Runner，全局超时设置和共享队列/容量生效，不创建临时任务、不累计任务运行次数，也不应用任务级重试、延迟、代理或通知。
- Run 用 `source=debug` 进入列表、详情、筛选、CSV、仪表盘和原 Operation 查询。命令快照保留相对脚本路径，现有脚本变更预览会检查未释放 Run，阻止运行/排队期间重命名或删除脚本。
- `POST /api/v1/scripts/debug-runs/{id}/stop` 只接受本人 debug Run，复用常规 Runner 的原实例受管进程句柄；GET `/api/v1/scripts/debug-runs/{id}/log` 最多读256 KiB、1200行，并替换配置脚本根前缀。读接口不写回执，未知/重复/损坏查询被拒绝。
- `/scripts` 选中文件后提供运行、停止、日志尾、状态轮询和原请求核对；浏览器存储只保存请求标识、Operation ID、状态和 Run ID，不保存脚本路径。响应不确定时锁住重复运行，查询原 Operation/Run 后恢复；组件卸载或会话/实例/文件切换会停止旧轮询。
- 本次验证通过 `internal/runner` 与 `internal/httpapi` 的根目录 Go overlay 全包测试及 vet（含 taskless 执行、原回执/历史、UTF-8/256 KiB/1200行日志边界、认证和 HTTP 契约），Web 类型检查、5个相关单测文件共81项、OpenAPI 契约测试/JSON解析及 Web 构建。尚无真实浏览器调试工作流和平台原生验收记录。

后续 D03 维护继续使用仓库 Go 1.26.12 工具链 `doc/tools/toolchains/go1.26.12/go/bin/go` 和根目录测试 overlay；复用现有发布账本、文件身份和原请求恢复能力，不重做文本创建，也不把 CLI 旧实例迁移当通用导入入口。

### P2：补齐部署与运维

- [ ] **D13 Android 旧部署链路（待原生验收）**：源码阶段与隔离根阶段已完成，按以下边界保留阶段记录；D13 仍是同一个端到端待交付项。Magisk/KernelSU app 实际安装、重启启动、升级/恢复和数据保留验收前不转已实现或发行。

| D13 阶段 | 状态 | 边界 |
| --- | --- | --- |
| 来源锁定与 runtime 组装 | 已完成 | Termux 签名/包摘要、Debian 13 trixie-slim OCI manifest/config/layer/diff ID、固定 APT snapshot/InRelease/双架构索引和包摘要均校验；arm64/armv7 真实来源材料已锁定并验证。组装脚本摘要进入清单，构建逻辑修正可形成不同版本身份；多层 OCI whiteout 合并语义已实现并有单元/合成层测试（锁定镜像保持单层）。 |
| 独立根程序准备与进程监管 | 已完成 | Linux 包验证/原子准备、runtime 无覆盖安装、进程树监管、版本绑定 healthz 与原实例状态/停止；Termux arm64 实际运行 Linux 程序通过，显式进程环境排除 `LD_PRELOAD` 注入。 |
| Runtime 升级、查询与中断恢复 | 已完成 | 停服持锁校验/交换，保留上一 runtime；`runtime-status` 不修改日志/槽位，`recover-runtime` 独立恢复；按目标清单摘要回滚/切回可安全重试，按上一版本摘要显式清理，未完成升级拒绝启动。不同版本的交换/恢复由定向 fixture 验证，新 CLI 查询及幂等选择有实际 arm64 runtime 烟测。 |
| 额外 APT 包依赖闭包 | 已完成 | `python` 基础档双架构各23个新增包保持不变；`all` 完整档沿用旧项目全部语言/编译/网络工具请求，arm64/armhf 分别新增184/179包，最终262/257个已配置包。两档均以 APT 求解并绑定原 rootfs；arm64 实际安装及 armv7/QEMU 模拟组装通过离线安装、maintainer scripts、依赖/配置状态、CA、venv/SSL/pip 门禁，完整档另通过语言/工具、Java 和 C/C++ 编译运行门禁。已修正 epoch 缓存命名、完整档清单大小及模拟安装超时，支持校验下载缓存与重试；runtime 内 venv 用户后装包跨版本保留不在当前交付范围。 |
| 受管部署选择与成对回退 | 已完成 | 私有选择记录绑定程序/runtime 清单摘要及 loopback 地址；原部署摘要 CAS、相同目标重试保留回滚点，持锁复验后启动，失配拒绝。成对恢复以目标摘要绑定，runtime 恢复及选择发布共用 supervisor 锁；`stop-current` 捕获原实例并等待树释放，不追停替代实例。两候选程序包及两档真实 arm64 runtime 已联验，含中断组合拒绝、重复回退/切回、清单变化拒绝及数据哨兵保留；修复当前 healthz 字段形状不符导致的错误启动超时。 |
| 受管安装与升级编排 | 已完成 | `install-deployment` 预检来源/完整包/同名程序，捕获原实例与原选择，停服后持同一 supervisor 锁完成恢复、准备、安装/升级、复验及最后选择发布；不自动启动/回滚。显式原摘要支持同目标重试，`current` 只在本次预检捕获后复核；相同程序复验复用、保留原回滚点，省略监听参数保留旧地址。真实首次安装及运行中升级取消/重试、错误预检不停服、替代实例不追停、共享锁和保留槽拒绝均通过；重试在选择前重新同步两个父目录。 |
| Runtime 离线传输归档 | 已完成 | 专用 `pack-runtime/unpack-runtime` 支持显式目标架构，私有暂存内受限 TAR.GZ 解包；保留 guest 绝对/相对链接但不沿链接写入，拒绝越界/重复/特殊文件和危险元数据，限制条目/压缩/展开/单文件容量。清除宿主特权位并保留 sticky；完整 SHA-256、gzip CRC/尾部、清单/布局/ELF 校验后无覆盖原子发布，取消清理暂存。既有 arm64 基础档/armv7 完整档真实往返、解包后受管安装及最终 CLI 解包中 SIGTERM 取消通过；不是模块 ZIP 或原生模块交付。 |
| Magisk/KernelSU 模块及管理接入 | 已完成 | 模块 manifest 格式2记录11个载荷；ZIP 含10个平铺成员及两个固定 `META-INF/com/google/android/` 安装入口，未知嵌套路径拒绝。完整 Android/Linux 包身份、执行 bootstrap 校验以及 customize/service/action/uninstall 已接通；pending 绑定原 ZIP/部署摘要/监听参数，重试不重新捕获现状，卸载仅原实例停服并保留独立数据。dev.9003/dev.9004 候选包的严格自检及 Termux arm64 隔离根安装/升级/监管/action/中断恢复/卸载证据沿用，不重复。候选 workflow 曾加入但尚无 runner 实证；当前 GitHub 仓库的 Android Module Candidate、CI、Native File Updates、Release 均为手动禁用状态。Magisk/KernelSU app 原生安装与 `/data/adb` 开机、升级/恢复仍待验收。 |
| Android 模块原生交付 | 待验收 | `/data/adb` 模块安装、开机启动、升级/恢复等尚未完成；Termux 烟测不代替此项。 |

## 待验收

以下是已有实现的交付核验，不需要重新开发上述功能，也不计入待开发项数。真实浏览器与平台原生验收只跟踪尚未通过的交付边界。

- [ ] **平台原生验收（发布前）**：对声明支持的平台完成原生安装、升级、恢复和运行验收；包括 D11 的 Linux systemd 安装与 CLI/面板控制、D12 的在线/离线服务更新。交叉编译成功不视为验收完成。
- [ ] **已实现能力的真实浏览器联验**：待验收项中的 D03.2 脚本变更预览、rename/delete、任务配置引用选择/确认及丢响应恢复已有 Termux Chromium 端到端覆盖：真实目录 rename/delete、rename 响应丢失后的原请求核验、显式任务配置路径映射，以及360/1280像素视口检查均通过；D03.4 仓库拉取也已用本机 HTTP Git 仓库验证进度、丢响应后的原请求恢复、目标发布及 URL 不进入响应/浏览器存储。其余脚本入口和浏览器项仍待验，包括 D03.5 调试运行/停止/日志尾/丢响应恢复、D04 在线目录刷新/任务导入/安装确认/取消/日志恢复界面、D07 日志搜索/尾读/删除确认/保留策略、D09 面板配置读取/修改/修订冲突及丢响应后的原请求恢复、D10 账户安全页密码/TOTP/Telegram 配置与会话撤销后重新登录；代理管理、密码变更、任务选择与保存/草稿诊断；普通通知字段变更、默认策略、任务表单通知选择与分页/保存/执行、测试/任务/系统投递、页面事件、Run/系统详情、取消/显式重试及未知请求跨页面恢复；通知向导内创建/测试/成功确认及原请求恢复。复核360与1280像素布局及文本宽度；Bot 向导成功确认已在独立程序完成真实浏览器核验，不重复列入。已有界面用例、类型检查、构建和隔离服务 SPA/API 联验不代替真实浏览器。

不再列为待验收：三适配器基础配置/检测/丢失响应恢复、Bot 向导 pending/显式跳过、路由边界与360/1280布局，Telegram 浏览器绑定/撤销，以及 Bot 通知目标选择/修订/刷新不重绑/原请求恢复与布局均已通过。目标失效处理有真实 API 证据；详细记录见下方验证依据，不重复核验。Termux 浏览器结果不等于 Linux 原生验收。

## 当前推进顺序

1. D04 在线脚本至 D12 更新流程的源码和阶段验证已完成；真实浏览器与平台验收独立保留。
2. D13 剩余项仅为真实 Magisk/KernelSU 设备原生验收；先在可授权 root 的测试设备准备最新模块包，再验证 `/data/adb` 安装、重启启动、升级/恢复及独立数据保留，不重复已完成的 Termux 隔离根验收。
3. D03.2 尚余的浏览器流程、代理/通知浏览器验收及平台原生验收独立保留；开发 tag 仅作源码检查点，不作正式发行依据，也不把交叉构建记作平台原生交付。

## 已实现项的验证依据

以下索引对应已实现并验证的源码能力，不表示所属模块全部完成；沿用已有验证结果，不代替未完成的真实浏览器或平台原生验收，只续验本次新增或受影响行为。

2026-12-19 旧版差异修复第一批：Linux/Android 默认 `fls_kill`、任务三环境变量与非缓冲输出、debug 任务变量隔离、`/log/{task_id}` 认证只读有界尾读、迁移报告排除项/人工设置提示已补齐。复用原 runner、日志身份、历史排序与迁移账本，未新增 schema、未改原请求语义；runner/httpapi/legacyimport/app/CLI 受影响包测试通过，HTTP/迁移/app/CLI vet 与 Web 类型检查、39文件521项测试及构建通过。`AddressInfo` 测试导入来源修正为 `node:net`。这些属于已有能力的兼容修复，不增加70项计数；未提交、未发行，Termux proot 入口及平台原生验收仍是后续工作。具体契约与边界见运行说明。

| 状态边界 | 当前源码依据 |
| --- | --- |
| D03.2 只读预览与路径互斥已实现 | `internal/files/change_snapshot.go`、`internal/files/path_claims.go`、`internal/tasks/file_reference_preview.go`、`internal/taskcommand/`、`internal/httpapi/file_change_preview.go` 及 `files.go` 路由注册；根目录 files/tasks/httpapi/runner 定向用例、`docs/scripts-openapi.json`、受影响 vet/构建和独立程序只读联验通过。原 `internal/tasks/file_references.go` 精确计数协议不变；已随 `b05a42b` 推送 |
| D03.2 重命名/删除执行与恢复已实现 | `internal/files/change_operation.go`、`change_unix.go`、`change_windows.go`、`internal/httpapi/file_write.go`、`internal/store/migrations/033_script_changes.sql`、`web/src/components/ChangeEditor.vue`；`TestScriptChangeRenameDeleteAndPathReservation` 覆盖 rename/delete 与引用保护，`TestScriptChangeRecoveryRestoresUnpublishedStage`、`TestScriptChangeExplicitVerifyRecoversPublishedUnknown`、`TestScriptChangeRecoveryCleansLegacyTerminalReceipt` 覆盖暂存恢复、发布后显式核验、清理失败及旧 schema33 原回执兼容。`tests/web/e2e/scripts.spec.ts` 的真实浏览器流程覆盖 rename/delete、rename 丢响应后原请求恢复、任务配置路径显式映射与360/1280像素视口；Termux Chromium 定向用例通过。Windows 构建仅为交叉构建；其余浏览器流程和平台原生验收另列 |
| D03.2 任务配置引用显式变更已实现 | `internal/tasks/file_reference_update.go`、`internal/httpapi/file_change_preview.go`、`internal/operations/preview.go`、`web/src/components/ChangeEditor.vue`、`web/src/scripts.ts`；服务/HTTP 用例覆盖 Operation 与引用版本绑定、任务映射及恢复用只读引用预览，OpenAPI 1.8.0 覆盖新路由及结果字段。Termux Chromium 已验证任务显式选择、预览、确认映射；其余浏览器流程和平台原生验收另列 |
| D03.3 通用文件导入与传输已实现 | `internal/files/import.go`、`internal/files/import_job.go`、`internal/httpapi/script_import.go`、`internal/store/migrations/034_script_imports.sql`、`web/src/components/ScriptImporter.vue`、`web/src/scripts.ts`；归档路径/链接安全、单文件与归档入口、schema34 账本及 Job 恢复边界已接通，`TestImportArchivePathRejectsTraversalAndUnsafeNames`、`TestImportArchivesRejectLinksAndTraversal`、OpenAPI 1.9 定向合同、受影响 overlay 测试、vet、Web 类型检查和构建通过。真实浏览器及平台原生验收另列 |
| D03.4 仓库拉取已实现 | `internal/files/repo.go`、`internal/httpapi/script_repo_pull.go`、`web/src/components/ScriptRepoPull.vue`、`web/src/components/OperationPanel.vue`、`tests/web/e2e/scripts.spec.ts`；定向 Go/HTTP、OpenAPI、类型检查、构建及 Termux Chromium 真实浏览器用例通过。本机 HTTP Git 仓库流程覆盖进度显示、响应丢失后原请求恢复、目标内容发布、URL 不出现在响应/浏览器存储及360/1280像素布局；终端回执在快速完成后仍保留。其他浏览器流程和平台原生验收另列 |
| D04 在线脚本已实现 | `internal/onlinescripts/`、`internal/tasks/online_import.go`、`internal/httpapi/online_scripts.go`、`web/src/views/OnlineScriptsView.vue`、`docs/online-scripts-openapi.json`；目录刷新/安装 HTTP 流程、任务导入、raw 与仓库安装、分类字段透传与筛选、主体日志读取有真实服务/HTTP 定向覆盖；新增暂存文件隐藏、非零退出日志排空回归验证。受影响 Go overlay 测试与 vet、Web 类型检查/构建、OpenAPI JSON/引用检查通过；真实浏览器与平台原生验收另列 |
| D05 业务备份与恢复已实现 | `internal/store/business_backup.go`、`cmd/fls-goctl/backup.go`、`tests/go/internal/store/business_backup_test.go`、`tests/go/cmd/fls-goctl/main_test.go`；有效用例覆盖密钥绑定密文、脚本/日志往返、损坏摘要拒绝、已有目标不覆盖和发布前故障清理。Termux 独立二进制完成活动锁拒绝、创建/预览/恢复、源数据不变和恢复服务健康联验；受影响 overlay 测试/vet 与 Windows x86_64 交叉构建通过，不代表 Windows 原生验收。归档包含实例密钥但未加密。 |
| D07 日志管理已实现 | `internal/logmanage/`、`internal/httpapi/logs.go`、`internal/store/migrations/036_log_retention.sql`、`web/src/views/LogsView.vue`、`docs/logs-openapi.json`；定向 HTTP 用例覆盖搜索/尾读、删除回执重放及运行中保护，保留策略行为用例确认只删除过期成功作业日志并保留 running/unknown 历史关联；Web 类型检查和契约字段检查通过。真实浏览器及平台原生验收另列。 |
| 脚本主动通知已实现 | `internal/notify/runcompat.go`、`runserver.go`、`shimfiles.go`、`shims.go`、`internal/runner/notify_env.go`、`internal/store/secret.go`、`docs/RUNNING.md`；定向 Go/HTTP/runner 用例与全量门禁通过，`tests/go/internal/app/server_script_notify_test.go`、`tests/go/internal/notify/runcompat_test.go`、`tests/go/internal/runner/notify_env_unix_test.go` 覆盖兼容入口、仅 loopback token、扇出渠道、空正文跳过、429 与重启/运行结束后 token 失效。真实浏览器和平台原生验收另列。 |
| 订阅管理与环境变量批量导入导出已实现 | `internal/subscriptions/`、`internal/tasks/subscription_sync.go`、`internal/httpapi/subscriptions.go`、`internal/store/migrations/045_subscriptions.sql`、`internal/envmanage/{groups,parse,batch}.go`、`internal/httpapi/environment_batch.go`、`internal/store/migrations/046_environment_groups.sql`、`docs/subscriptions-openapi.json`、`docs/environment-openapi.json`、`web/src/views/{SubscriptionsView,EnvironmentView}.vue`；定向 Go/HTTP/前端用例与全量 `scripts/check-local.sh` 通过，覆盖订阅 CRUD/同步/托管任务、`.env` 解析、导入 skip/overwrite、导出明文不入回执、分组 CRUD 与 2000 上限。真实浏览器和平台原生验收另列。 |
| D08 全局环境变量管理已实现 | `internal/envmanage/service.go`、`internal/httpapi/environment.go`、`internal/store/migrations/037_environment_revisions.sql`、`web/src/environment.ts`、`web/src/views/EnvironmentView.vue`、`docs/environment-openapi.json`；定向用例覆盖值不回显、实例密钥加密、创建/更新/删除修订保护、原请求重放、删除后重建代数、旧密文迁移及 OpenAPI 路由；Web 类型检查和构建通过。真实浏览器及平台原生验收另列。 |
| D09 面板配置已实现 | `internal/panelsettings/service.go`、`internal/httpapi/panel_settings.go`、Runner 容量和设置读取、`web/src/panel-settings.ts`、`web/src/views/PanelSettingsView.vue`、`docs/scheduler-openapi.json`；`TestPanelSettingsWritePersistsWithCASAndReappliesLatestRuntimeValues` 验证默认值、同事务修订、原回执重放和运行时设置重放，`TestRunQueueCapacityChangesPreserveExistingClaims` 验证容量下调不清除旧队列、FIFO 派发及新 admission 上限；旧时间/超时/延迟专项、HTTP/OpenAPI/SPA 路由和 Web 原请求恢复用例通过。类型检查、前端定向用例与构建通过；真实浏览器和平台原生验收另列。 |
| D10 账户安全设置界面已实现 | `web/src/account-security.ts`、`web/src/views/AccountSecurityView.vue`、`web/src/router.ts`、`internal/httpapi/router.go`；密码轮换成功撤销会话并跳转登录、响应丢失保持锁定且不重发的有效 Web 用例通过；SPA `/security` GET/HEAD 与方法边界 Go overlay 测试、Web 类型检查/定向用例和构建通过。真实浏览器和平台原生验收另列。 |
| D11 系统服务控制源码已实现 | Linux `internal/manager/service_systemd.go` 与 Windows `internal/manager/service_windows.go`、`system_identity_windows.go`、`system_paths_windows.go`、`cmd/fls-go/service_windows.go`；CLI 状态/安装/移除/启停/重启绑定固定安装身份，面板 `internal/servicecontrol`、`internal/httpapi/service_control.go` 与 `/service` 控制入口已接通。Windows 使用独立虚拟服务账户及 unrestricted service SID，数据 ACL 单独授权；systemd/SCM 恢复策略接收面板 restart。manager/app/CLI/service-control overlay 测试、vet、Web 类型检查/构建通过；Windows manager、app、服务宿主及 CLI 测试二进制仅交叉编译通过。Termux 无 systemd/root，Linux/Windows 原生验收另列待验收。 |
| D12 完整更新源码已实现 | `internal/manager/online.go`、`options.go` 与 `manager.go` 提供在线包选择/校验及 system 服务协调；`replacement.go`、`replacement_windows.go`、`update_status.go` 和 CLI 提供 Windows 私有 ACL helper、原进程确认、安装身份二次绑定及不可覆盖原回执。根目录 `online_test.go` 验证真实包下载、篡改、渠道与跳转，`replacement_test.go` 验证等待失败不修改程序、等待期间身份变更拒绝、真实替换/数据保留、并发回执唯一发布及损坏终态拒绝；manager/CLI 定向测试、受影响 vet、Windows CLI 与 manager 测试交叉编译通过。`packaging/smoke-release.mjs` 已接入安装内 Windows 管理器及 `update-status` 轮询；Linux/Windows 原生更新与 helper 清理验收未完成。 |
| D13 runtime 组装与 arm64 运行阶段 | `packaging/proot/{assemble-runtime,resolve-debian-packages,install-debian-packages}.mjs` 复验来源和绑定 rootfs 的两档闭包，实际离线 APT 安装；基础档各101个已配置包，完整档 arm64/armhf 为262/257包。基础档实际升级、venv/SSL 与本地 wheel 安装/导入/卸载/依赖检查证据沿用；本轮 arm64 完整档组装、新 CLI 安装及安装后 Node crypto、Java、C/C++ 编译运行通过，armv7/QEMU 完整档也通过包括明确编译/执行在内的全部组装门禁，当前脚本摘要吻合且临时构建输入已清除。根目录来源专项6项通过，包含闭包/配置状态/rootfs 绑定、档位选择、epoch 命名和校验缓存离线复用；仅新增缓存用例并扩展原闭包用例。Go 清单边界用例先复现旧64 KiB上限拒绝，再验证96 KiB接受和超过128 KiB拒绝，受影响 vet 通过。模拟安装600秒超时已实际复现并仅将批量 APT 安装上限调整为1800秒，重试成功；其他 guest 命令仍600秒。此前升级恢复和 healthz 证据沿用，不重复测试；Windows CLI 仍仅交叉构建。模块载荷和生命周期已实现，平台原生交付仍待验收；模拟不代替原生验收，D13 整体未完成。 |
| D13 受管部署选择与成对回退阶段 | `internal/prootruntime/deployment*.go`、受影响的 runtime/upgrade 及 `cmd/fls-goctl/proot.go` 已接通选择、查询、持锁启动、目标绑定恢复和捕获实例后等待停止。根目录两项部署用例覆盖 CAS/幂等/私有状态/失配/锁，扩展原监管用例使用实际 `httpapi.Health` 类型，先复现字段形状错误再修复；新增一项停止期间替代实例出现时不得追停的用例，参数拒绝复用既有测试。定向测试、受影响 vet、Android CLI 构建及 Windows 交叉构建通过。隔离干净提交构建两个无 tag 的候选包，经现有严格包校验；与既有 python/all runtime 实际完成29条命令/健康证据，包含双版本启动、成对恢复/切回和重复目标不反向交换、未知目标不改选择、升级后未提交选择拒绝启动、同实例树释放及数据哨兵保留。另验证仅改变合法程序清单原始字节也拒绝状态就绪及启动，恢复原字节后就绪；未重跑 APT/语言或无关业务测试。模块模板、离线 ZIP 与原生交付仍未完成。 |
| D13 受管安装与升级编排阶段 | `internal/prootruntime/deploy_unix.go` 与 CLI 提供单锁安装编排，提取既有 prepare/install/upgrade 的持锁 helper，复用原事务及选择发布。根目录新增一项持锁重查原选择/原实例/等待截止用例，原监管用例扩展无效包不停服及过期捕获实例不得重绑，参数拒绝复用原用例；只运行受影响准备/安装/升级/监管和选择测试，vet 及 Android CLI/Windows 交叉构建通过。复用两档 runtime 和两个已验证候选包，在新独立根实际完成18条安装/健康证据：首次安装、运行中升级期间SIGTERM取消、原选择保留且组合失配拒绝就绪、原摘要重试复用已发布程序和已切换runtime、重复选择保留回滚点、同名合法清单冲突/过期请求/无效包在预检失败且原实例继续运行、持锁排斥低层选择、回滚槽保留拒绝及数据哨兵保留。可控socket额外确认只发送预检捕获ID的停止请求，替代实例不追停；真实同目标重试停止同一原实例、完成后仍停服，最终省略listen的重试保留原自定义端口。未重组装runtime或重跑语言/无关业务测试；离线模块 ZIP 与 Magisk App 安装入口由模块载荷阶段补齐。 |
| D13 runtime 传输归档阶段 | `internal/prootruntime/archive*.go` 及 CLI 提供独立安全归档，普通发行归档限制不变；显式目标 ELF 校验不扩大宿主运行支持。根目录仅新增2组有效用例：内容/长链接/权限/时间/合法 dpkg 冒号文件名往返、摘要/替换/取消，以及精确拒绝边界的16种成员/损坏流场景；复用既有CLI参数测试。受影响安装用例、vet、最终Android CLI及Windows交叉构建通过。真实arm64基础档和armv7完整档共21571个文件、2647条链接逐项一致，24处setuid/setgid去除、7处sticky保留；源产物未修改。解包后的arm64 runtime实际受管安装，原数据哨兵保留且未启动服务；最终CLI实际解包期间SIGTERM后取消、无目标发布且无暂存遗留。没有重组装或运行语言/无关业务测试；传输阶段已完成，原生模块交付仍待验收。 |
| D13 Magisk/KernelSU 模块载荷与生命周期阶段 | `internal/prootruntime/module*.go`、`modulefiles/`、`cmd/fls-goctl/proot_module.go`；模块 manifest 格式2绑定11个载荷，ZIP 外层为10个平铺成员及两个固定 `META-INF/com/google/android/` 安装入口，其他嵌套路径拒绝；完整包与执行 bootstrap 身份绑定，runtime 内层复用专用归档；安装 pending 保留原输入，未知结果不盲目重发，service/action/uninstall 只调用受管 CLI。原有 ZIP 安全用例覆盖路径/链接/模式/重复/摘要/JSON 失配和假包拒绝；本轮扩展为合法固定嵌套入口可解包、未知嵌套路径拒绝，并运行模块 ZIP 定向测试。独立干净 checkout 构建 dev.9003/dev.9004 arm64 完整包及候选 ZIP；Termux 隔离根验证实际安装/程序升级、health ready、action 操作、pending 后 SIGTERM/同包恢复、卸载停服和数据保留。首次联验发现 supervisor 未提供必需日志文件并拒绝启动，修复后再次构建并验证通过。候选仅用于联验，不是发行包；Magisk/KernelSU App 安装入口此次补齐，`/data/adb` 原生验收仍待完成。 |
| 渠道字段与管理已实现 | `internal/notify/schema.go`、`internal/notify/service.go`、`internal/httpapi/notify.go`、`web/src/views/NotificationsView.vue` |
| 默认策略及修订已实现 | `internal/notify/service.go`、`internal/store/migrations/022_notification_policy.sql` |
| 全部渠道测试投递与恢复已实现 | `internal/notify/channels.go`、`internal/notify/deliveries.go`；`notifications.test` 发送固定测试正文 |
| 运行策略与事件证据已实现 | `internal/notify/events.go`、`internal/store/migrations/023_run_notifications.sql`、`internal/runner/service.go`、`internal/runner/retry.go` |
| 任务终态通知与有界日志已实现 | `internal/runner/worker.go`、`internal/runner/task_changes.go`、`internal/runner/notifications.go`、`internal/app/server.go`；应用注入通知服务并注册 `notifications.event`，仅未注入服务的独立 runner 仍拒绝非 `none` 策略 |
| 业务历史与显式重试已实现 | `internal/notify/deliveries.go`、`web/src/notifications.ts`、`web/src/views/NotificationsView.vue`；业务与测试投递共用 `jobs` 状态 |
| 任务表单通知策略已实现 | `web/src/components/NotificationPicker.vue`、`web/src/views/TaskFormView.vue` 与 `web/src/components/TaskRunControls.vue`；有效 Web 工作流、类型检查、构建及生产客户端到真实程序的保存/执行联验通过，真实浏览器另列 |
| 系统事件及持久登录锁定已实现 | `internal/notify/system.go`、`internal/auth/login_failures.go`、`internal/httpapi/notify.go`、`internal/store/migrations/024_system_notifications.sql`、`web/src/main.ts` 和 `web/src/page-notifications.ts`；Go/Web 定向验证与独立程序升级、真实投递和强制重启联验通过 |
| D01 通知向导已实现 | `internal/onboarding/service.go`、`internal/notify/deliveries.go`、`internal/httpapi/onboarding.go`、`internal/store/migrations/025_onboarding_notification.sql`、`web/src/onboarding.ts`、`web/src/views/OnboardingView.vue` 和 `web/src/views/NotificationsView.vue`；成功测试证据、同事务回执及原请求恢复通过有效定向用例和独立程序联验；Bot 确认已由 schema30 的 D02.5–D02.6 单独实现 |
| D02.5–D02.6 Bot 首次配置确认已实现 | `internal/bots/onboarding.go`、`internal/onboarding/service.go`、`internal/httpapi/onboarding.go`、`internal/store/migrations/030_onboarding_bots.sql`、`web/src/onboarding.ts`、`web/src/views/BotsView.vue`、`web/src/views/OnboardingView.vue` 与 `docs/onboarding-openapi.json`；有效服务/迁移/HTTP/OpenAPI/UI 用例、受影响 vet/类型检查/构建及 schema29→30 独立真实浏览器联验通过；`doc/verification/onboarding-bots/smoke-hHEpIG/result.json` 为本地证据，不提交 |
| Telegram 基础接入已实现并完成阶段验证 | `internal/bots/`、`internal/httpapi/bots.go`、`internal/store/migrations/026_telegram_bot.sql`、`web/src/bots.ts`、`web/src/views/BotsView.vue` 及 `docs/bots-openapi.json`；根目录 Bot 协议、HTTP/Web 及受影响向导用例通过，独立程序与真实浏览器已通过；首次配置成功确认见 D02.5–D02.6 |
| QQ 基础接入已实现并完成阶段验证 | `internal/bots/qq.go`、共用 service/runtime、`internal/httpapi/bots.go`、`internal/app/server.go`、`internal/store/migrations/027_qq_bot.sql` 与迁移注册、`web/src/bots.ts`、`web/src/views/BotsView.vue`、`docs/bots-openapi.json`；有效协议、HTTP、存储和 QQ Web 专项、构建、独立升级/TLS/强制重启、真实浏览器及撤销/禁用和一致性核验通过 |
| OneBot 基础接入已实现并完成阶段验证 | `internal/bots/onebot.go`、共用 service/runtime/QQ 认领路径、`internal/httpapi/bots.go`、`internal/app/server.go`、`internal/store/migrations/028_onebot_v11.sql` 及迁移注册、`web/src/bots.ts`、`web/src/views/BotsView.vue`、`docs/bots-openapi.json`；根目录实际协议/HTTP/store/UI 专项、类型检查及构建通过，独立升级/绑定/只读回复/强制重启/撤销/禁用/一致性和真实浏览器核验通过 |
| 三适配器通知目标与共用管理已实现并完成阶段验证 | `internal/notify/bots.go`、`internal/bots/notifications.go`、`internal/notify/service.go`、`internal/notify/events.go`、`internal/notify/deliveries.go`、`internal/app/server.go`、`internal/store/migrations/029_bot_notification_targets.sql`、`web/src/notifications.ts`、`web/src/views/NotificationsView.vue`；根目录实际协议、迁移和 UI 定向验证、构建、独立程序与真实浏览器通过；共用 `web/src/components/OperationPanel.vue` 的默认引用更新缺陷已复现修复，既有参数化用例验证默认更新和显式 opt-out；目标契约为 `docs/bot-notifications-openapi.json` |
| 代理管理、执行与诊断已实现 | `internal/proxies/`、`tests/go/internal/proxies/` 及既有 runner/HTTP 用例；真实 HTTP/SOCKS/Git 请求、修订绑定、恢复及隔离程序 API 联验通过 |
| 旧历史、脚本、日志及设置迁移已实现 | `internal/legacyimport/`、`tests/go/internal/legacyimport/import_test.go`、`tests/go/cmd/fls-go/main_test.go`；只读预览、冲突保留、失败回滚、显式恢复及真实 CLI/HTTP 联验通过 |
| 旧任务/合集 ID 访问已实现 | 旧32位 ID 的真实导入、编辑/配置、合集及历史页面联验通过；360与1280像素视口的旧历史 ID 展示已验收，不等于代理/通知页面全部验收 |

<details>
<summary>各阶段的详细验证记录（不作为新的开发任务）</summary>

保留以下历史证据供复核；其中用例数量、平台和 schema 版本均属于各阶段，不表示本次重新运行或全部发布门禁已通过。

### D03.2 只读预览基础（阶段记录）

- **已通过，阶段专项**：只在根目录已有测试文件扩展4个综合用例，覆盖全树内容/替换身份/空文件和目录/暂存证据、父子占用及拒绝认领完整回滚、结构化 `task`/不透明命令/配置子路径/原 Run 快照/引用超限，以及 Cookie/Bearer 认证、严格查询、隐私和只读 HTTP 行为。复用既有链接/硬链接、持久和内存容量、执行解析器及 OpenAPI 用例，验证受影响边界；未运行未受影响整批或 Web 测试。发现预览先做 Lstat 导致外部链接错误分类、测试包导入执行器形成循环依赖，分别先核对父路径、抽出共用既有词法后通过；没有复制解析器或放宽安全检查。
- **已通过，构建与真实程序**：受影响 files/taskcommand/tasks/httpapi/runner 的 overlay vet、本机 Android ARM64 与 Windows x86_64 构建通过；Windows仍只是交叉构建。独立新运行根验证真实任务的 rename/delete 预览、完整目标/配置映射、秘密隔离、无业务/文件变化及 SQLite integrity/foreign-key；3个检查点通过，程序退出0。证据为本地 `doc/verification/file-change-preview/smoke-pGetA1/result.json`；临时脚本的201状态断言及宿主 SQLite 客户端不匹配修正后在原运行根接续，不重复创建账户/任务，临时验证源码验后移除，既有用户预览不动。
- **当时的实现边界**：本段记录只读预览阶段的实现范围；当时重命名/删除执行和任务配置引用流程仍在接通中。D03.2 当前完成状态及后续生命周期验证见上方“进度总览”和“已实现项的验证依据”。真实浏览器和平台原生验收仍单独待验收。

### D03.2 空目录创建 API（schema32）

- **已通过，定向验证**：`TestScriptDirectoryCreateReceiptAndPublishedRecovery` 覆盖持久回执、删除后的原请求重放不重建、目标冲突及发布后中断恢复；HTTP 综合用例覆盖认证/CSRF、严格 JSON、意图绑定预览、原回执重放、目标冲突、unknown 及显式 verify；迁移与 OpenAPI 用例验证 schema32 账本约束及真实字段契约。受影响 files/httpapi/store overlay vet 通过，Windows x86_64 交叉构建通过；这些不代表原生 Windows 验收。
- **已通过，Web 专项**：脚本目录内可创建空目录，先绑定完整目标路径做只读意图预览，再显式确认；原请求 ID 先保存到当前实例/主体存储，不保存路径或确认令牌。丢失响应后跨重挂载只查询原请求，unknown 保持锁定，显式核对原 Operation 后才解除。新增专项覆盖单次 POST、无路径持久化及核验成功，目录刷新显示新项；受影响脚本客户端与 UI 用例、Web 类型检查和构建通过；没有重复运行无关测试。
- **当时的范围边界**：本段记录空目录创建阶段；D03.2 后续的变更账本生命周期已在上方列为已实现，真实浏览器和平台原生验收仍另列。

### 文本文件创建（schema31）

- **已通过，定向验证与构建**：复用根目录文件Writer综合用例，3个创建专项覆盖无覆盖发布/原重放、prepared启动不发布及原失败、发布成功事务失败保留unknown、外来暂存不删除、创建/更新互斥、容量拒绝回滚及同主体显式核验。HTTP综合用例覆盖Cookie/CSRF、严格字段/摘要预览、原回执/202及显式核验路由；已有OpenAPI用例校验新POST与Schema/引用，schema31用例覆盖旧更新保留、账本约束和重开。5个受影响共享占用/核验用例通过。受影响Web 3个文件92项、类型检查、Web构建、files/httpapi/app/store overlay vet及本机/Windows x86_64构建通过；未重跑Bot等无关阶段，Windows仅交叉构建。
- **已通过，独立程序与真实浏览器**：独立schema30程序创建合成账户后升级31，密钥/账户保留。真实Termux Chromium创建长文件名，提交响应故意丢失后跨刷新恢复锁定，只查询原请求并显式核验，POST共1次、原终态version不变；浏览器未缓存路径/文本/令牌，文件权限0600，无页面错误。360/1280布局与4张截图已审查。已发布空文件的终态事务故意失败后强制结束，重启只核对原证据恢复成功并清理占用，不重新发布；SQLite integrity/foreign-key通过。4个不同阶段检查点通过，证据为本地 `doc/verification/script-create/smoke-sQTtP3/result.json`，不提交。初次临时脚本修正Termux Playwright平台识别、session_token/required字段及密钥路径后，接续同一运行根，不重复创建账户或已经通过的阶段；联验进程停止，临时脚本移除。平台原生发布门禁仍未通过，不打tag。

### 三适配器通知目标（2026-12-14）

- **已通过，实际协议**：`tests/go/internal/bots/notifications_test.go` 的 `TestBotNotificationTargetsActualProtocolsAndRevocation` 三适配器参数化用例验证真实 HTTP/SDK/反向 WebSocket、同主体绑定、默认策略、测试原回执不重发、Run 事件加密正文及截断、unknown 持久 Job/队列重开不重发、明确拒绝、撤销后拒绝测试/重试，以及失效目标停用、清空默认、删除和历史保留。Telegram 拒绝响应 fixture 修正后仅回归该分支通过；受影响的既有 QQ/OneBot 协议用例通过，不重复未变化的基础流程。
- **已通过，迁移**：`tests/go/internal/store/store_test.go` 的 `TestSchemaTwentyNinePreservesNotificationReferencesAndCiphertext` 验证 schema28 到29渠道密文、默认策略修订、认证/任务引用、旧 deliveries 自重试关系、删除保护触发器与外键保留；受影响的创建/重开用例通过。旧迁移 checksum 未修改。
- **已通过，界面与契约**：根目录 `tests/web/unit/notifications-ui.test.ts` 的三适配器目标工作流验证真实绑定选择、显式 revision4 到5、重读不重绑、丢失响应只写1次、重挂载锁定及配置不缓存；最新类型检查、Web 构建通过。Bot OpenAPI 1.3.0 的135个引用、通知目标契约1.0.0 的39个引用结构化解析通过。
- **已通过，真实程序与浏览器**：独立 schema28 程序创建合成账户、旧普通渠道及 Bot 凭证，升级29后密文和配置保留；新启动入口通过真实 OneBot 绑定接通目标测试、default 任务终态正文和系统页面事件。未确认发送后强制结束，原 Job 重启为 unknown，不重发；显式重试成功并保留原 unknown 与 retry_of。发送中配置变更或撤销关闭旧授权，原 Job 保留 unknown，新 admission 拒绝失效目标；目标停用/清空引用/删除后原历史保留，SQLite integrity/foreign-key 通过。真实 Termux Chromium 创建目标、刷新不重绑、修订2到3显式更新、丢失响应跨刷新锁定、原回执恢复、秘密/配置不缓存和360/1280布局通过，无页面错误，截图已审查。证据为本地 `doc/verification/bot-notifications/smoke-6gGKy9/result.json`，9个检查点通过。
- **已通过，修复与收尾**：真实浏览器复现原回执已成功但引用仍 unknown；既有 OperationPanel 别名恢复用例同样失败，根因为 Vue 将未提供的可选布尔属性默认成 false。使用显式默认 true，扩展同一用例验证默认更新与显式 false 保持原引用，两分支通过；不削弱向导自身的恢复边界。原运行根只接续剩余核验，没有重做升级、绑定、目标创建或更新，原更新 PUT 总共1次；临时脚本的 Playwright 导入/登录跳转问题已校正。受影响包 overlay vet、最新类型检查、Web 及内嵌新资产的本机/Windows 构建通过，Windows 不算原生验收。临时脚本移除、全部独立进程清理，既有预览未改动；已随 `fcae739` 提交推送，不发行、不打 tag；当时整个 D02 仍未完成。

### OneBot v11 基础接入（2026-12-14）

- **已通过，受影响共用路径**：Telegram/QQ 实际协议及 schema26 升级到当前迁移的定向验证通过，bots 0.440秒、store 0.137秒；旧 HTTP 能力列表断言随后修正并通过，不视为生产错误。
- **已通过，新增协议与迁移**：实际反向 WebSocket 综合用例及 schema27 到28保留 QQ 数据专项通过，bots 0.366秒、store 0.148秒。增加身份确认前禁止回复及真实1 MiB超限帧保护后，仅回归受影响的 OneBot/HTTP，用例通过，bots 0.403秒、httpapi 0.603秒。覆盖独立鉴权/来源/角色、实际 `get_login_info`、私聊/群绑定和回复、持久去重、failed/unknown 确认、断线重开原 Job、认领失败回滚与显式重启、撤销后拒绝查询及 self_id 变化撤销。
- **已通过，界面与类型检查**：QQ/OneBot 共用参数化工作流2项通过、1项未受影响跳过，2.03秒；覆盖专用字段、未保存切换及原请求恢复。最新 Web 类型检查通过，没有重跑未受影响的 Telegram 工作流。
- **已通过，契约与构建**：OpenAPI 1.2.0/schema28，6个路径、40个 Schema、135个引用解析通过；`/ws` 使用面板根服务器和独立 OneBotBearer，不继承 `/api/v1` 或面板会话。README 中英文及项目/运行说明已同步。Web 构建、受影响 bots/httpapi/app/store 的 overlay vet、本机及 Windows x86_64 构建均通过；Windows 仍仅交叉构建。

- **已通过，独立程序与真实浏览器**：原 schema27 程序创建合成账户和禁用 QQ 凭证，新程序升级28保留原密文和配置。真实反向 WebSocket 完成身份确认、绑定及 `/status` 只读回复；未确认发送后强制结束，重启原 Job 为 unknown，重复消息不重发。撤销后等待旧连接关闭再建连，实际查询持久记录但不认领 Job、不回复，最后禁用及 SQLite integrity/foreign-key 通过。真实 Termux Chromium 配置响应故意丢失后跨刷新恢复，PUT 仅1次，专用身份/来源字段、切换保护、接入地址、身份检测、Bot 向导边界、秘密不缓存和360/1280布局通过，无页面错误，截图已审查。证据为本地 `doc/verification/onebot-v11/smoke-v8rtuD/result.json`，共7个通过检查点。

- **联验收尾**：临时脚本首次误用 PATH 中的 x86_64 SQLite，改用 Node 内置只读 SQLite；随后修正列名和只读 busy timeout。数据库证明原绑定已成功，旧绑定回复因联验停止为 cancelled；只接续实际查询、强制重启和撤销收尾，不重跑升级、配置或已通过浏览器。最终退出码0，临时脚本移除、独立进程清理，已有预览未改动；业务审查完成后已随 `eb19b70` 提交推送，整个 D02 和发布门禁仍未完成，不打 tag。

### QQ 官方 Bot 基础接入（2026-12-14）

- **已通过，针对性验证**：Telegram/QQ 实际协议、Bot HTTP、schema27 保留 Telegram 及创建/重开共5项专项，经 `scripts/go-tests.mjs` overlay 使用已有 Go1.26.12 工具链执行；bots 2.049秒、httpapi 0.581秒、store 0.214秒。扩展 QQ 综合用例先复现 HTTP408错误归类为 failed，修复后仅回归 `TestQQActualProtocolBindingDedupeAndUnknownRecovery`，1.661秒通过，不重复 Telegram/HTTP/store。覆盖错误鉴权、沙箱 token/业务域分离、响应上限、重定向/缺失身份拒绝、限流、认领回滚、群/私聊隔离、撤销后真实查询、重连/重启、持久去重及 unknown 不重发。
- **已通过，界面与构建**：QQ 界面综合用例1项通过、1项未受影响跳过；用例按真实对话框的“返回”按钮修正，不放宽业务校验。最新类型检查、受影响 bots/httpapi/app/store/notify 的 overlay vet、Web 构建及本机/Windows x86_64 构建通过，Windows 仍仅交叉构建。Bot OpenAPI 已到1.1.0，32个 Schema、111个引用解析通过，README 中英文和项目/运行说明已同步。
- **已通过，独立程序与部分浏览器**：原 schema26 程序创建账户和 Telegram 凭证，新程序升级27保留原数据及回执；固定域名的真实 TLS token/网关/身份/绑定/任务回复通过。强制结束后保留 unknown、绑定和持久去重，重复消息不重发，Bot 向导仍 pending。真实 Termux Chromium 配置响应故意丢失后跨刷新恢复，配置 PUT 仅1次；QQ 专用表单、切换保护、身份检测、向导边界、秘密不缓存和360/1280布局通过，无页面错误，截图已审查。证据为本地 `doc/verification/qq-bot/smoke-U9ztX9/result.json`。
- **已通过，交付收尾**：原会话 `72113` 在 `revoke durable barrier` 超时，数据库证明撤销原回执成功、两条联验消息均未入库；根因为临时脚本撤销后立即使用仍未关闭的旧连接。脚本改为等待新连接，并在原运行根只接续最后阶段；读取原成功撤销回执，真实查询持久记录但不认领 Job、不回复，随后禁用及 SQLite integrity/foreign-key 核验通过。会话 `75714` 退出码0，证据共7个通过检查点；没有重跑升级、绑定、任务回复或浏览器工作流，临时脚本/hosts及独立进程已清理，已有预览未改动。平台发布门禁仍未通过，不打 tag。

### Telegram 基础接入（2026-12-14）

- **已通过**：`TestTelegramActualProtocolBindingAtomicCursorAndUnknownRecovery`（0.417秒）；强制命令 Job 写入失败时，SQLite 游标及远端下一次 `getUpdates` 的 offset 都不前进。原密文上下文、状态查询 SQL 和旧 wake 自动重启问题已修复。
- **已通过**：`TestTelegramHTTPConfigurationBindingAndOriginalReceipts`（0.601秒）。原失败将 SPA 的既有 `no-cache` 错当成认证 API 的 `no-store`；修正为严格验证 SPA 缓存、HTML 及入口后通过，不放宽认证响应边界。
- **已通过**：Bot UI 综合用例1项，覆盖撤销、unknown 跨重挂载恢复、秘密隔离、恶意 Job 结果拒绝和旧会话取消；受影响通知向导综合用例1项通过，另外2项未受影响跳过。修复刷新抹掉恢复错误及旧请求清空新会话 Token 的生产问题；沿用已通过的5项引用用例，不重复运行。
- **已通过**：最新类型检查、受影响 bots/httpapi/app/store/notify 的 overlay vet、Web 构建、本机及 Windows x86_64 构建；`docs/bots-openapi.json` 的5个路径、20个 Schema、82个引用解析通过。交叉构建不是 Windows 原生验收。
- **已通过，独立程序收尾**：在原 `smoke-BIJzq3` runtime 恢复原协议端口，公开 Operation 读取与 by-request 一致，原 Job/Operation 为 unknown、游标3，重启新 `sendMessage` 为0；绑定保留/撤销、禁用、Bot 向导仍 pending、SPA/资产逐字节及 SQLite integrity 通过。初次续验缺少登录返回401后补合成账户登录再验证，没有重复升级、创建、绑定或任务查询。证据为本地 `doc/verification/telegram-bot/smoke-BIJzq3/result.json`，临时脚本已移除，所有联验进程已停止。
- **已通过，真实浏览器**：本地 `browser-tgdiDq` 使用独立运行根和真实 Termux Chromium，配置写入1次，故意丢失提交响应后跨刷新恢复不重配，真实身份测试、一次性绑定及确认撤销通过；Bot 配置/测试不冒充向导成功，显式跳过后才进入面板。360/1280像素页面、控件和文本无溢出，无 JS 错误，Token/绑定码不进入浏览器存储；截图已审查，临时脚本及联验进程已清理。证据为 `doc/verification/telegram-bot/browser-tgdiDq/result.json`，不重复已有专项，不代表平台原生或全部代理/通知页面验收。

### Bot 向导成功确认（schema30）

- **已通过，定向验证**：复用根目录 Go 服务综合用例 `TestBotConfigurationRequiresOriginalEvidenceAndAtomicCommit` 覆盖 Telegram/QQ/OneBot 三适配器的原身份检测、有效绑定/修订与主体校验、unknown 拒绝、失败回滚及成功提交；迁移、HTTP/OpenAPI 用例覆盖 schema30 旧状态/绑定/通知证据保留、CSRF/Origin、严格五字段和原回执。Bot UI Telegram 成功配置工作流定向通过；QQ/OneBot 分支已通过。类型检查、受影响 Go 包 overlay vet、Web 构建、本机及 Windows x86_64 交叉构建通过，Windows 不代表原生验收。
- **已通过，独立程序与浏览器**：从 schema29 的真实 OneBot 绑定与中断身份检测开始，接续原运行根升级 schema30；旧跳过、绑定和 unknown Job 均保留，重启不自动重测或确认。真实 Termux Chromium 身份检测成功、绑定选择及 360/1280 布局通过；故意丢失确认响应后跨刷新保持锁定，恢复后仅发送一次确认 PUT；随后撤销绑定并修改 Bot 配置，原请求重放仍返回原证据且不再次检测/发送。重开后证据保留，SQLite integrity/foreign-key 检查通过。6个不同阶段检查点通过（schema30恢复检查在接续运行时重复核对）；截图已审查，临时脚本与联验进程已清理。证据为本地 `doc/verification/onboarding-bots/smoke-hHEpIG/result.json`，不提交；平台原生与代理/通知页面验收仍另列。

### 其他已完成阶段

- D01 只扩展根目录已有有效测试：1个 Go 服务综合用例验证真实 Webhook、unfinished/unknown/系统事件拒绝、渠道/主体/修订/版本绑定、回执失败完整回滚、渠道删除后原重放、Bot 不提前完成及重开持久证据；已有迁移和 HTTP 用例验证 schema25 保留旧状态、认证/CSRF/幂等、严格配置字段与 OpenAPI，原跳过流程定向通过。Web 验证向导内创建/测试/成功确认、存储失败不发送、未知原请求跨 Pinia 重建、当前 complete 不替代原回执、无关回执拒绝和旧会话取消，普通通知管理流程未被破坏；最新异步组件调整后仅回归受影响的向导工作流及类型检查。Web 构建、受影响 Go 包 vet、本机与 Windows x86_64 构建通过。独立旧 schema24 程序创建渠道并实际成功测试后，新程序升级25保留原数据；第2次测试接收后强制结束，重启保留 unknown 且不重发，不能用于配置确认。生产前端 store 恢复故意丢失的原确认响应；通知完成后 Bot 仍 pending，显式跳过才完成，渠道改版后原配置重放保留旧证据。共2次真实请求、1次接收端确认，1次 unknown，没有自动重发；重启持久状态、schema24 到25检查点及 SPA 路径均通过。证据为本地 `doc/verification/onboarding-notification/smoke-6Gfx84/result.json`；联验进程已停止，临时脚本已移除，已有用户预览未改动。真实浏览器和平台原生验收仍未完成，不打 tag。

- 系统事件在已有根目录测试文件中新增4个有效 Go 集成用例，覆盖旧事件升级/密文绑定、空 Run 的不可变约束、实际失败阈值、锁定/告警回滚、成功重置与重启保留、来源容量、认证/CSRF/幂等、101渠道及未认领容量、真正 HTTP 发送和版本绑定重试。扩展已有 Web 工作流并新增1个真实路由控制器用例，验证系统详情、严格元数据、不伪造 Run 链接、只按认证路径发事件、存储失败不发送、unknown 不重发及旧会话取消；发现并修复未知页面事件引用误锁渠道编辑的问题。仅定向验证新增或受影响行为，未重复运行未受影响的整批测试；类型检查、Web 构建、受影响包 vet、本机及 Windows x86_64 构建通过。旧 schema23 程序在独立目录生成任务通知后，新程序升级到24，保留原事件密文及 Job 关联；生产前端客户端完成页面原请求重放、实际页面/登录阈值投递、公开正文隔离、真实 TCP peer、强制结束后 unknown 不重发和显式重试原正文联验。共5次真实请求、4次接收端确认，1次未确认请求保留 unknown；登录锁定跨重启保留。证据为本地 `doc/verification/system-events/smoke-N3dtN9/result.json`；联验进程已停止，临时脚本已移除，已有预览未改动。真实浏览器和平台原生验收仍未完成，不打 tag。

- 任务表单只新增1个有效工作流用例，覆盖分页跨页选择、停用/认证渠道、版本变化拒绝、预检锁定、会话变化取消旧校验、默认/none、自定义空选择、读取失败、隐私和未知写入跨页面恢复；扩展已有后台读取用例，先复现丢失原通知策略，再修复初始化分支。执行控件既有409恢复用例覆盖版本冲突、停用和认证渠道。修复测试刷新等待及过期错误文本后，3个受影响用例定向通过，其他已通过且未受影响的用例未重复运行；最新类型检查和 Web 构建通过。隔离程序使用生产前端 `models/notifications/runs` 客户端完成 custom 创建、default/none 编辑及三种策略实际执行，两次业务投递成功并关联原 Run；保存后停用渠道的新执行返回409 `notification_disabled`，内嵌 SPA 和最新任务表单资产可读取。资产验证脚本的匹配问题修正后只在原实例只读补验，没有重复发送或运行任务。结果保存在本地 `doc/verification/task-notification-form/smoke-Tft2Jv/result.json`；联验进程已停止，临时脚本已移除，真实浏览器和平台原生验收未完成，不打 tag。

- schema23 任务通知在根目录已有 runner 测试文件中新增1个有效集成用例 `TestTaskNotificationSnapshotActualDeliveryAndRecovery`，覆盖真实脚本输出和实际发送、排队/失败重试原快照、中间失败不发送、full/trimmed、渠道变更拒绝、主体/秘密隔离、原请求重放、显式业务重试、admission 和终态事务回滚、旧 Run unknown 事件及不重复投递。快照复制增加行数校验后仅定向回归此受影响用例，通过（0.334秒），未重复运行未受影响的整批测试。沿用本阶段已通过的通知管理、runner 启动失败、jobs 容量、store 密钥绑定/schema23 及 Web 工作流验证；类型检查、Web 构建、受影响包 vet、本机与 Windows x86_64 构建通过。独立旧 schema22 程序创建账户、渠道、默认策略及 default/custom 两种任务后，新程序升级到23并保留原数据；真实投递、列表/详情、Run 原回执、正文密文/公开响应隐私、原请求重放、强制结束后 unknown 不重发及显式业务重试全部通过。另在终态事件尚未关联 Job 时强制结束，重启完成唯一认领与投递；共4次实际发送，SPA 直达可用，全部联验进程停止，临时脚本已移除。真实浏览器和平台原生验收未完成，不打 tag。

- 普通通知新增3个有效根目录 Go 用例，覆盖全部13种渠道的真实 HTTP/SMTP 协议、签名、结构化模板/大整数、确认缺失与类型错误、响应上限、禁止重定向/自动重试、秘密绑定、字段保留/清除、原回执失败回滚、默认策略修订与重放、认证保护、主体隔离及显式重试；受影响的存储创建/重开与 schema 用例通过。新增1个 Web 工作流用例验证创建/默认策略/测试/版本绑定重试、秘密不缓存和未知写入跨重挂载锁定；类型检查、Web 构建及受影响包 vet 通过。本机及 Windows x86_64 构建通过，Windows 产物确认为 PE。隔离程序真实验证旧 schema21 到22升级、密文、请求重放不重发、默认策略冲突、分页校验、测试成功、强制结束后的 unknown/不重发、显式重试、历史和 SPA；临时脚本已移除，联验服务已停止。没有重跑未受影响的整批测试；真实浏览器与平台验收未完成，不打 tag。

- 代理诊断的有效集成用例覆盖认证 HTTP/HTTPS、SOCKS4/5/5h 真实协议、GitHub 资源及 Git 前缀、3次采样、超限、密码加密/跨 Job 隔离、修订变化拒绝、原回执及显式重试；仅含草稿密文的实例也拒绝丢失绑定后重建密钥。扩展作业与进程既有测试，验证 admission 回滚/重放/资源绑定、旧 Submit 并发行为、私有 stdin/独立 stderr、默认合并输出和进程树释放。仅运行新增或受影响的定向用例，不重复未受影响的整批测试。代理 Web 既有文件的2个用例、类型检查、构建及受影响后端 vet 通过；本机和 Windows x86_64 构建通过。隔离程序真实 HTTP 验证草稿、密文存储、原请求重放、列表/详情、非法目标、重启 unknown/不重跑、版本绑定重试和 SPA；服务已停止，临时脚本已移除。真实浏览器和平台原生验收仍未完成，不打 tag。

- 代理专项只新增1个有效服务集成用例、扩展既有 runner/HTTP 测试，覆盖密码加密与清除、修订冲突、回执失败回滚、绑定删除保护和原请求重放。真实 curl 请求验证认证 URL 编码及 NO_PROXY 覆盖，排队期间更新代理后仍使用认领时的密码；真实 Git 读取本地裸仓库验证前缀重写并保留原 Git 配置。5个定向 Go 用例通过，4个受影响包的 vet 通过；3个受影响 Web 文件共23个用例、类型检查和构建通过，未重复执行未受影响的整批测试。隔离二进制完成 API 创建/更新/原请求重放、绑定任务实际代理请求和认证日志下载；联验发现并修复 SPA `/proxies` 漏注册，追加独立直达与未知路径用例，并在原隔离实例只读复核修复，不重跑业务动作。验证服务已停止、临时脚本已移除；本机及 Windows x86_64 构建通过，浏览器与平台原生验收仍未完成。

- 旧历史导入与存储、schema、runner、HTTP、app、CLI 的7个受影响 Go 包已通过根目录测试 overlay 验证，覆盖只读预览、事务回滚、主体隔离、稳定导入及快照不可变。入口为 `scripts/go-tests.mjs`，导入用例见[已有测试](../tests/go/internal/legacyimport/import_test.go)。
- 前端定向验证覆盖16个文件、320个用例；发现执行引用解析不接受裸旧 ID 后已修复，该文件15个用例定向回归全部通过，其他已通过用例未重复运行。
- 旧历史与 ID 兼容阶段的 `npm --prefix web run typecheck` 和 Web 构建通过。隔离 CLI 预览/应用/重放、HTTP 历史列表/CSV/仪表盘和内嵌浏览器旧 ID 页面联验通过；历史详情原 Operation 请求数为0。最长200字节旧 ID 的窄屏溢出已修复，360与1280像素视口的页面及文本宽度检查、截图均通过；临时验证脚本验收后移除。
- 历史 JSON 字段与行为见[执行契约](runs-openapi.json)；schema20 归属与快照约束见[数据库迁移](../internal/store/migrations/020_legacy_run_owners.sql)。这些证据不代表正式平台发布验收。
- 脚本迁移只扩展已有导入测试与服务启动测试，覆盖只读预览、冲突保留、空/二进制文件、发布后中断恢复、账本提交失败、未归属暂存保留及源变化拒绝。真实 CLI 预览/应用/重放、导入配置读取与导入脚本执行成功；Windows x86_64 仅交叉构建通过，不当原生验收。临时 CLI 联验脚本验收后移除。
- 日志迁移的[已有导入测试](../tests/go/internal/legacyimport/import_test.go)新增1个有效集成用例，覆盖共享/空/二进制、缺失/冲突/权限、主体隔离、快照与日志不可变、完成失败与发布恢复、源变化及内容/身份替换；现有服务启动用例合并脚本和日志未决阶段。受影响的文件、原生执行与 HTTP 下载定向回归通过；3个受影响 Web 文件39个用例、类型检查及构建通过。隔离旧 schema20 程序初始化和历史导入后，新程序完成 schema21 升级、日志 CLI 预览/应用/重放、真实认证下载与历史列表/详情/CSV/仪表盘联验；空日志和二进制原字节均验证，临时脚本验收后移除。Windows x86_64 仍仅交叉构建通过。
- 收尾审查复现并修复父目录符号链接绕过根目录重叠检查的问题；脚本与日志共用规范路径检查，拒绝同根及双向包含关系。已有日志集成用例补入别名重叠与独立目录断言，日志、脚本两项受影响用例定向回归通过，未重复整批测试。
- 其他旧数据盘点与设置迁移新增1个有效[CLI 集成用例](../tests/go/cmd/fls-go/main_test.go)，覆盖默认只读、显式迁移、冲突与无效值、账本失败回滚、旧 JSON 重放兼容、源数量刷新、元数据隔离、秘密不输出及设置读取链路；2个受影响 Go 包的根目录 overlay 测试与 vet 通过。隔离二进制验证设置/脚本/日志组合标志、迁移前0字段到迁移后4字段、重放无变化、认证时间 API 和导入脚本真实执行，运行快照采用超时0及延迟1；源保持只读、验证服务已停止、临时脚本已移除。本机及 Windows x86_64 构建通过，不代替 Windows 原生验收。

</details>

## 推进与验收规则

- 后续开发以本清单为入口；每次只收尾或实现一个明确业务目标，不用整理文档替代代码开发。
- 对应 API、界面和恢复行为（适用时）已实现并取得针对性验证证据后，才将该能力移入“已实现”并标记 `[x]`。仅有数据表或未接通的导入逻辑不算完成；尚缺的联验、平台验收和发布步骤须显式保留，不把源码实现写成正式交付。
- 数据导入、备份和恢复先证明失败时保留原数据；导入默认只预览，确认后显式 `--apply`。`--include-scripts`、`--include-logs`、`--include-settings` 的独立阶段、容量、幂等和未决恢复规则统一见[运行说明](RUNNING.md#旧数据与文件导入)，不在方案中重复维护操作手册。
- 测试优先精简与扩展已有有效用例，合并重复、移除过期或无效用例；只有确实能检测错误的测试才保留，临时验证用例验证后移除。Go 测试必须通过 `scripts/go-tests.mjs` overlay，不直接使用会遗漏根目录测试的 `go test ./...`。
- 只验证新增或受影响的行为，不重复运行已通过且未受影响的整批测试；文档整理不触发无关构建、测试或业务动作。本地临时证据放 `doc/`，不提交 `doc/` 或 `.ai-memory/`，不改动用户已有预览实例。
- 每个开发目标验证后及时提交推送，并同步状态与证据；未通过发布门禁不打 tag。独立 Android APP 不在本路线图范围内。
