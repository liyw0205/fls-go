# 运行基础工程

> 平台范围：本项目只发布 Linux amd64/arm64、Termux arm64 和原生 Android 模块 ZIP。Windows 与 Docker 版本已取消，`v0.1.2-dev.1` 已发布的资产保留可下载但不再更新，也不再为它们维护安装说明。proot 是 Termux 与旧版 APP 的运行环境路线，仍在开发；原生安卓模块已随包附带锁定摘要的 Debian rootfs，面板可将其解包为 chroot 运行环境安装/检测/调用 Python 等解释器（真机刷入验收仍待完成）。部署与测试一律在本机进行。


当前源码提供服务健康诊断、版本查询、SQLite 存储与秘密加密、认证/TOTP/凭证轮换 API、中文浏览器认证与原操作回执，以及任务搜索/筛选/分页/创建/编辑/运行/停止和基础离线管理。手动与 Cron 任务执行、停止、执行查询、原执行回执查询与认证日志下载 API 已接入；任务页面读取真实运行状态、退出码和日志，刷新后恢复原请求与占位。原生运行记录页面提供筛选、分页、实际执行证据、日志与完整 CSV 下载；合法 Run ID 的详情页展示当前 Run 快照和不可变的原执行回执。任务当前页批量管理支持真实预览、确认、逐项作业与原回执恢复。Cron 调度状态提供实际计划和有界触发诊断。Linux 一键脚本见 README，负责在线下载与校验后调用离线管理器。公开预发布见 Releases，能力以对应版本为准；三核心平台已有基础离线 smoke，正式部署仍待独立验收。请使用独立运行目录，保持默认本机监听，不接入真实工作负载。

已实现、待验收和待开发状态统一见[重构路线图](REFACTOR-ROADMAP.md)。当前源码已实现旧运行历史、常规脚本及显式运行日志迁移，旧任务/合集32位 ID 访问兼容，已有定向测试、类型检查、构建及真实 CLI/HTTP 联验证据；schema20 到21升级和日志绑定下载已通过隔离联验，最长旧历史 ID 的360与1280像素展示已验收，不代表正式平台发布验收。

## 旧版执行与日志兼容（本批补齐）

常规任务（手动、Cron、失败重试）合并宿主、全局及任务级环境变量后，覆盖注入 `FLS_TASK_ID`、`FLS_TASK_NAME`、`FLS_TASK_PROCESS_NAME` 和 `PYTHONUNBUFFERED=1`。名称沿用旧版“任务名 → 命令 → 任务 ID”回退；进程标识值为 `fls-task-` 加旧版安全化名称（连续非法文件名字符合并为下划线，压缩空白，名称最多80个字符）。该值是脚本环境中的兼容标识，不表示操作系统进程名已被改写。重试沿用原运行环境快照；脚本调试保留 `FLS_SCRIPT_DEBUG_*`，清除任务三变量，不冒充任务执行。脚本若主动打印环境值，仍可能进入日志；服务不会把环境全文加入原操作回执。

Linux/Android 上 `fls_kill` 兼容默认可用，支持 `-p/-f/-n/-d` 和帮助参数；无参数只显示用法并成功返回，不发送信号。其他平台仍不支持。它会依参数查找和终止进程，应只对授权目标使用；保留现有 PID、端口和自进程保护，不放宽为任意错误参数。

新增认证只读入口 `GET /log/{task_id}?lines=400`（**不带 `/api/v1` 前缀**）。返回 `{"ok":true,"data":{"run":...,"log":"..."}}`，不是旧版 HTML 日志页或旧 `/api/log/{task_id}` 的逐字兼容。选择当前主体该任务最近的 Run（按精确时间及 ID 排序，包含显式迁移归属），尾读最多256 KiB、1–1200行；仅接受单个 `lines` 参数，未知/重复/非法参数返回400。无本人运行记录返回404；未开始且无日志文件的排队、延迟或启动状态返回空正文与真实 Run，不回退到更早日志；文件丢失或身份不符返回现有日志错误。支持既有 Cookie/Bearer 会话，不接受 URL Token；`Cache-Control: no-store`，不创建 Operation、回执、文件或执行。其他主体无法读取。Run 选择与日志读取是独立只读快照，不承诺数据库和文件原子一致，不替代运行历史/原操作查询。契约见 [执行 API](runs-openapi.json)。

旧数据导入报告新增 `not_migrated`（存储路径及排除原因）和 `manual_settings`（未迁移配置键名，不含值）。它们是兼容提示，不证明被排除文件存在，也不自动迁移旧进程、会话或回执。支持新旧导入账本重放：旧账本缺提示时只在内存补全，既有统计、源摘要和原记录不改写。旧 `task_types` 的逐扩展名允许运行开关现在由新版面板设置的 `enabled_types` 提供，可通过 CAS 写入并在新 Run 的认领事务中读取策略快照；旧文档缺该字段时采用内置默认（PS1/BAT 默认关闭，其余受支持类型默认开启）。扩展名别名按规范类型判断，已认领运行和运行中进程不会因后续设置编辑而改变。`online_script_source` 自定义目录地址和面板主题仍不迁移；日志保留采用按账户配置的终态日志天数，单文件大小上限和旧版每任务条数策略没有对应设置。`manual_settings` 只列键名，不能据此认为新版存在可编辑项。

## 从源码构建

工具链版本见 `packaging/toolchains.json`：Go 1.26.12、Node 24.15.0、npm 11.17.0。先构建 Web，再构建依赖内嵌资产的 Go 程序：

```sh
npm --prefix web ci
npm --prefix web run build
go build -trimpath -o bin/fls-go ./cmd/fls-go
go build -trimpath -o bin/fls-goctl ./cmd/fls-goctl
```

构建后的程序运行不需要 Node.js。发布目标是 Linux amd64/arm64、Termux arm64 和原生 Android 模块 ZIP；Windows 与 Docker 版本已取消。Android 工具链或运行检查不能代替 Linux 的独立部署验收。

归档原生检查同时核对宿主内核、CPU 和 Node 的 ELF/PE 文件头，不只信任平台标签。Linux 检查要求可读取内核/proc 证据、常规 Linux 加载器且进程未被跟踪。成功报告含 `native_host`，缺少或矛盾的宿主证据会阻止核验和发布。这些检查不是签名或可信宿主证明。

## 发布操作清单（本机发布，不走 GitHub 工作流）

1. 全量门禁：`bash scripts/check-local.sh`；随后 `FLS_RELEASE_INTEGRATION=1 node --test tests/release.test.mjs`（可用 `FLS_MODULE_ROOTFS_ARCHIVE` 指向已缓存的锁定 rootfs 层避免重复下载）。
0. 更新发布说明：仓根 `RELEASE_NOTES.md` 只维护当前版一节（历史版本说明随各自 Release 的 RELEASES.md 资产留存），发布前替换本版标题、变化与下载文件名。
2. 构建网页：`node packaging/build-web.mjs --tag <tag> --commit <sha>`。
3. 构建平台包：`node packaging/build-release.mjs --tag <tag> --commit <sha> --out dist/release`；精简包：`node packaging/build-variants.mjs --tag <tag> --commit <sha> --out dist/release-lite`。
4. 校验清单：`node packaging/verify-release.mjs --tag <tag> --commit <sha> --out dist/release`。
5. 推送代码与标签：`git -c http.version=HTTP/1.1 push https://github.com/liyw0205/fls-go.git <sha>:refs/heads/main`，再推送 `refs/tags/<tag>`（非强推；main 若已前进先合并）。
6. 上传并发布：`GITHUB_REPOSITORY=liyw0205/fls-go GITHUB_TOKEN=$(gh auth token) TAG=<tag> COMMIT=<sha> node packaging/publish-release.mjs --phase prepare --directory dist/release --lite dist/release-lite`，核对输出资产与 SHA 后 `--phase publish --id <release_id>`。
7. **更新模块渠道**：`node packaging/update-version-json.mjs --tag <tag> --commit <sha>` 生成仓根 `version.json`（versionCode 取 tag 提交 epoch，与 `module.prop` 一致），提交并推送 main；Magisk / KernelSU 管理器据此向旧模块推送更新。发布后可用 `--check` 验证一致性。

## 启动与检查

```sh
./bin/fls-go version --json
./bin/fls-goctl version --json
./bin/fls-go serve --listen 127.0.0.1:15700 --data-dir "$PWD/.test-fls-go/manual"
```

浏览器访问 `http://127.0.0.1:15700/`。没有管理员时，面板生成 `admin` 和随机密码。请在运行面板的设备上读取数据目录内的 `initial-credentials.json`，不要从日志查找密码。登录后更改密码，面板会删除初始密码文件并撤销旧会话。要手动创建账户，用 `--local --manual-setup` 启动后在本机打开 `/setup`。服务状态页会显示当前连接状态；刷新失败时，保留上次结果并明确标为旧记录。

旧版常用页面地址提供有限的永久重定向：`/history`→`/runs`、`/env`→`/environment`、`/proxy`→`/proxies`、`/pull`→`/scripts`、`/deps`→`/dependencies`、`/notify`→`/notifications`、`/panel/status`→`/service`、`/config`→`/settings`，以及 `/task/new`、`/task/edit/{id}`、`/task/config/{id}`、`/collection/new`、`/collection/edit/{id}` 到对应新页面。会保留查询字符串。旧 `/api/*` 表单接口不做 URL 别名，因为方法、认证防护和 JSON/表单契约不同；`/backup`、`/about`、旧单任务 HTML `/log/{task_id}` 也没有页面别名。旧的在线脚本刷新、安装、任务导入与同步历史不迁移；新版刷新与安装作业使用统一 Job 和 Operation，并在在线脚本页提供对应主体隔离的分页历史；旧任务链接/导入细分记录、归档及逐接口等价流程不迁移。旧代理诊断、通知投递和配置应用回执同样只盘点，不改写成新版原生回执。

业务备份创建仍仅使用离线 `fls-goctl backup create`：必须先停止源 HTTP 服务并取得 `instance.lock`，Web 不提供创建或归档下载。认证 `/backups` 页面提供只读归档预览，以及显式确认后恢复到服务器生成的新隔离目录；在线归档和展开载荷各最多64 MiB，仅接受无归档注释、非 ZIP64 的单磁盘 ZIP32，更大备份使用 CLI。`POST /api/v1/backups/preview` 不创建 Job/Operation，不发布运行根、不激活、不执行脚本，响应只有创建时间、格式、schema、载荷字节和条目数，不暴露密钥摘要、内部路径或内容；预览无需原请求身份或幂等键。`POST /api/v1/backups/restore` 则持久记录 `backups.restore` 原 Operation，只无覆盖发布到 `<runtimeRoot>.restores/restore-op_<原操作32位十六进制ID>`，不接受任意路径、不替换当前实例、不自动启动或激活。两入口共享实例级单个活动上传名额，Cookie POST 均要求同源 Origin/CSRF。接口见[备份预览与隔离恢复 OpenAPI](backups-openapi.json)，原请求恢复、暂存清理与维护边界见下文；这些新增能力不表示旧备份接口、作业或逐流程差异已全部补齐。

Web 路由包含 `/setup`、`/login`、`/verify`、`/onboarding`、`/service`、`/tasks`、`/tasks/new`、有效任务 ID 的编辑页及 `/tasks/{id}/config`、`/scripts`、`/runs`、合法 Run ID 的 `/runs/{id}`、`/logs`、`/proxies`、`/notifications`、`/bots`，以及 `/operations` 与有效操作 ID 详情。未知页面、非法任务/Run 页面、资产和 API 不回退为首页。新账户登录后进入可跳过的首次配置步骤；已有账户升级时不被强制进入。桌面侧栏与手机导航抽屉提供任务、脚本、代理、通知与机器人入口。原操作页支持请求/操作 ID 查询，显示原回执、事件与关联作业；未知批量作业可以核对原事务证据，运行中的作业可显式确认取消。运行详情分别读取 Run 和持久绑定的原执行回执，展示完整 Run 快照及原始回执、事件和结果；返回链接只接受严格校验的运行历史筛选参数。离开只停止读取，不取消作业。

首次配置支持在向导内管理通知渠道、测试并确认原成功测试，也可按顺序显式跳过通知与 Bot 两步。Bot 步骤复用 Telegram/QQ/OneBot 管理，选择同主体有效绑定并取得当前修订的成功身份检测后，可显式确认配置，也可跳过；配置/测试本身不自动完成步骤。通知确认只保存证据，不再次发送；独立 `/notifications` 页面中的编辑或测试不会自动完成向导。状态跨重启保存，写操作要求 revision、请求 ID 和幂等键，未知结果只能从 `/api/v1/operations/by-request/{request_id}` 恢复原回执。契约见 [首次配置 OpenAPI 3.1](onboarding-openapi.json)。

原视频收藏能力已于 2026-12-20 移除（`/api/v1/video/*` 与 `/videos` 不再提供）。schema10 的 `video_favorites` 表因迁移历史带校验和而保留，没有任何 API、界面或业务写入；旧备份恢复后其中的历史数据仍留在表中，不可通过产品访问。

任务表单按“基本信息 / 命令与配置 / 定时规则 / 代理与环境变量 / 通知 / 其他设置”分区，顶部提供粘性分区导航（点击滚动到对应分区并高亮当前分区），启用与置顶开关紧跟名称与备注。任务级环境变量在表单内直接编辑：面板只回显键名不回显值，填入新值即覆盖该键，标记删除才移除该键，未改动的键在保存请求中完全不出现，因此无关保存不会清空既有秘密；变量值与其他秘密一样不写入浏览器草稿。代理、通知自定义渠道、合集与功能代理的选择均使用叠加浮窗（点击触发行打开对话框，选择或关闭后返回原位置），不再在卡片中间内联展开列表。通知选择支持默认策略展示、自定义渠道搜索/分页及跨页选择；保存前复读引用和修订，变化须显式刷新确认，停用/认证渠道不可选。预检锁定输入和重复提交，旧会话校验不触发新会话写入。允许的非敏感字段有界保存为按实例/主体隔离的草稿；命令、秘密及通知选择只在内存，刷新后需重新输入或读取原任务。版本冲突要求显式选择服务端版本或保留草稿继续；响应丢失后查询原请求，不自动换键重发。

密码、验证码、挑战和 CSRF 不进入 URL、日志或浏览器持久存储。浏览器只按实例/主体保存有界的原请求 ID、幂等键和状态引用；不能保存引用时不发业务写请求。丢失写响应后保持 `unknown` 并查询原请求，不换键自动重发。401 会清理内存会话并保留合法原查询路径，重新登录后只恢复读取，不重放业务动作。

`GET /healthz` 和 `GET /api/v1/health` 返回公共健康 JSON；业务 API 未认证时返回 JSON 401，认证后未实现的路径返回 JSON 404。`Ctrl+C` 或 SIGTERM 关闭服务并释放实例锁；同一运行目录的第二个进程退出码为 6。

## 合集 API

`GET /api/v1/collections` 支持 `page`、`page_size`、`q`，默认第1页、每页20项；`q` 对名称与备注做区分大小写的字面子串匹配，最多200个 UTF-8 字节。列表按 ID 升序返回，每次读取的总数、元数据与成员数量在同一 SQLite 读事务中；不同页请求之间数据仍可变化。重复/未知查询键、非法分页和编码返回400。

`GET /api/v1/collections/{id}` 返回既有合集元数据和全部成员数量，启用与禁用任务都计入，不支持查询参数；不存在返回404，读取失败返回503而非部分成功。两条接口要求有效 Cookie 或 Bearer 会话，不产生原请求 ID、作业或 Operation；不返回成员命令、环境变量或运行记录。成员任务可用已有任务列表的 `collection_id` 筛选读取。

| 方法/路径 | 输入/行为 |
| --- | --- |
| POST `/api/v1/collections` | name 必填，1..200个 Unicode 码点；remark 最多2000个，省略或 null 为空；生成 ID，revision=1，返回201与原回执 |
| PUT `/api/v1/collections/{id}` | name、remark、revision；替换元数据，省略或 null remark 清空备注，修订号增加1 |
| DELETE `/api/v1/collections/{id}` | revision；原子解除全部成员归属并删合集；保留任务、加密环境及 Run，不停止执行 |
| POST `/api/v1/collections/{id}/members` | revision、1..100个不同 task_ids、精确对应的 task_revisions；未归属任务加入，已有同合集成员 unchanged |
| DELETE `/api/v1/collections/{id}/members` | 同上；只解除本合集归属，未归属任务 unchanged；不删除任务 |

写入禁止查询参数，要求 `X-Request-ID` 与 `Idempotency-Key`；Cookie 写入另需同源 Origin 和 CSRF。接收单个 JSON 对象，最大1 MiB，拒绝重复/未知键、多余值、非法版本或目标集合。全部合集与任务 revision 先核对再写，任一缺失、版本冲突或数据库失败整体回滚。任何其他合集的成员返回409 `collection_conflict`，不会隐式移动或清除。成员回执按 ID 排序，只返回任务 ID、revision、归属与状态以及 applied/skipped，不暴露任务命令或环境。

schema17 为任务插入、删除和真实归属变化增加触发器，更新相关合集 revision 和时间；其他任务 API 同样会使旧合集版本失效。每个实际归属变更使任务 revision 增加1；原操作、任务与合集变更同一事务提交，失败不留下成功回执。归属修改与执行认领协调，提交后异步请求调度重载；回滚、原请求重放和无变化不重载。

上述五种写入支持 `/api/v1/operations/preview`，kind 为 `collections.create/update/delete/members.add/members.remove`；除创建外 targets 只含合集 ID，revisions 只含该合集版本。options 是元数据、task_ids/task_revisions 或删除的空对象，不包含 revision/confirmation_token；versions 必须为空。预览不改变业务数据，只保存绑定意图、主体、实例及120秒期限的确认记录。写入可附 `confirmation_token`；原请求重放只返回原回执，即使合集已删除，历史结果也不改成当前成员数。响应丢失后先查询 `/api/v1/operations/by-request/{request_id}`，不自动换键重发。逐项事务的移动/移出使用下方批量任务接口，不与此处整批原子成员 API 混用；见[合集 OpenAPI 3.1](collections-openapi.json)。

Web `/collections` 可搜索、分页和新建合集；详情可编辑名称/备注、预览删除并查看成员。成员页可选择当前页任务执行启停、置顶、复制、删除或移出；添加任务页选择任务后移动到当前合集，其他合集的成员会显式改变归属。两者使用逐项作业，保留部分成功及原操作回执，完成后显式刷新成员。删除合集只解除归属，成员页的“删除”动作则删除所选任务，两者不可混淆。任务页另有合集筛选和可分页搜索的归属选择器。合集 CRUD 写入前保存原请求引用，未知结果锁定后先查询原请求；版本冲突保留草稿并提供重读版本入口。

## 依赖与运行器 API

认证页面 `/dependencies` 显示任务实际使用的运行器状态、Python 包清单及安装/卸载作业历史。Python、Bash 和 Node.js 检测使用 `FLS_PYTHON/FLS_BASH/FLS_NODE`，其余运行器通过 PATH 查找；每项版本检测最多3秒、最多并发4项。缺失命令才显示安装入口，检测失败显示异常；不支持自动安装的运行器提供官方安装链接。Python 包来自所选解释器的 `pip list --format=json`，stderr 警告不混入 JSON；清单读取最多10秒，失败不会冒充空环境。契约见[依赖与运行器 OpenAPI 3.1](dependencies-openapi.json)。

解释器与依赖工作的落点按运行环境择一：原生模块（`FLS_GO_CHROOT` 生效）走随包 chroot rootfs；Termux 未装模块但已 `install-runtime` proot 容器（`FLS_GO_PROOT_ROOT`，默认 `$HOME/.fls-go/proot`，音量键/一键脚本/container-install.sh 任一路径安装）时，检测、`LookPathIn`、apt 安装与任务脚本执行统一经该 proot 容器（`--root-id --link2symlink`、绑定 `/dev /proc /sys` 与面板数据目录、guest PATH 固定，宿主仅注入 loader/库路径）；两者都不存在则保持宿主行为。模块 chroot 与 proot 容器互斥，同一实例不会同时接线。容器缺席时页面与接口完全等同旧行为，不产生 proot 探测副作用。

| 方法/路径 | 输入与行为 |
| --- | --- |
| GET `/api/v1/runners` | 不接受查询参数；返回可用、缺失或检测异常及自动安装能力 |
| GET `/api/v1/dependencies/packages` | `page/page_size/q`；按包名搜索、分页，默认20项 |
| POST `/api/v1/dependencies/install` | `action=install/uninstall` 与 `name`；安装支持 `requests[socks]>=2,<3`，卸载只接受包名 |
| POST `/api/v1/runners/install` | `name`；使用受支持的 Linux/Termux 包管理器，TypeScript 使用 npm |
| GET `/api/v1/dependencies/jobs/{id}/log?lines=200` | 仅本人安装作业，最多1200行和256 KiB；尚未创建日志时返回空文本 |

两条写接口要求原请求 ID 和幂等键，Cookie 写入另需同源 Origin 与 CSRF；只接受单个严格 JSON 对象，不接受查询参数。返回202只表示原作业已受理。包名按 Python 规范统一大小写和 `-_.`，同一规范化包或运行器存在 `queued/running/unknown` 作业时拒绝重复；同键重放始终返回原 Job，不依赖当前安装清单。安装命令以服务账户权限运行、最长30分钟，不自动提权；配置了自定义运行器命令时不提供对应系统运行器安装。

安装输出最多保留4 MiB并继续排空后续输出；完成必须确认进程树释放、日志同步关闭和真实退出码。非零退出为失败，启动后的取消或超时为 `partial`，因为包状态可能已经改变；启动前取消为 `cancelled`。显式停止复用通用 Job 取消接口和版本检查。作业重启恢复为 `unknown`，不接管旧 PID、不自动安装；原回执、历史和日志仍可读取。检查进程停止及当前环境后，可对原 Operation 使用 `confirm_applied/confirm_not_applied`，绑定当前 Operation version，显式解除未知目标占位。当前进程若仍持有未释放安装句柄，确认和关闭只能通过该原句柄回收，不凭 PID 猜测。

页面轮询只查询原回执和轻量历史；安装终结后重新检测环境，普通包搜索/翻页不重新运行全部版本检测。浏览器只持久保存原请求引用，不保存包名、安装命令或日志。真实浏览器与平台原生验收仍按路线图单列。

## 日志管理 API

认证页面 `/logs` 按当前账户列出可访问的运行和安装日志，支持搜索、尾读、删除及保留策略设置。契约见[日志管理 OpenAPI 3.1](logs-openapi.json)。保留天数默认0（关闭），范围0..3650；清理器在服务启动时执行一轮，之后每小时检查一次。自动清理只删除过期的已结束非迁移日志，保留占位未释放的 Run、`running/unknown` 等未终态 Job，以及旧版迁移日志。删除只解除日志关联，不删除 Run 或 Job 历史。

运行历史与后台作业记录另有一份按天数的自动清理（面板设置页「运行历史与作业清理」，接口 `GET/PUT /api/v1/cleanup` 与 `POST /api/v1/cleanup/run`，契约见[WebDAV 备份与清理 OpenAPI](webdav-cleanup-openapi.json)）。`history_days` 与新增的 `receipt_days` 均为0..3650，默认0关闭对应策略；当两者都为0时手动运行返回400 `cleanup_disabled`。后台每小时检查一次，也可手动执行。历史记录策略只清理超期的终态 Run/Job 及合格的关联日志；`slot_released=0`、`unknown`、未终态及旧版迁移账本中的记录跳过，任务定义不清理。回执策略只逻辑归档超期、最终成功、无别名且没有确认/执行/文件账本引用的 Operation；记录和审计事件永久保留，只减少活动配额，不释放磁盘空间。容量充足时不清理，满载时也不会删除未知或受保护证据。结果同时返回 `runs_deleted/jobs_deleted/logs_deleted/receipts_archived/duration_ms`。

| 方法/路径 | 输入与行为 |
| --- | --- |
| GET `/api/v1/cleanup` | 返回 `history_days/receipt_days/revision/last_result` 与 `capacity.operations/requests/max_operations/max_requests/archived` |
| PUT `/api/v1/cleanup` | 旧客户端只传 `{history_days,revision}` 时保留已有 `receipt_days`；新客户端可同时更新两种策略 |
| POST `/api/v1/cleanup/run` | 任一保留策略启用即可执行；回复包含两个策略各自实际处理数量 |

| 方法/路径 | 输入与行为 |
| --- | --- |
| GET `/api/v1/logs` | `page/page_size/q`；仅返回当前账户所属日志，默认20项；搜索日志 ID、来源、任务名称或作业类型 |
| GET `/api/v1/logs/{id}/tail` | 默认200行，最多1200行及256 KiB；读取前校验日志文件身份 |
| DELETE `/api/v1/logs/{id}` | 提交列表中的文件版本及原请求 ID/幂等键；活动或迁移日志不能删除 |
| GET/PUT `/api/v1/logs/policy` | 读取或按 revision 更新当前账户的自动保留天数；写入返回原操作回执 |

读取响应不缓存。Cookie 写入另需同源 Origin 与 CSRF；响应丢失时查询原请求，不换键重发。版本变化返回409，刷新列表后再显式确认删除。

## 全局环境变量管理

认证页面 `/environment` 管理实例级全局变量。API 契约见[环境变量 OpenAPI 3.1](environment-openapi.json)。`/api/v1/environment` 和旧 `.env` 导入/导出只投影每个键的默认账号（`slot=0`），保留旧单值客户端行为；新的账号列表接口支持同名多值。元数据列表只返回键名、设置状态、revision、更新时间和分组；明文值只能通过下方显式的导出接口按需下载，变量值使用实例密钥加密保存。创建/替换值请求的 `value` 最多16 KiB UTF-8、可为空、不得含 NUL。键名限 ASCII 字母、数字和下划线并以字母或下划线开头，最多200字节；最多保存2000个账号行。

| 方法/路径 | 输入与行为 |
| --- | --- |
| GET `/api/v1/environment` | 仅列出变量元数据；拒绝所有查询参数，响应不缓存 |
| PUT `/api/v1/environment/{key}` | `{value,revision}`；revision=0 创建，正数必须匹配当前 revision 后替换 |
| DELETE `/api/v1/environment/{key}` | `{revision}`；仅匹配当前版本时删除，保留修订代数以阻止删除后同名重建时旧确认误删新值 |

所有写入需要原请求 ID 和幂等键；Cookie 写入另需同源 Origin 与 CSRF。回执摘要绑定写入意图，但回执结果、原请求查询与浏览器持久化仅保留键名/版本或原请求标识，不存变量值。响应丢失后查询原请求，不自动重发；版本过期时刷新并显式重新操作。新建后替换生成新 revision，删除并重建同名键继续使用更高 revision。执行时环境覆盖顺序为操作系统环境、全局变量、任务变量，再由代理注入项覆盖。

旧导入数据使用 `environment/global/<key>` 密文上下文。执行器兼容读取该旧格式，并优先尝试当前 `environment/<key>/value` 上下文；新写入始终使用当前格式，绑定不匹配或认证失败仍拒绝执行。

schema46 新增 `environment_groups`，全局环境变量上限由 200 提高到 2000（任务级 `task_env` 仍为 200）。每个变量可归属一个分组（`group_id`），删除分组只清空引用的 `group_id`，变量本身保留。Web `/environment` 提供分组筛选、分组管理、`.env` 批量导入（跳过/覆盖同名变量、可选目标分组）和导出（含值或仅模板、可选分组），导出文件通过只读接口流式下载，明文不写入 Operation 回执或 `result_json`。

| 方法/路径 | 输入与行为 |
| --- | --- |
| GET `/api/v1/environment` | 返回每个键的 slot 0（旧默认账号），最多 2000 项；返回 ID、键名、revision、更新时间和 `group_id`，不含值 |
| PUT `/api/v1/environment/{key}` | 扁平 `{value,revision}`，可选 `group_id`（null 清除分组），原请求幂等 |
| GET `/api/v1/environment-groups` | 分组列表，按名称排序 |
| POST `/api/v1/environment-groups` | `{name,prefix,remark,revision:0}`，原请求幂等 |
| PUT `/api/v1/environment-groups/{id}` | `{name,prefix,remark,revision}`，revision 过期返回 409 `stale_revision` |
| DELETE `/api/v1/environment-groups/{id}` | `{revision}`，分组删除后变量保留并转为未分组 |
| POST `/api/v1/environment-import/preview` | 只读 `{text}` 或 `{items}` 预览；返回行号、冲突统计和 `preview_hash`，预览不写库 |
| POST `/api/v1/environment-import` | `{text}` 或 `{items}`、`conflict: skip\|overwrite`、可选 `group_id/preview_hash`；逐项回执只含键名、slot、状态和 revision |
| POST `/api/v1/environment-batch` | 按稳定 ID + revision 对最多 2000 个账号行原子改组或删除，不传或重录秘密值 |
| GET `/api/v1/environment-accounts` | 返回所有账号 ID、键名、slot、position、enabled、revision、更新时间和分组，不返回值 |
| POST `/api/v1/environment-accounts` | 新增同名账号 `{key,value,position?,enabled?,group_id?}`；值按账号 ID 绑定加密 |
| PATCH `/api/v1/environment-accounts/{id}` | 以 `revision` 局部更新值、启停、顺序或分组；只改元数据不需要输入原值 |
| POST `/api/v1/environment-export` | `{group_id?,include_values?,accounts?}`；记录绑定导出范围和各行版本，回执不含值 |
| GET `/api/v1/environment-export?group_id=&include_values=&accounts=&scope_hash=` | 默认下载 `.env`；`accounts=true` 下载 JSON。传 `scope_hash` 时先核对记录中的 ID、revision 和选项，过期返回409；模板输出空值 |

`.env` 文本支持 `KEY=VALUE` 与 `export KEY=VALUE`、单引号原样值、双引号 `\n`/`\t`/`\r`/`\"`/`\\` 转义与多行引号值、`#` 整行注释及空白后 `#` 行尾注释；`@` 与换行按原字符保留。解析错误带行号。导入与单键写入都使用实例密钥加密，执行器读取的仍是 `environment/<key>/value` 密文上下文。契约见[环境变量 OpenAPI](environment-openapi.json)。

## 在线脚本 API

认证后的 `/online-scripts` 提供内置默认源目录分页、ID/名称/分类搜索和任务模板摘要；只公开模板变量键，不返回变量默认值。脚本条目始终带 `category`（源没给则为空字符串）和该脚本元数据/任务模板的独立 `version`；`source.version` 是整个源目录版本，只用于 raw/repo 安装。任务模板导入必须回传所选脚本自身的 `version`，后端在事务中重核脚本元数据与任务定义摘要，避免合法目录全局版本被误用为单脚本版本。`GET /api/v1/online-scripts` 另返回当前搜索词下的 `categories` 分类汇总（`name` 为空即未分类，按名称排序且未分类在最后，计数不随已选分类变化），页面在搜索框旁提供「全部/各分类/未分类」筛选按钮；分类筛选是大小写不敏感的精确匹配，不做前缀匹配，`category=未分类` 或 `none` 命中源里没给分类的脚本。分类是可选展示元数据：源里缺失、超长（>40 字符）或含控制字符时按空分类处理，不会让整个目录刷新失败，也不会拒绝保存。页面另显示按类型分页的刷新/安装 Job 历史，及浏览器已保存的刷新、导入、安装原请求引用。选择引用只查询主体隔离的原 Operation/Job；未知状态不会重发。Job 历史由 `/api/v1/jobs?kind=...` 提供，仍按主体隔离，不发起操作；导入任务通过本地原请求记录查回其 Operation。刷新通过 `POST /api/v1/online-scripts/refresh` 建立异步 Job，失败时保留上一个有效目录；安装前页面明确展示源提供的安装命令并要求确认。目录版本绑定导入和安装快照，版本变化须刷新后重新选择。接口契约见[在线脚本 OpenAPI 3.1](online-scripts-openapi.json)。

| 方法/路径 | 输入与行为 |
| --- | --- |
| GET `/api/v1/online-scripts` | `page/page_size/q/category`；按 ID/名称/分类搜索当前目录，返回内置源版本、模板摘要与分类汇总 |
| GET/PUT `/api/v1/online-scripts/source` | 查询或切换已保存源；PUT 带原请求身份，保存后自动提交且仅提交一次 `scripts.online_refresh` 作业，202 的 `data.submission` 可按同一回执查询 |
| POST `/api/v1/online-scripts/refresh` | 空 JSON、原请求身份；202 表示刷新 Job 已受理，不代表目录已发布 |
| POST `/api/v1/online-scripts/tasks/import` | `script_id/expected_version/task_indexes/enabled`；`expected_version` 是目录条目自身的 64 位版本摘要，选取1..100个唯一的一基模板序号 |
| POST `/api/v1/online-scripts/install` | `script_id/catalog_version`；202 表示安装 Job 已受理 |
| GET `/api/v1/online-scripts/installs/{job_id}/log?lines=200` | 仅本人安装 Job；默认200行、最多1200行及256 KiB |

安装只在 `scripts/` 下创建目标，不覆盖已有文件；raw 下载最多32 MiB并原子无覆盖发布。仓库由 Git 克隆到隐藏暂存目录，克隆及可选安装命令成功后再原子无覆盖发布目录。源条目含安装命令时，只有用户确认后才通过平台 shell 执行，运行权限与服务进程相同；安装作业最长30分钟。使用通用 `POST /api/v1/jobs/{id}/cancel` 和当前 Job `version` 请求停止，202/取消回执只表示停止请求被接受，不保证进程已退出。停止发生在 raw 脚本发布或命令运行后可能留下已下载文件/部分副作用；仓库的中断或失败会保留私有暂存证据，不发布不完整目标。Job 会按实际副作用返回 `partial`，不会自动回滚外部命令效果。

raw 下载先写入 `.online-install-<job-id>.part` 保留暂存路径，完整下载、大小检查和文件同步后才无覆盖发布；脚本文件 API 会隐藏并拒绝访问这类暂存路径。正常返回时会移除暂存文件；进程突然退出或清理失败留下的文件保留为 unknown 作业证据，不会作为脚本展示或自动安装。

安装日志只归属作业提交主体，进程输出限制为约256 KiB；终态和重启后的 `unknown` 均可读取已登记日志。启动恢复不会重新下载、克隆或执行命令；刷新页面或重启后从原请求回执找回 Job，再读取该日志并人工检查目标。不存在安装日志不代表安装未发生，也不能据此自动换请求重试。真实浏览器联验和平台原生验收仍另列待验收。

## 订阅管理 API

schema45 新增 `subscriptions` 与 `subscription_tasks`（schema47 追加 `dependence` 列），支持定时（cron）或手动把 Git 仓库拉取到 `scripts/` 下的目标目录，按扩展名、白名单/黑名单筛选脚本，并依据仓库里的任务声明或目录扫描自动新增、更新和删除任务。转换结果记在托管任务表中，删除订阅只解除托管关系，已创建的任务保留（回执 `tasks_retained:true`）。同步是 `subscriptions.sync` 异步 Job：`cron` 到点或手动触发后提交作业，同一订阅同时只允许一个排队/运行中的同步；运行中的任务不会被自动删除，计入 `busy_skipped`。`auto_add`/`auto_remove` 分别控制是否新增和删除已消失任务，`enabled` 控制定时是否生效，`task_enabled` 控制新建任务默认启用状态。Web `/subscriptions` 提供分页列表、新建/编辑（按 revision 冲突检测）、立即同步、托管任务列表与删除确认。

| 方法/路径 | 输入与行为 |
| --- | --- |
| GET `/api/v1/subscriptions?page=&page_size=` | 分页列表（`page`≥1，`page_size` 1..100），返回 `items/page/page_size/total` |
| POST `/api/v1/subscriptions` | 扁平订阅输入，原请求幂等；201 回执 Result 含 `subscription` |
| GET `/api/v1/subscriptions/{id}` | 单个订阅详情，拒绝查询参数 |
| PUT `/api/v1/subscriptions/{id}` | 扁平订阅输入 + `revision`；revision 过期返回 409 `stale_revision` |
| DELETE `/api/v1/subscriptions/{id}` | 请求体 `{revision}`；回执 Result 为 `{id,deleted,tasks_retained}`，任务保留 |
| GET `/api/v1/subscriptions/{id}/tasks` | 托管任务列表 `{items,total}` |
| GET `/api/v1/subscriptions/{id}/history?page=&page_size=` | 当前用户的手动记录与该订阅的 scheduler 记录；倒序分页。手动条目附原请求 ID/Operation/version，定时条目不暴露请求映射 |
| POST `/api/v1/subscriptions/{id}/sync` | 空 JSON、原请求幂等；202 回执 data 为 `{operation,job}`，同一订阅正在同步返回 409 |
| GET `/api/v1/subscriptions/{id}/manifests` | 只读解析仓库根和 `scripts/` 下受支持的 Python/npm 依赖清单，返回摘要、目标环境、问题和上次安装状态 |
| POST `/api/v1/subscriptions/{id}/manifests/install` | `{path,digest,environment,confirmed:true}`；清单/运行环境变化或已安装返回 409；202 表示安装作业已受理 |

所有写请求要求 Bearer 或 Cookie+CSRF 会话，回显 `X-Request-ID`；GET 响应带 `Cache-Control: no-store`。目标目录在面板脚本根下按 `files.ValidPath` 规范化，不覆盖同一目录已被其他订阅占用的情况（409 `target_exists`）。接口契约见[订阅管理 OpenAPI 3.1](subscriptions-openapi.json)。

### 青龙仓库兼容

订阅按青龙（`ql repo`）的使用习惯读取仓库，任务来源按优先级依次尝试：

1. **`tasks.json`**：在仓库根、`scripts/` 或 `scripts/<子目录>/` 下查找，接受数组本体或 `tasks`/`task_cron`/`taskCron`/`items` 键；每项读 `name`、`command`（或 `script`）、`cron`（或 `schedule`）、`remark`、`config_path`、`enabled`，`task_cron` 写成单个字符串或「名字→定时」映射也可解析。
2. **青龙声明**：没有 `tasks.json` 时读取仓库自带的任务声明——`sample_task.py`/`sample.js` 之类的并列数组 `task_name`/`taskname`、`task_cron`/`taskcron`、`task_command`、`task_category`（Python 赋值或 JS `const` 均可，按下标对齐），以及每个脚本头部注释里的 `name:`/`cron:`（含 `任务名称:`/`定时规则:`，注释块结束即停止查找，代码里出现的 `cron:` 不会被当成声明）。声明文件本身以及它指向的脚本不会再额外生成一条扫描任务。
3. **目录扫描**：以上都没有命中时按文件后缀收集脚本，任务名取文件名，命令为 `task <目标目录>/<相对路径>`。

`dependence`（对应 `ql repo` 的第 4 个参数）是正则：命中的文件照常随仓库复制进目标目录，但永不生成任务，同步结果里以 `dependence` 计数并写进 `last_message`。白名单/黑名单/依赖三个正则会同时比对任务名、完整命令，以及脚本在仓库内的相对路径和文件名，因此青龙的关键词写法（`a|b`）和锚定到路径的写法（`^(GLaDOS/GLaDOS|V2EX/V2EX)\.py$`、`^notify\.py$`）都能直接沿用。

同步历史提供分页的阶段、发现数量、最终 `SyncResult`、失败原因、过滤项、依赖文件及运行中任务占用跳过明细。本人手动同步显示原请求 ID、Operation、version 并可按版本取消；scheduler 触发项只读投影结果，不显示或授权别人的请求映射。

依赖清单只识别 `requirements.txt`、`package.json` 及 `scripts/` 下同名文件。Python 安装通过现有运行环境服务；npm 只装 `dependencies`、禁用 lifecycle scripts、不读取仓库锁文件/配置、不覆盖无面板所有权标记的 `node_modules`。安装前复核清单 digest 与运行环境；同步和安装互斥，已安装同内容不会重复安装，清单变化后需重新查看并确认。Python 包可能包含构建钩子，不能当作沙箱运行；部署前应审查包名/版本和来源。

定时规则会做归一化后再交给面板调度器：`?` 视为 `*`，Quartz 的第 7 段年份（`*`）会被丢弃，来自仓库表达式的数字星期按青龙/Quartz 的「0 与 7 都是周日」重映射到面板沿用旧版的「Monday=0」约定（`0 0 8 * * 1` 落到周一，`1-5` 落到周一至五，名字写法与范围步长同样处理）；无法安全重写的写法原样保留，仍不合法时任务照旧创建为手动触发并在同步结果里给出告警。日期和星期同时限定时按面板语义取交集，并在同步结果中提示该差异。**注意**：订阅自身的拉库定时只做 `?` 与年份处理，数字星期仍按面板语义（`1` 为周二）解释，避免已保存的订阅被悄悄挪时间。青龙「靠脚本调面板 API 建任务」的仓库不在此机制内，这类仓库需要自带 `tasks.json` 或写头部注释。

以下青龙特性没有对应面板概念，不参与转换：定时类型为「间隔」的声明（面板只有 cron，需要写成 cron 表达式）、`task_private`/多用户白名单（面板是单账户）、以及脚本自带的 `task_env` 变量列表（面板的环境变量在全局/任务级管理里维护，订阅不会覆盖任务上的环境变量）。要按仓库同步环境变量时，请改用面板的导入功能。

## 脚本文件 API

任务配置引用显式变更的 API、Web 选择/确认/恢复流程及账本生命周期专项已实现：`POST /api/v1/tasks/file-references` 只更新明确选择的结构化 `config_path`，绑定成功的 rename Operation、引用版本和任务 revision，并在同一事务中整体回滚；不改写任意 Shell command。剩余真实浏览器和平台原生核验单列待验收。

以下 GET 只读取当前独立运行根的 `scripts/`，要求有效 Cookie 或 Bearer 会话；不创建 Operation、作业或 Run，不执行脚本或重载调度。文本创建、空目录创建、既有文本更新、任务配置原绑定写入和文件树变更见下方 POST/PUT。`/scripts` 支持真实分页、面包屑、文件名搜索、新建文本和空目录、单文件/归档导入、仓库拉取、选中文件调试、只读/编辑详情、文件/目录变更预览与确认及按已读版本下载；任务列表和编辑页可进入 `/tasks/{id}/config`。D03.3 通用导入、D03.4 仓库拉取与 D03.5 调试均已开放。脚本文件契约见[脚本文件 OpenAPI 3.1](scripts-openapi.json)，调试运行契约见[执行 OpenAPI 3.1](runs-openapi.json)。

### 脚本调试

在 `/scripts` 选中文件后可启动一次调试 Run。`POST /api/v1/scripts/debug-runs` 只接收相对 `path`，复用常规 Runner、全局执行容量与全局超时设置；不创建临时任务，不绑定 task_id，也不应用任务级重试、延迟、代理或通知。运行记录以 `source=debug` 进入历史，保留相对命令/文件名快照，不增加任何任务的运行计数。文件树变更预览会检查未释放 Run 的命令快照，因此排队或运行中的脚本不能被重命名/删除。

| 方法/路径 | 输入与行为 |
| --- | --- |
| POST `/api/v1/scripts/debug-runs` | `{"path":"jobs/example.sh"}`；需原请求身份；202 只表示 Run 已认领，可排队或启动中 |
| GET `/api/v1/scripts/debug-runs/{id}/log?lines=400` | 仅本人 debug Run；最多1200行、256 KiB，默认400行；固定脚本根前缀以 `<scripts>` 替代 |
| POST `/api/v1/scripts/debug-runs/{id}/stop` | `{}`；先持久化停止意图，再由本进程持有的 Runner 句柄停止 |

界面每2秒刷新未释放 Run 和日志尾；会话、实例或脚本选择改变时取消旧读取。写请求前只把 request_id/idempotency_key 等原请求标识保存在当前实例/主体的浏览器存储，不保存脚本路径或令牌；响应丢失后必须查询原请求，不能创建新键重跑。恢复时根据原 `scripts.debug` Operation 找回对应 Run；已完成的 Run 会结清原请求状态，避免重挂载后永久锁住调试入口。停止回执仍是 `tasks.stop`，但 Run 的原 Operation 始终是 `scripts.debug`。日志尾 GET 不创建回执、不改变 Run，也不接受未知、重复、非法查询参数或裸 `?`。

`POST /api/v1/scripts/repo-pull` 接受 `repository_url/path`，可选 `ref/proxy_id`，创建 `scripts.repo_pull` 异步作业。地址只允许不带凭证、查询或片段的 HTTP(S) URL；完整地址仅驻留内存，不写入请求账本、Job 输入、结果或响应。目标父目录必须存在，目标必须不存在；仓库最多10000个普通文件、512 MiB，拒绝链接和特殊文件，并通过隐藏的 `.fls-repo-*` 暂存目录无覆盖发布。仓库暂存目录是内部保留路径，按大小写不敏感规则拒绝用户路径并从目录列表隐藏。代理按提交时修订绑定。界面可查看阶段进度、显式取消及对 unknown 原作业执行 verify；重启后不自动重新拉取，过程释放、暂存清理或发布证据不足时保留 unknown。真实浏览器和平台原生验收另列待验收。

界面文本修改先绑定原文件版本和新文本 SHA256 摘要预览，再显式确认；配置修改绑定读取所得 task_revision，不自行传路径。请求标识必须先存入当前实例/主体的浏览器记录，存储失败不发送；脚本和配置文本仅留在内存，切换页面/会话/实例会清除。200 failed 不当成功，202 或清理未决保持新写入锁；刷新/重挂载后仅查询原请求或显式 verify 指定原 Operation，不能换键重写。原回执 GET 不提供清理状态，丢响应的终态原请求仍须显式核对。文件/任务绑定冲突保留内存草稿，显式重读后可采用新版本继续预览，也可确认替换草稿。成功或核对后必须重读文件才能继续编辑，保存不等于执行任务或重载调度。离开不能证明服务器已停止写入。

| 方法/路径 | 输入与行为 |
| --- | --- |
| GET `/api/v1/scripts/tree` | `path` 默认空即根目录，`q` 为文件名的大小写不敏感字面子串；默认第1页、每页20项，最多100项；返回面包屑、目录版本与真实总数 |
| GET `/api/v1/scripts/file` | 必填相对 `path`；返回文件元数据、内容版本、editable/content、references/reference_scope |
| GET `/api/v1/scripts/change-preview` | 必填 `action=rename/delete` 与 `path`；rename 必填 `destination`，delete 禁止该字段；仅观察目标全树、任务引用和未释放 Run，不执行变更或提供确认令牌 |
| POST `/api/v1/scripts/change` | 需原请求/幂等身份、变更预览版本、人工检查标记和确认令牌；执行文件/目录重命名或删除。引用路径拒绝自动改写，未知结果只查询原请求并显式 verify |
| POST `/api/v1/scripts/file` | 必填 `path/content`，可选 `confirmation_token`；在已有父目录创建文本，绝不覆盖已存在目标，返回原创建回执 |
| POST `/api/v1/scripts/directory` | 必填 `path`，可选 `confirmation_token`；在已有父目录创建一个空目录，绝不覆盖已存在目标，返回原创建回执 |
| GET `/api/v1/scripts/file/download` | 必填 `path` 和读取所得 `expected_version`；先校验快照，再返回 attachment/octet-stream，支持原生 Range 与条件请求 |
| GET `/api/v1/tasks/{id}/config-file` | 不接受查询参数，使用任务存储的 config_path；附带 task_id/task_revision；未设置配置路径返回404 config_file_not_set |

路径最多1000个 UTF-8 字节，拒绝绝对路径、父级/点路径、控制字符、反斜线、平台保留名及尾随空格/点。任一路径分量为 `.fls-write` 或以 `.fls-repo-` 开头（均大小写不敏感）时均为内部保留名称，不可读取或列出，目录列表隐藏这些内部名称。不跟随符号链接，不读取特殊文件或多硬链接；目录可列出链接/特殊项但不能读取。目录最多10000个可见项，扫描也有上限，超限拒绝而非截断；目录优先、名称稳定排序，`q` 最多200个 UTF-8 字节。未知/重复查询键、非法编码或分页、裸 `?` 返回400。目录版本覆盖全部可见项观察到的元数据，不随分页/筛选变化，也不覆盖每个子文件的实际内容。

文件检查和下载最大512 MiB，文本内容最大2 MiB；合法 UTF-8 且无禁用控制字符才返回 `editable:true` 和字符串 `content`，空文件内容为空字符串。二进制或大文件返回 `editable:false/content:null`，可按版本下载。版本绑定实际内容摘要与元数据；读取观察到文件或路径身份变化返回409 `stale_file`，过期版本不返回替代字节。下载先复制到运行根私有 `.file-read/` 独占快照，再验证版本，传输不重新打开同名脚本。关闭、取消或失败删除本请求快照；启动在持实例锁、监听前只清理合法命名的私有中断快照。GET 不写原脚本或数据库。

4个共享读取占位覆盖目录、文件检查及正在传输的下载，容量不足返回429 `read_capacity`，`Retry-After: 5`；超限返回413 `read_too_large`，不安全路径返回403 `unsafe_path`，不存在返回404，读取不可用返回503。响应使用 `Cache-Control: no-store`，不泄露绝对路径或原始文件错误；下载的304/412/416遵循原生 HTTP 条件/范围语义，不是 JSON 成功响应。数据库引用查询失败不返回部分成功。

`GET /api/v1/scripts/change-preview` 是 D03.2 的只读重命名/删除预检；页面随后通过 Operations preview 取得短期确认令牌，确认后调用 `POST /api/v1/scripts/change`。目标不能是根目录；rename 源/目标不能相等或互相包含，目标必须不存在、父目录须已存在。检查整个文件/目录树，最多10000项（含目标及空内部暂存目录），常规文件总字节最多512 MiB；摘要包含内容、元数据及身份，不返回正文或私有身份。非空 `.fls-write` 保留原证据并返回429 `read_capacity`，链接及特殊项拒绝；不把暂存或第一页文件当成完整目录。公开目录数量不含内部暂存目录。执行阶段重新核对摘要、目标和任务/Run 引用；引用路径保护不自动改写，未知结果通过原请求和显式 verify 恢复。

引用检查在单个独立读事务扫描最多10000任务、最多200受影响引用及200未释放 Run；超限返回503 `maintenance_required`，不截断成可用预览。`scope=config_path_and_literal_task_lines` 只确认配置路径的精确/子路径关系和既有执行解析器识别的字面 `task` 路径；可映射当前运行根内的字面绝对路径，不跟随别名、不展开 Shell 变量。其他 Shell 行和非法 `task` 行计入 `opaque_tasks`，文本匹配仅作 `manual` 提示，不证明其余命令没有引用。`active_runs` 保留相关或不透明的原 Run 快照，包括任务命令后来变化和无任务的 debug；不停止或重跑执行。`version` 绑定本次文件、目标父目录和任务/Run 观察，不是未来写入授权或跨系统原子快照。原 `GET /scripts/file` 的精确 `config_path` 计数协议不变。创建、更新、目录创建和变更的持久路径占用已按父子关系互斥；目录创建和文件树变更已有 API、预览确认、Web 原请求恢复入口及当前定向验证。变更执行会重新核对快照和引用；任务配置引用显式变更后端已绑定成功 rename Operation、引用版本与任务 revision，只更新显式选择的 `config_path`，不自动改写命令。完整生命周期/中断专项、引用变更 Web 流程及真实验收仍待完成。

`POST /api/v1/scripts/file` 创建文本，必填 `path/content`，可选 `confirmation_token`；父目录必须已存在，新文件使用私有权限0600。在目录页面展开“新建文本文件”，输入文件名和文本，先预览完整路径、UTF-8 字节数与摘要，再确认创建；成功后进入新文件详情。空文本有效。预览使用 `kind:scripts.create/options:{path,content_sha256,size}`，不传目标、修订、版本或正文，不检查当前文件；提供的确认令牌绑定精确路径、摘要及字节数，不能换文本后使用。

schema31 的 `script_creates` 账本与原 `scripts.create` 回执在首次 SQL 事务中认领，共用更新/配置写入的4个路径占用；暂存和发布在事务外。Linux/Android 使用无覆盖原子移动；现有文件、目录、链接或特殊目标均不替换，不自动创建父目录。200 返回已知终态，包括 `failed/target_exists`、`parent_not_found`；成功结果只有原 `path/kind/outcome/version`，不含正文或暂存身份。202 `ok:false/error.code=file_create_unknown` 不是成功，应查询原请求，不能重发；同键重放不重建后来删除的文件。

schema32 的 `script_directories` 账本与原 `scripts.directory.create` 回执同事务认领，共享4个分层互斥路径槽；路径父目录必须存在，只创建单层空目录，Linux/Android 使用无覆盖原子移动。200 返回已知终态，包括 `failed/target_exists`、`parent_not_found`；原结果只有 `path/kind/outcome`。202 `ok:false/error.code=directory_create_unknown` 不是创建成功，应查询原请求并显式 verify；启动与核验只检查目录身份，不发布暂存内容。`/scripts` 已提供预览、确认创建和跨重挂载查询/核对原请求的入口；路径和确认令牌不持久化。

启动恢复及显式 `action:verify` 只核对原账本证据，绝不发布暂存文件。完整、归属匹配的暂存仍在且目标缺失时证明未发布；目标身份、内容与原记录匹配时证明已发布；发布证据缺失或被替换时保持 unknown。原终态与账本终态同事务提交后才能清理；只能删除已证明归属的暂存，失败/未知或清理未决继续占用路径。创建审计未决的结果代码是 `file_create_unknown`；审计本身未提交的202响应仍使用 `file_update_unknown`，查询的是该审计原请求。文本创建/变更复用文件编辑器的原请求列表，未知创建跨页面/重挂载阻止新文件创建和更新；目录创建在脚本页面独立显示其原请求及核验结果。两者都不持久化路径或预览令牌，文本正文也只留在内存。

`PUT /api/v1/scripts/file` 只更新既有合法文本，必填 `path/content/expected_version`，可选 `confirmation_token`。POST/PUT 均不接受任何查询参数或裸 `?`；JSON 字段名精确匹配，拒绝未知/重复字段、null、多余值及无效 UTF-8。解码后的文本最多2097152字节，允许空字符串和 Tab/CR/LF，JSON 请求体最多12591104字节以覆盖最坏转义。带必填的32位小写十六进制 `X-Request-ID/Idempotency-Key`；Cookie 写入还需同源 Origin/CSRF，Bearer 不回退 Cookie。

已知终态返回200及原 `data` 回执，`ok:true` 仅表示取得终态，须检查 `data.state`；旧版本或不可读文件会形成 `failed` 原回执，不重新发布。`cleanup_pending:true` 表示清理/占用释放尚未确认，不把已提交成功改成失败。未决请求返回202、`ok:false/error.code=file_update_unknown` 及原回执。同键及同键别名只返回历史结果，不读取、重写或清理当前文件；换内容/版本返回409幂等冲突。响应丢失后只 GET `/api/v1/operations/by-request/{request_id}` 或 `/api/v1/operations/{id}`，这些读取不会触发恢复，不自动换键重写。

可先 POST `/api/v1/operations/preview`，使用 `kind:scripts.update`、`versions:{file:expected_version}`、`options:{path,content_sha256}`；不传新文本、目标或修订。预览只绑定完整路径和摘要，不检查当前文件，返回 `items:[]/effects.evidence_checked:false`；确认令牌绑定实例、主体和精确意图，有效120秒。PUT 最终仍核对文件证据，超200字节路径不截断到 ResourceID。

需要显式核对时 POST `/api/v1/operations/{原ID}/reconcile`，输入最新原回执 `expected_version` 与 `action:verify`，另带新的请求ID/幂等键。返回独立审计回执，`data.result.operation` 是原回执快照，`data.result.cleanup_pending` 是原清理状态；审计失败 `file_update_unknown` 不代表原文件发布成功。审计同键重放返回其历史结果，不重新核对；再次显式核对需最新原版本和新审计键，不能改用新写入键绕过未知。

生产 Writer 与 schema18 文件意图、schema19 任务原绑定先持久认领原请求、随机临时名和路径占用，再准备/原子发布，保留原权限；文件 IO 不在 SQLite 事务中。启动在实例锁内、运行器/HTTP监听之前核对发布证据，或由显式核对只处理当前主体持久拥有的原请求；不重发或回滚。结果先持久提交，再清理，终态历史不改写；最多4个活动/未决占用阻止新键覆盖。没有完整 Record 的请求没有发布资格，终结为未发布但保留不能证明归属的暂存文件和占用，需维护，不按临时名删除任意文件。旧发行包以其实际能力为准。

Linux/Android 保留原有文件交换协议：暂存目录归当前用户所有且权限受限，写入不覆盖任何已有目标。恢复只在“原目标+新暂存+无备份”或“新目标+无暂存+原备份”这类完整身份与版本证据下判定未发布或已发布，其余保持 unknown；终态持久后才能按已验证文件句柄清理。不宣称目录 fsync 或物理断电恢复已验。

`references.config_tasks` 是全部任务中精确匹配 `config_path` 的引用总数，`reference_scope` 固定为 `config_path`；不解析任意 Shell 命令，不作为重命名安全证明。任务配置接口在文件读取前后核对任务 revision/config_path，观察到变化返回409 `stale_revision`；不持数据库事务等待文件 IO。文件、引用数和任务读取仍是不同快照，外部原地写入也不是跨进程原子事务。

`PUT /api/v1/tasks/{id}/config-file` 必填 `content/expected_version/task_revision`，可选 `confirmation_token`，不接受 `path` 或查询参数。采用脚本 PUT 相同文本/JSON限制、请求身份和Cookie/CSRF/Bearer规则。首次在纯 SQL 事务核对存储的修订/配置路径，认领原请求和共享路径占用，并在 schema19 永久保存原绑定；之后在任务变更/进程启动的共享协调锁内执行 Writer，但文件 I/O 不持 SQL 事务。不递增任务修订、不取消 Run、不执行任务或重载调度。任务修订过期返回409 `stale_revision`，未设置路径404 `config_file_not_set`；文件版本过期仍形成200 failed原回执。

配置写入原回执类型是 `tasks.config.update`，结果在原文件字段之外含 `task_id/task_revision`；都是原绑定，不是当前任务。绑定不随暂存证据清理，不因任务改绑/删除而失效。同键及别名只使用已保存原路径和回执，不读当前任务/文件；改变任务ID、修订或内容返回幂等冲突。与普通脚本 PUT 共用4个活动/未决路径占用，不能换入口或新键覆盖未知。200/202与cleanup_pending同脚本PUT；原核对在任务删除后仍可验证保存的文件证据，不需要复活任务。协调器不可用返回409 `unsupported_operation`。

配置摘要预览使用 `kind:tasks.config.update`、`targets:[task_id]`、`revisions:{task_id:task_revision}`、`versions:{file:expected_version}`、`options:{content_sha256}`；不传路径/新文本。仅在SQL读取当前任务绑定，确认令牌同时绑定该原路径；仍返回 `items:[]/evidence_checked:false`，不是文件证据验证。预览后任务改绑必须用最新任务重新预览；丢失写入响应只能查原请求，不能按新绑定自动重写。

## 代理管理与任务代理

| 方法/路径 | 请求与行为 |
| --- | --- |
| GET `/api/v1/proxies` | `page/page_size/q` 分页及名称/主机字面搜索；默认每页20项，最多100项 |
| GET `/api/v1/proxies/{id}` | 返回非秘密配置、`password_set/revision/task_count`；不接受查询参数 |
| POST `/api/v1/proxies` | 创建配置；返回201及原 Operation |
| PUT `/api/v1/proxies/{id}` | 全量配置及正整数 `revision`；不匹配返回409 `stale_revision` |
| DELETE `/api/v1/proxies/{id}` | JSON `revision`；仍有任务绑定返回409 `proxy_referenced` |

配置字段为 `name/type/host/port/username/url/enabled/password_mode`；类型接受 `http/https/socks4/socks5/socks5h/github`。普通代理要求主机及1至65535的端口，`url` 留空；GitHub 类型要求无凭据、查询串和片段的 HTTP(S) 转发前缀，主机/用户名留空、端口为 null，不接受密码替换。代理最多4096项。

`password_mode` 默认为 `keep`，保留原密文且不得带 `password`；`clear` 清除密码且不得带 `password`；`replace` 须提供非空 `password`，使用实例密钥绑定当前代理重新加密。密码不进入查询、响应、回执、浏览器存储或服务诊断日志。写入要求有效 `X-Request-ID/Idempotency-Key`；Cookie 写入还要求同源 Origin 和 CSRF。变更及原回执同事务提交，失败回滚；同键重放原结果，不根据当前配置重建旧回执。任务数量是读取或原结果时的快照，不是永久实时计数。

Web `/proxies` 提供分页搜索、创建/编辑/删除和原请求回查，任务表单支持在浮窗内分页搜索选择、停用项禁止新选择和清除代理；选择不持久化为草稿。写入前先保存原请求标识，存储失败不发送动作；未知状态跨页面保持锁定，重读列表不代替查询原回执。真实浏览器验收仍待完成。

绑定代理的任务在认领事务中捕获配置；普通代理覆盖 `HTTP_PROXY/HTTPS_PROXY/ALL_PROXY/http_proxy/https_proxy/all_proxy` 并清空 `NO_PROXY/no_proxy`，凭据按标准 URL 编码，排队及重试使用原环境快照。停用代理返回409 `proxy_disabled`，不回退直连。外部脚本需支持相应环境变量和协议，面板不拦截忽略变量的网络程序；脚本主动输出环境时仍可能将秘密写进自身日志。

GitHub 类型只追加 Git 的 `url.<prefix>/https://github.com/.insteadOf=https://github.com/` 环境配置，保留原 `GIT_CONFIG_COUNT/KEY/VALUE`，原数量须为0至100；不修改任意 Shell 文本，不代理普通 curl/Python HTTP 请求。更具体的既有规则仍遵循 Git 自身的优先级。任务通知的实现与验收边界见普通通知章节。

### 代理诊断

| 接口 | 行为 |
| --- | --- |
| POST `/api/v1/proxies/{id}/checks` | 正整数 `revision`、`mode` 与 `targets`；保存配置诊断，返回202及 `operation/job` |
| POST `/api/v1/proxy-checks` | `configuration` 使用代理配置字段；`mode/targets/base_proxy_id/revision` 指定草稿检测和可选原密码来源，返回202 |
| GET `/api/v1/proxy-checks` | `page/page_size` 分页，仅当前主体；返回作业和非秘密配置快照 |
| GET `/api/v1/proxy-checks/{id}` | 按 Job ID 读取原诊断；结果与进度来自同一作业，不返回私有输入或密文 |
| POST `/api/v1/proxy-checks/{id}/retry` | 原作业 `expected_version` 和保存代理当前 `proxy_revision`；草稿 revision 为0，新建诊断且保留原证据 |
| POST `/api/v1/jobs/{id}/cancel` | 复用已有取消及版本确认，不把取消请求当成进程已退出 |

`mode` 为 `test`（默认）或 `quality`，每目标分别1或3次。最多3个不同的 HTTP(S) URL，不接受凭据、查询串、片段、非法端口或控制字符；空 targets 使用内置目标。GitHub 前缀仅接受 GitHub/raw/objects 主机，`.git` 目标必须为无显式端口的 `https://github.com/...`，以保证 Git rewrite 不绕过前缀。Git 诊断关闭继承的配置、认证 helper 和交互，不克隆仓库；普通 HTTP 诊断不跟随重定向，返回3xx不算成功。

HTTP/HTTPS/SOCKS4/5/5h 与 GitHub 资源检测需要 PATH 中可执行的 curl，GitHub `.git` 检测另需 Git；客户端缺失返回 `client_unavailable`，不回退直连。每次10秒超时，HTTP 最多64 KiB采样；质量模式是多次有界采样，不是完整测速或无限下载，`sample_limit` 不算完整成功。HTTP/HTTPS 使用仅发往代理的 Basic 认证头；SOCKS4 协议本身不校验密码，SOCKS5 使用用户名/密码，curl 不支持的含冒号 SOCKS 用户名返回 `credentials_unsupported`。HTTPS 代理验证证书，可用运行环境 `CURL_CA_BUNDLE` 或 `SSL_CERT_FILE` 指定可信 CA，不关闭校验。密码仅通过 stdin 配置传给客户端，不在 argv、响应或日志中出现。

保存代理在作业提交事务捕获非秘密快照，执行前核对原修订和快照后才读取密码；变化、删除或停用不检测其他版本。草稿 `base_proxy_id` 留空时 revision 必须为0；指定原代理时必须匹配正整数 revision，`keep` 才继承其密码。草稿密码以实例密钥绑定 `proxy_checks/Job ID/password` 加密，重试解密后重新绑定新 Job ID。唯一诊断状态来自 `jobs`，不另更新已有 `proxy_checks` 表。重启未完成诊断标记 unknown，不重跑、不接管旧 PID；显式重试绑定原作业版本，并在保存代理重试前明确确认当前修订。

Web `/proxies` 提供保存/草稿检测、模式及目标、结果列表/详情、原回执取消和显式重试。浏览器只持久化请求标识，不缓存密码；写入未知时跨重挂载保持诊断提交锁定，先查询原请求，不自动换键。已有明确 Job ID 的 unknown 可通过版本绑定的显式重试新建诊断，不改写原结果。真实浏览器窄屏及平台原生验收仍待完成。

## 普通通知 API

Web `/notifications` 提供13种普通渠道及 `bot` 通知目标管理、默认策略、测试投递及记录/详情；schema23 接通任务终态通知、业务历史和显式重试，schema24 接通认证页面打开和登录失败阈值系统事件，schema25 接通通知向导的成功测试确认，schema29 接通三适配器通知目标。三适配器基础接入及目标操作见下文，schema30 接通 Bot 向导成功确认，发行包及既有预览以各自版本为准。所有业务 API 要求认证，写入沿用 `X-Request-ID/Idempotency-Key` 及 Cookie 会话的 CSRF/Origin 校验；未知请求查询原回执，不自动换键。

| 接口 | 行为 |
| --- | --- |
| GET `/api/v1/notifications/schema` | 13种普通渠道及 `bot` 目标的字段定义、公开/秘密属性、类型和选项 |
| GET `/api/v1/notifications` | `page/page_size/q`，默认每页20项、最多100项 |
| GET `/api/v1/notifications/{id}` | 公开字段、秘密设置标记、引用数量与修订；不返回秘密值 |
| POST `/api/v1/notifications` | 创建渠道，201 返回原操作回执 |
| PUT `/api/v1/notifications/{id}` | 更新渠道，要求当前 `revision`，200 返回原回执 |
| DELETE `/api/v1/notifications/{id}` | `{revision}`；认证绑定、任务或默认策略引用时拒绝 |
| GET/PUT `/api/v1/notifications/defaults` | 读取 `{ids,revision}`；写入 `{ids,revision,revisions:{渠道ID:渠道修订}}`，最多100个选定渠道，可显式清空 |
| POST `/api/v1/notifications/{id}/test` | `{revision}`，202 仅代表作业已认领，发送固定测试消息 |
| GET `/api/v1/notifications/{id}/validate` | 只读离线校验：不联网、不发送、不产生作业；返回 `valid` 与字段级 `issues`，不含配置值或秘密 |
| GET `/api/v1/notification-deliveries` | 当前主体的测试与业务投递记录，支持 `page/page_size`；有未认领事件时返回 `pending_count`，不计入作业 `total` |
| POST `/api/v1/notifications/page-open` | JSON `page` 为认证路由类型白名单；回执为 `notifications.page_open`，结果含 `system_event` 及 `channel_count`，不含 IP/UA 或正文 |
| GET `/api/v1/notification-deliveries/{id}` | Job 状态、非秘密渠道快照和原投递关系；业务记录附 `event:{run_id,status,retry_attempt}`，不返回正文或密文 |
| POST `/api/v1/notification-deliveries/{id}/retry` | `{expected_version,channel_revision}`；仅失败、取消或 unknown 可显式新建作业 |

配置输入为 `name/channel/enabled/log_mode/reset_fields/fields`，`log_mode` 为 `full/trimmed`；测试投递使用固定消息，业务投递将实际正文加密保存为私有事件/作业输入，公开记录只返回非秘密元数据。`fields` 为字段名到 `{mode,value?}` 的映射，`mode` 为 `keep/replace/clear`；仅 replace 接受 value。公开字段和秘密字段都使用该协议，缺省字段保留。更换渠道必须显式 `reset_fields:true`，不继承旧渠道的秘密。公开白名单之外的地址、收件人、Token、请求头与正文模板均加密，仅返回 `secret_set`；总渠道数最多4096。兼容旧导入的整份大写配置密文；认证渠道的小写字段表示单独处理，普通管理/测试/默认策略入口均拒绝认证绑定渠道。

schema22 新增默认策略修订，成员变更（含导入/级联变更）由触发器同事务递增；无变化不递增。设置要求选定渠道当前修订、启用且非认证绑定，冲突全部回滚；既有默认策略可读取，不自动删改旧导入选择。

schema23 在运行认领事务中捕获 `none/default/custom` 策略、默认策略修订及最多100个渠道的公开版本/日志模式快照，不保存渠道秘密配置；禁用或认证绑定渠道拒绝认领。排队与失败重试复制原策略，不读取后来变化的默认选择。Run 终态与每运行/渠道唯一的加密事件同事务提交；有下一次失败重试时不发送中间失败，待执行取消和启动恢复 unknown 也记录事件。旧 Run 没有策略快照时不按当前配置猜测发送。

正文包含原 Run、终态、重试次数、原因及实际日志。日志读取最多12000字节，大文件取首尾并注明截断；`full` 仍为有界内容，不承诺完整文件发送，`trimmed` 超过4000字节时保留前2000及后1500字节并注明精简。无法通过原认证读取链路验证日志时标记 unavailable。正文分别绑定事件 ID 和 Job ID 加密，不进入公开回执、日志或浏览器存储；不自动识别或脱敏脚本自行输出的秘密。

HTTP 发送最多15秒，响应最多16 KiB，不使用环境代理、不跟随重定向、不自动重发；Telegram 复用认证 transport 的3秒上限和确认规则。只在对应渠道明确接受后成功；缺少或类型错误的确认、超限和无法确认的网络结果为 unknown，不表示用户已阅读。SMTP 使用标准客户端、证书校验和有界连接；非 SSL 连接要求 STARTTLS，只有数字 loopback 地址允许无 TLS 的本机协议联验，登录凭据不发送到其他明文服务器。Webhook JSON 模板先结构化解析再替换字符串值，保留大整数；URL 模板按查询编码替换 `$title/$content`，不允许 Host、连接控制或幂等重试类自定义请求头。

测试与业务投递唯一状态来自 `jobs`，不另维护 `deliveries` 状态。业务事件只有不可变证据和一次性 Job 关联；独立派发器每秒最多认领20项，事件关联与 Job 创建同事务，网络发送在 SQLite 事务外。容量不足时事件保持未认领，通过 `pending_count` 可见；未认领事件重启后可继续认领，已关联 Job 不再自动提交。业务类 `notifications.event` 与脚本通知 `notifications.script` 上限4096，其他类默认100，均仍受全局 Operation 容量4096及共享等待队列限制，不自动清理旧证据。

提交捕获非秘密快照，发送前复核渠道修订并解密；修改、删除或停用不会偷偷发送其他版本，修订变化记为 `failed/channel_changed`。重启未完成投递记为 unknown，不自动重发；显式重试核对原 Job version 和明确提供的当前渠道 revision，新建作业并保留原结果。业务重试保留原事件与 `retry_of`，正文重新绑定新 Job 加密，不读取当前 Run 来重写旧消息。取消通过原回执的通用作业入口，发送后无法证明结果时仍是 unknown，取消请求不等于撤回已发消息。服务级实际发送/恢复及 schema22 到23的独立程序联验已通过，真实浏览器和平台原生验收仍待完成。

schema24 保留旧任务事件的 ID、密文和 Job 关联，允许系统事件的 `run_id` 为空。系统事件的公开 `system_event` 含 `event_id/type`，页面打开另含 `page`；类型为 `page_open` 或 `login_locked`，与任务 `event` 恰好有一个。系统正文使用服务器 UTC 时间、实际 TCP peer 与有界清理后的 User-Agent，分别按事件和投递身份加密，不进入原请求意图、回执或浏览器存储。使用全部启用且非认证绑定的普通渠道，不套用任务默认策略；每事件最多4096渠道，系统写入后的全局未认领事件最多4096，超限整个业务事务回滚，不静默截成前100项。网络发送、历史、unknown 保留及显式重试复用原链路，系统详情不生成 Run 链接。

`page` 白名单为 `dashboard/onboarding/service/operations/operation/tasks/task-new/task-edit/task-config/scripts/collections/collection/runs/run/proxies/notifications`；不接受 URL、任务 ID、IP/UA 或额外字段/查询参数。真实前端入口在认证路径变化时 POST；首次进入认证页面会记录，查询参数变化、局部刷新和 GET 不产生投递。发请求前保存原请求引用，存储失败不发送；未知页面请求保留并阻止该页面事件自动重发，但不锁住渠道编辑。会话/实例变化取消旧请求，只能从原请求回执核对结果，不自动换键。

HTTP 登录按实际来源持久记录凭证比较失败，3次后锁定300秒且只创建一次告警；计数/锁定与事件同事务提交，成功登录或锁定到期清除。来源键仅保存摘要，IP/UA 仅在加密正文；不信任转发头。来源状态最多256条，先清除到期锁，再淘汰最早的未锁定记录；不淘汰活动锁，全部锁定时拒绝新增来源记录。输入不合法、版本变化、MFA 配置/发送错误和尝试限流不算密码失败；MFA 验证码仍属于认证链路。锁定返回429 `login_locked` 与实际剩余秒数 `Retry-After`，页面显示等待时间；容量不足或事务失败不提交部分计数/事件。独立程序已验证 schema23 到24升级、真实页面/阈值投递、锁定跨重启、unknown 不自动重发和原正文显式重试；真实浏览器及平台验收仍待完成。

### 脚本主动发通知（青龙 notify.py / sendNotify.js 兼容）

任务运行期间，面板给任务环境注入一个只对本 Run 有效的发通知能力，脚本可以直接调用青龙习惯的入口而不用改脚本：

```python
from notify import send
send("标题", "正文")
```

```javascript
const { sendNotify } = require('./sendNotify')
sendNotify('标题', '正文')
```

- 生效方式：启动时在数据目录生成私有兼容目录 `notify-compat/`（目录 0700、文件 0600，防符号链接），通过 `PYTHONPATH`、`NODE_PATH` 和 `NODE_OPTIONS --require="…/notify-bootstrap.cjs"` 注入；用户自己脚本仓库里已有的 `notify.py` / `sendNotify.js` 优先，bootstrap 只在 `require` 解析不到时才回退到内置兼容文件。
- 变量：`FLS_NOTIFY_URL`（只监听 `127.0.0.1` 的随机端口，路径 `/run-notify`）与 `FLS_NOTIFY_TOKEN`。重启面板后 token 立即失效；Run 释放执行槽位（结束/停止/超时）后 token 也失效，重试的新 Run 会重新签发并替换变量。debug 运行同样有该能力。token 不写入数据库、操作回执或运行结果。
- 发送：每个脚本消息按当前通知渠道扇出，一个渠道一条 `notifications.script` 投递作业（上限与 `notifications.event` 一样为 4096），正文按作业身份加密，公开记录只含 `script:{run_id}` 与渠道快照。渠道范围：面板配置了默认通知渠道时用默认渠道里启用且非认证绑定的那些，没配置默认渠道时用全部启用普通渠道；没有可用渠道时返回 503 `no_channel`，不会假装成功。
- 入口限制：仅内网 loopback，单 Run 每分钟 30 次，超出返回 429；请求体上限 32 KiB；空正文跳过并打印提示（与青龙一致），空标题回落为 `FLS 脚本通知`，标题最多 200 字节、正文最多 12000 字节。`Authorization: Bearer <token>` 是唯一凭据。
- 重发/失败：与测试、系统通知复用同一投递状态机，可在 `/notifications` 发送记录里看到「脚本主动通知」并跳到关联 Run；显式重试保留 `script.run_id`，正文重新加密绑定新作业。
- chroot 运行环境：rootfs 内的任务同样拿到上述变量和兼容目录。包装器固定 `PATH/HOME/TMPDIR/LANG`，只把任务侧变量名传给 guest 并通过环境展开取值，所以 token 不会出现在命令行参数里；宿主自身的 `LD_*`、`PROOT_*`、`FLS_GO_*` 等 loader/面板变量不进入 rootfs。面板数据目录已按原有机制绑定进 rootfs，兼容目录因此路径一致。

## Telegram Bot 基础接入

在 `/bots` 或首次配置的 Bot 步骤中设置 Telegram Token、允许的用户 ID 和聊天 ID，再保存。Token 只输入一次，后续明确选择保留、替换或清除；不回显、不进入浏览器存储。API 地址默认为 `https://api.telegram.org`；HTTP 只允许数字 loopback 地址用于本地协议验证，其他地址要求 HTTPS。Token 更换撤销旧绑定、重置游标；同一个 Token 不可同时用于其他长轮询消费者。

“检测身份”提交真实 `getMe` Job；接受作业不等于检测成功，刷新原请求查看结果。启用后长轮询接收消息，用户和聊天必须同时位于白名单，且通过管理员发起的绑定才能查询。选择用户/聊天并生成绑定码，在对应聊天发送 `/bind CODE`；验证码仅显示一次、有效5分钟，原请求重放不回显，丢失后需显式生成新的绑定。撤销只删除身份授权，不改写原命令回执。

已绑定的聊天支持 `/help`、`/status`、`/tasks [page]`，只查询当前面板主体的数据，不执行聊天中的 Shell。schema26 的游标推进与命令认领同事务提交；重复更新不重复发送，缺少明确确认或重启中的回复为 unknown，不自动重发。禁用、配置变化或撤销会取消旧授权下的回复。普通通知渠道、认证 Telegram 验证码和 Bot 分别配置；QQ/OneBot 基础接入及三适配器通知目标见下文，首次配置 Bot 成功确认见“首次配置步骤”。

| 方法/路径 | 输入/行为 |
| --- | --- |
| GET `/api/v1/bots` | 依次返回 Telegram、QQ 和 OneBot 的真实能力、配置、修订、绑定及脱敏运行诊断；三适配器均已接通 |
| PUT `/api/v1/bots/telegram` | `revision/enabled/api_base/allowed_users/allowed_chats/bot_token`；Token 为 `{mode:"keep"}`、`{mode:"clear"}` 或 `{mode:"replace",value:"..."}`，成功返回原回执 |
| POST `/api/v1/bots/telegram/test` | `revision`；返回202及关联 Operation/Job，真实成功结果包含 Bot 自身 ID |
| POST `/api/v1/bots/telegram/bindings` | `revision/user_id/chat_id`；仅启用且双方允许时生成绑定码，成功回执不保存明文码 |
| DELETE `/api/v1/bots/telegram/bindings/{id}` | `revision`；撤销原绑定并返回原回执 |

白名单各最多100项、身份绑定最多100个、有效绑定挑战最多8个；ID 使用十进制字符串，不经浮点转换。所有 API 要求认证；写入沿用原请求/幂等键及 Cookie 的 Origin/CSRF 校验。响应丢失后只核对原请求，不根据当前 Bot 状态猜测原结果或自动重新配置。浏览器严格校验公开回执/Job，不缓存 Token、绑定码或消息文本；跨页面恢复保持未知操作锁定。完整字段和状态见 [Bot OpenAPI 3.1](bots-openapi.json)。

隔离旧 schema25 到26升级、原配置响应恢复、真实身份/绑定/任务查询、强制重启 unknown/不重发和内嵌资产逐字节联验通过；360/1280像素真实 Termux Chromium 的配置、丢失响应跨刷新恢复、向导边界及绑定/撤销通过。Bot 向导成功确认已由 schema30 接通并另行完成真实浏览器联验；Termux 浏览器不等于 Linux 原生验收，平台发布门禁仍未完成，不据此打 tag。

## QQ 官方 Bot 基础接入

在 `/bots` 或首次配置的 Bot 步骤中切换到“QQ 官方 Bot”，保存平台 App ID、Client Secret、沙箱开关和双方白名单。使用 QQ 官方 Bot API v2，不接个人账号接口，也不以 OneBot 替代。Client Secret 明确保留/替换/清除，绑定 `bots/qq/token` 加密，不回显、不进入浏览器存储；App ID、凭证或沙箱变化撤销旧绑定并递增授权 epoch。切换类型前有未保存修改时要求确认，未知写入仍锁定原请求。

私聊发送者和会话都使用 `c2c:用户openid`，二者必须相同；群发送者使用 `group:成员openid`，群会话使用 `group:群openid`。前缀是身份的一部分，群成员不能借同名私聊身份获得授权。白名单各最多100项，全部适配器合计最多100个绑定和8个有效的5分钟挑战。双方允许且启用后生成绑定码，在指定会话发送 `/bind CODE`；验证码只显示一次，原回执只保存身份和到期时间，不保存明文码。

“检测身份”提交 `bots.qq.test`，通过真实 `/users/@me` 确认平台 Bot ID；接受作业不等于检测成功。SDK 负责 access_token 缓存/续期以及网关鉴权、心跳和 resume。业务 API 固定为 `https://api.bot.qq.com`，沙箱为 `https://sandbox.api.sgroup.qq.com`，token 入口始终使用前者，不接受自定义 API 地址。HTTP 不使用环境代理、不跟随重定向，响应最多1 MiB，身份检测最多3秒、单次 API 最多5秒；SDK 网关沿用其环境代理行为，不能宣称所有网络强制直连。运行诊断在处理第一条业务事件后才显示 running，不等于已获得独立 READY 状态证据。

只支持 `/help`、`/status`、`/tasks [page]` 查询，每绑定每分钟最多10条命令。schema27 保留 Telegram 数据和密文，新增按适配器、epoch、message_id 的持久去重；忽略事件也记录，去重认领和命令 Job/原回执同事务提交。最多保留4096条 QQ 消息身份，容量或认领失败停止消费，修复后显式保存配置重启，不自动清理证据。重复消息、重启中的 Job、缺少确认以及 HTTP 408/5xx 的回复保留 unknown，不自动重发；明确拒绝的4xx记为 failed。禁用或授权变化取消旧回复，撤销后不能继续查询。

| 方法/路径 | 输入/行为 |
| --- | --- |
| PUT `/api/v1/bots/qq` | `revision/enabled/app_id/sandbox/allowed_users/allowed_chats/client_secret`；秘密使用 `{mode,value?}`，拒绝 `bot_token/api_base` 及未知字段 |
| POST `/api/v1/bots/qq/test` | `revision`；返回202及原 Operation/Job，成功结果为 `kind/revision/self_id/tested` |
| POST `/api/v1/bots/qq/bindings` | `revision/user_id/chat_id`；验证双方白名单和场景，仅原响应返回一次绑定码 |
| DELETE `/api/v1/bots/qq/bindings/{id}` | `revision`；撤销该适配器中当前主体的绑定，保留旧命令与去重证据 |

公开 QQ 状态比 Telegram 多 `app_id/sandbox` 两个字段，不返回 Client Secret、access_token 或原消息。接口共用认证、Origin/CSRF 和原请求恢复，字段契约见 [Bot OpenAPI 3.1](bots-openapi.json)。有效 SDK/HTTP/Web 用例及独立 schema26 到27升级、真实 TLS 接入和强制重启联验通过；浏览器及平台验收状态统一见[重构路线图](REFACTOR-ROADMAP.md)。QQ 配置或检测成功不会自动确认 Bot 向导，必须按下文成功检测后选择绑定并显式确认；通知目标见下文。

## OneBot v11 基础接入

在 `/bots` 或首次配置的 Bot 步骤切换到“OneBot v11”，填写机器人 ID、允许的来源 IP/CIDR、接入 Token 及双方白名单。反向 WebSocket 地址是面板当前协议/主机/端口上的 `/ws`（HTTPS 对应 wss），不是 `/api/v1/ws`，不另开监听端口。将此地址配置到 OneBot v11 客户端的 Universal 反向连接；服务器使用已有 Gorilla WebSocket，不替代 QQ 官方 Bot，也不管理外部客户端进程。

机器人及用户 ID 为正十进制 int64 字符串，私聊会话为 `private:用户ID`，群会话为 `group:群ID`；私聊必须匹配发送者。来源是1至32个明确的 IP/CIDR，保存时掩码规范化、排序并拒绝重复，不接受域名、zone 或 IPv4-mapped IPv6 前缀。只核对实际 TCP peer，不信任或透传代理来源；经过反向代理时不能依赖 XFF 还原用户地址。用户/会话白名单各最多100项，全部适配器共用100个绑定及8个有效的5分钟挑战。

接入 Token 为16至256个非空格可打印 ASCII 字符，独立于面板会话、普通通知及认证 Telegram，绑定 `bots/onebot-v11/token` 加密。每次连接必须使用唯一 `Authorization: Bearer TOKEN`、精确的 `X-Self-ID` 及 `X-Client-Role: Universal`；拒绝查询参数、Cookie、浏览器 Origin、Forwarded/X-Forwarded-For/X-Real-IP。400表示角色/身份或握手无效，401为凭证无效，403为来源/转发头拒绝，409为停用/连接已占用，503为运行器或存储不可用。面板 `/api/v1` 仍使用原认证与 Cookie Origin/CSRF，不因协议入口放宽。

先启用并保存配置，再连接客户端。建连后真实 `get_login_info` 必须返回匹配的机器人 ID，确认前不允许回复。“检测身份”创建 `bots.onebot-v11.test`，通过当前连接再次读取身份；未连接时作业失败 `bot_not_connected`，保存配置或接受作业不等于身份检测成功。生成绑定码后在指定私聊/群发送 `/bind CODE`，才能使用 `/help`、`/status`、`/tasks [page]` 只读查询；不执行聊天 Shell，纯文本和 text/at-self segments 以外的内容不当命令。

仅1个连接、8个缓冲事件、16个 pending echo、1 MiB入站文本帧；RPC/写等待最多5秒，读空闲60秒，每20秒 ping。读事件与处理命令分离，发送 `send_private_msg/send_group_msg` 必须匹配 echo、`status:ok/retcode:0` 和有效十进制 int64 message_id。明确拒绝为 failed，确认缺失/无效或发送中断为 unknown，不自动重发。schema28 的消息身份和 Job/原回执同事务认领，忽略事件也保留去重；每适配器最多4096条，容量/认领失败停止旧运行器，修复后显式保存配置重启，不自动清理证据。普通断线由外部客户端重新接入；配置或撤销会关闭旧连接，应等待关闭后再建连，不向旧连接继续发送。Token/self_id 变化撤销旧绑定并递增 epoch，重启不重发旧 unknown Job。

| 方法/路径 | 输入/行为 |
| --- | --- |
| PUT `/api/v1/bots/onebot-v11` | 必填 `revision/enabled/self_id/allowed_sources/allowed_users/allowed_chats/access_token`；秘密使用 `{mode,value?}`，拒绝其他适配器字段 |
| POST `/api/v1/bots/onebot-v11/test` | `revision`；返回202及原 Operation/Job，成功结果为 `kind/revision/self_id/tested` |
| POST `/api/v1/bots/onebot-v11/bindings` | `revision/user_id/chat_id`；检查双方白名单及私聊身份，仅原响应返回一次绑定码 |
| DELETE `/api/v1/bots/onebot-v11/bindings/{id}` | `revision`；撤销当前主体的原绑定，保留旧命令与去重证据 |
| GET `/ws` | 独立 OneBot 协议鉴权后升级，使用上述头字段，不使用面板 Cookie/Bearer 会话 |

公开状态包含 `self_id/allowed_sources`，`api_base` 为空，不含秘密或原消息；客户端仅缓存原请求引用，未知配置写入跨刷新恢复不自动重发。契约见 [Bot OpenAPI 3.1](bots-openapi.json)。协议、HTTP、迁移与 UI 定向验证、类型检查、受影响 vet、Web 构建均通过。独立 schema27 到28升级、实际接入/绑定/只读回复、强制重启 unknown/不重发、撤销/禁用和 SQLite 一致性通过；真实 Termux Chromium 配置响应丢失后跨刷新恢复且 PUT 仅1次，身份检测、向导边界和360/1280像素布局通过，截图已审查。Bot 向导成功确认由 schema30 单独接通并经阶段验收，不代表平台原生或发行验收。

## Bot 通知目标

先在 `/bots` 配置并完成真实身份绑定，再在 `/notifications` 选择“新建 Bot 目标”，选择适配器和原绑定。也可从 Bot 页面进入通知目标管理。目标复用普通渠道的增改删、启停、默认策略、任务选择、测试、历史、取消和显式重试，不维护第二套发送状态。

`channel` 为 `bot`，公开字段是 `BOT_KIND`（telegram/qq/onebot-v11）、`BOT_BINDING_ID` 和 `BOT_REVISION`（正十进制 int64 字符串）；三字段使用原 `{mode,value?}` 协议。目标不保存 Token，发送使用原 Bot 配置的加密凭证。保存启用目标、设默认、测试/重试、任务认领和实际发送均核对主体、绑定 epoch、双方白名单及精确配置修订。Bot 保存任何配置后，原目标修订失效；“重读 Bot 绑定”不会自动更新原引用，必须显式选择绑定或“绑定当前配置修订”再保存。撤销/停用的旧目标仍可停用、从默认策略移除及删除，原事件/作业/回执保留。

Telegram 使用原 Bot Token 向绑定聊天发送；QQ 使用官方主动消息 API，不伪造或复用旧消息 `msg_id/msg_seq`，平台权限、主动消息配额或拒绝会保留明确失败；OneBot 使用原已验证连接发送私聊/群消息。配置变化和撤销会取消旧授权发送，不拿新版连接或凭证替代原目标。标题与正文合并、清理控制字符，并有界截断为最多2000个 UTF-8 字节，包含显式截断标记；不自动拆分或重发。

`notifications.test` 发送固定测试正文，`notifications.event` 复用任务终态与系统事件，私有正文按事件/Job身份加密。明确平台确认后成功，明确拒绝为 failed，确认缺失/无效或发送中断为 unknown，重启不重发；目标失效记为 `failed/bot_target_unavailable`。显式重试要求原 Job version 和当前渠道 revision，保留原证据；重试 unknown 可能重复送达。通知测试成功仍不确认 Bot 向导。

接口及字段见[通知目标契约](bot-notifications-openapi.json)，普通渠道接口与容量沿用上文。schema29 重建渠道类型约束并保留普通渠道密文、默认策略修订、认证引用、任务引用和旧投递记录；不修改旧迁移 checksum。

三适配器实际协议、迁移和界面定向验证通过；独立程序升级、实际任务/系统投递、强制重启 unknown 不重发、显式成功重试及发送中配置/撤销核验通过。目标真实 Termux Chromium 创建/显式修订/丢失响应恢复与360/1280布局通过，原回执组件默认引用更新缺陷已修复。Bot 向导成功确认由 schema30 单独接通并完成阶段验收；平台原生验收和发行状态见[重构路线图](REFACTOR-ROADMAP.md)，不以交叉构建或阶段联验替代。

## 认证基础 API

首次启动不生成或读取 `secrets/bootstrap.token`；默认 `serve` 会自动生成随机初始管理员密码（可用 `--manual-setup` 关闭自动创建）。`POST /api/v1/auth/setup` 使用 `username/password` 完成手动初始化，不自动登录；并发初始化只允许一次成功，之后返回 409。手动初始化仍要求精确同源 Origin、实际监听地址和 TCP 来源均为 loopback，并拒绝转发头；在初始密码尚未被修改前，本机 loopback 调用可用新密码替换自动生成的初始密码。创建响应丢失后只查询初始化状态，不自动再次创建。

### 首次配置步骤

新账户首次登录后会进入首次配置页。通知步骤内直接复用普通渠道管理、测试和投递历史，选定原成功测试后显式确认；不会因创建渠道或发送测试自动完成。Bot 步骤支持上述 Telegram/QQ/OneBot 基础管理；配置或检测本身不会自动完成，须在成功身份检测后选择有效绑定并显式确认，也可跳过。schema25 为通知步骤保存配置证据；schema30 增加独立 Bot 证据，服务重启后保留；旧 `pending/skipped/not_required`、revision 和时间不改变，schema10 及更早版本中已存在的账户仍不需向导，不会被强制重新进入。

| 方法/路径 | 输入/行为 |
| --- | --- |
| GET `/api/v1/onboarding` | 返回 revision、notification、bots、next_step、complete；每一步包含 status 与 configuration_available，configured 时另含 configuration 证据：通知为四字段，Bot 为五字段；不返回秘密 |
| PUT `/api/v1/onboarding`：跳过 | 当前 next_step 的 `{step,action:"skip",revision}`；不接受 configuration，显式 null 也拒绝；返回原操作回执 |
| PUT `/api/v1/onboarding`：确认通知 | `{step:"notification",action:"configure",revision,configuration:{channel_id,channel_revision,delivery_id,delivery_version}}`；仅当前 pending 通知步骤可确认，返回原操作回执 |
| PUT `/api/v1/onboarding`：确认 Bot | `{step:"bots",action:"configure",revision,configuration:{kind,bot_revision,binding_id,test_id,test_version}}`；仅当前 pending Bot 步骤可确认，返回原操作回执 |

Bot 配置证据严格为上述五字段：kind 为 `telegram/qq/onebot-v11`，bot_revision 为正整数，binding_id 为真实绑定 ID，test_id/test_version 为原身份检测 Job ID/64位小写十六进制版本。服务端在同事务核对 Bot 启用且配置完整、修订、绑定 epoch、同主体归属及双方白名单；只接受同主体成功 `bots.<kind>.test`，原输入/结果修订和适配器匹配，OneBot 身份还须匹配配置。排队、运行、unknown、命令或投递 Job 不能冒充检测。确认不再次检测或发送，也不创建绑定、修改凭证或通知目标；schema30 保存原证据，不通过外键随后来撤销而删除。向导选择有效绑定并点击“确认配置并完成”，配置/检测本身不自动完成；旧跳过及无需处理状态不重开。

所有写入均要求 `X-Request-ID` 与 `Idempotency-Key`；Cookie 写请求要求同源 Origin 与 `X-CSRF-Token`，Bearer 使用 `Authorization`。通知配置只接受渠道 ID、正整数修订、Job ID 和64位小写十六进制 Job version 四字段，拒绝秘密、未知字段、缺失或 null。服务端在同事务核对渠道启用且非认证绑定、渠道修订及完整快照一致，测试属于当前主体且为原成功 `notifications.test`；排队、运行、unknown、任务或系统事件不能用于确认。确认不发送新消息，不修改默认策略；完成通知后 Bot 仍 pending。

跳过或配置的状态/revision、配置证据与原操作事件/请求回执在一个 SQLite 事务内提交，失败全部回滚。同键同意图重放返回原结果，即使渠道后来变化或删除、Bot 配置变化或绑定撤销也不重写证据；改意图不能复用原键。丢失响应后，先查询 `/api/v1/operations/by-request/{request_id}`，不更换幂等键重发。浏览器发写请求前保存原请求引用，不保存配置正文或秘密；存储不可用时不发送，存储损坏保持阻止继续。missing/unknown 或无关回执均不解锁，即使当前状态 complete 也不能猜原写入结果；会话/实例变化取消旧请求，不污染新会话。机器可读契约见 [首次配置 OpenAPI 3.1](onboarding-openapi.json)。

用户名为 3-32 个 ASCII 字母、数字、下划线、点或连字符，区分大小写。密码为 8-32 个合法 UTF-8 Unicode 字符，按码点而非字节或 UTF-16 单元计数，拒绝控制字符，不 trim 或截断。SQLite 只保存 Argon2id 摘要：64 MiB、3 次、2 lanes、16 字节随机盐、32 字节摘要，不保存可直接登录的密码明文。稳定授权主体仍为 `admin`，不因用户名变更而复制业务权限。

| 方法/路径 | 请求/行为 |
| --- | --- |
| GET `/api/v1/auth/setup` | 返回 `required/bootstrap_ready:false/credentials_version/migration_required/flow_version:2`，不返回秘密 |
| POST `/api/v1/auth/setup` | JSON `username/password`；成功 201，不自动登录 |
| POST `/api/v1/auth/login` | JSON `username/password/remember/mode`；默认 `mode=cookie`，要求同源 Origin；旧账户返回 409 `credentials_migration_required` |
| POST `/api/v1/auth/verify` | JSON `challenge_id/code`；通过后创建对应模式会话 |
| POST `/api/v1/auth/resend-code` | JSON `challenge_id`；通知登录挑战冷却后显式重新发送，保留原期限与尝试预算 |
| GET `/api/v1/auth/session` | 返回 `subject/verification/csrf_token/expires_at`；verification 为 `not_configured` 或 `verified` |
| POST `/api/v1/auth/logout` | 撤销当前会话；Cookie 请求要求同源 Origin 与 `X-CSRF-Token`，无 GET 退出 |

Cookie 设置 HttpOnly、SameSite=Lax、Path=/api/v1；服务所见连接为 TLS 时设置 Secure。普通会话有效 12 小时且不设置持久化 Cookie；`remember=true` 有效 30 天。CLI 或后续 APP 使用 `mode=bearer` 登录取得仅该次响应返回的 `session_token`，后续通过 `Authorization: Bearer SESSION_TOKEN` 访问；不能直接把密码放入 Bearer、Cookie 或 URL。Cookie 登录不在 JSON 返回会话凭证，Bearer 不回退 Cookie 权限，两种会话不能互换。会话数据库只保存 SHA256，重启仍可验证；最多 32 个，新的登录会淘汰最旧的会话。

机器可读认证子集见 [OpenAPI 3.1](openapi.json)，包含初始化、登录、验证、重新发送、会话、退出、认证状态和密码轮换。Web 与后续 APP 共用 `/api/v1` 和稳定主体；该契约不代表独立 APP、刷新令牌、CORS 或公网代理已实现。任务与作业接口仍见本文相应章节。旧 `bootstrap_token/admin_token/current_admin_token/new_token` HTTP 字段及旧轮换路径不再使用。

认证写入只接收 JSON，请求体最多 16 KiB，不接受未知字段或多个 JSON 值。Cookie 写请求要求 Origin 精确匹配服务所见协议/Host 与正确的会话 CSRF；Bearer 请求不使用 Cookie 权限。每 TCP 来源每分钟 5 次认证写请求、全局每分钟 60 次；最多同时 2 个 Argon2 运算，超限返回 429/Retry-After。限流状态在进程内，重启重置，不是分布式防护。

### 旧实例本机迁移

schema9 将旧账户标记为 `credentials_version=1`，不将旧令牌自动当作密码。停止面板后执行 `fls-go auth migrate --data-dir 原数据目录`，TTY 隐藏输入旧令牌、用户名、两次新密码；已启用 TOTP 或通知验证码时仍要求有效验证码。迁移取得实例锁并核对安装绑定，拒绝运行中操作。成功事务写审计、撤销旧会话和挑战，保留任务、回执、密钥及已有 MFA；失败保留原账户，不生成默认密码、不覆盖密钥。

发行联验可显式使用 `--input-stdin` 输入私有 JSON，字段为 `current_admin_token/username/password/password_confirm/code`，最大16KiB，拒绝未知字段和多个值；这是本机自动化入口，不是 HTTP API，不接受密码命令参数。普通用户使用交互流程，不把秘密写入 shell 历史或公开文件。迁移完成后重新启动并用新账户登录。

CLI 支持可选内置 TLS：`serve --tls-cert PATH --tls-key PATH`（必须成对提供）后，面板在同一监听地址上以 HTTPS 服务，协议为 TLS 1.2 及以上的 HTTP/1.1 与 HTTP/2。启动前校验证书与私钥配对、叶子证书处于有效期，且私钥为当前用户所有的普通文件、权限不含组和其他位（0600/0400）；任一不满足即拒绝启动，不降级明文。未提供这两个参数时仍是明文 HTTP，行为与旧版一致。启用 TLS 后可加 `--tls-redirect PORT|HOST:PORT` 另开一个明文监听：它不运行业务、不设 Cookie、不信任任何转发头，只把全部请求按校验过的 Host 以 308 指向 HTTPS 监听的实际端口（Host 异常返回 400）；跳转端口与 TLS 端口不同，防火墙需同时放行。
未提供这两个参数时仍是明文 HTTP，行为与旧版一致。会话 Cookie 在服务所见连接为 TLS 时自动带 Secure，同源校验按 https 比较 Origin；默认不信任 X-Forwarded-For/Proto，只有 `--trusted-proxies` 显式豁免时，直连来源命中 CIDR 且带单个 `X-Forwarded-Proto: https` 才按 https 处理，且仅影响同源与 Secure Cookie 判定。Web 登录支持 Cookie 会话与第二因素挑战；普通通知渠道、任务、系统事件及 Bot 源码能力已通过对应程序联验；平台原生及公网部署验收仍未完成，不应开放公网。

如需经反向代理明文回源，可加 `--trusted-proxies CIDR[,CIDR...]`（默认空，行为与旧版逐字节一致）。仅当直连 TCP 来源 IP 命中列出的 CIDR，且请求只带一个 `X-Forwarded-Proto: https` 时，才把该请求按 HTTPS 处理：同源校验按 `https` 比较 Origin，会话 Cookie 的 Secure 判定同样按 `https` 处理；多值、组合值或非 `https` 一律不采信，直连已是 TLS 的请求不会因该头降级为 HTTP。该豁免不影响 `X-Forwarded-For`/`X-Real-IP` 等地址头（登录限流、审计和通知仍使用真实 TCP 来源），也不影响 `--local --manual-setup` 的本机初始化限制：受信代理声明的 `X-Forwarded-Proto: https` 不会让 `POST /api/v1/auth/setup` 通过本机检查。启用后只信任管理员显式配置的反向代理地址，请确保代理会覆盖客户端伪造的 `X-Forwarded-Proto`。

`GET /api/v1/proxy-trust` 需要 Cookie 或 Bearer 会话并拒绝查询参数，返回 `configured_cidrs/configured_count`、采信和未采信的累计次数，以及最近一次判定的 `last_trusted/last_peer_in_cidr/last_forwarded_scheme_count/last_observed_at`。这里只记录是否采信、直连来源是否命中受信 CIDR 与 `X-Forwarded-Proto` 头数量，不保存客户端地址、转发头内容或其他请求信息；计数在进程内累计，重启重置。面板设置页 `/settings` 展示该只读诊断。

### TOTP 与凭证轮换

| 方法/路径 | JSON 请求/行为 |
| --- | --- |
| GET `/api/v1/settings/auth` | 已认证查询 `username/credentials_version/revision/totp_enabled/notification_configured/notification_enabled`，不返回秘密 |
| POST `/api/v1/settings/password` | `current_password/new_password/revision`；启用 TOTP 时另需 `code`，成功后撤销全部会话 |
| POST `/api/v1/settings/totp/enrollment` | `current_password/revision`；返回 `enrollment_id/secret/uri/expires_at`，秘密仅此响应展示，不自动启用 |
| POST `/api/v1/settings/totp/confirm` | `enrollment_id/code`；验证后启用并撤销全部会话 |
| POST `/api/v1/settings/totp/disable` | `current_password/revision/code`；成功后禁用并撤销全部会话 |

以上 Cookie 写请求均要求同源 Origin 和 CSRF；认证写入口共用来源/全局限流。TOTP 注册仅在尚未启用时可执行，同一会话重新注册替换旧待确认秘密；有效 10 分钟、最多 5 次尝试，只能由发起会话确认。秘密采用独立实例密钥 AES-GCM 保存，不通过状态查询或日志展示，不能重新取得已返回的秘密。

TOTP 使用 SHA1、6 位、30 秒和前后各一个时间窗。确认、登录验证和敏感操作会持久化消费代码计数器，已用代码不能再用；应等待新的代码，不能连续复用登录代码来禁用或轮换凭证。确认/禁用/轮换原子提升管理员 revision，清空所有 Cookie/Bearer 会话与未完成登录挑战，成功后必须重新登录。

启用后 `/auth/login` 返回 202 与 `verification_required:true`、`challenge.challenge_id/method/expires_at`，不返回会话或 Cookie。挑战有效 5 分钟、最多 5 次尝试、最多 32 个，正常重启可继续；`/auth/verify` 通过后才生成会话，模式和 remember 来自原挑战，不能在验证请求中切换。Cookie 挑战验证要求同源 Origin；Bearer 验证不回退 Cookie。错误代码返回 400 `invalid_code`，过期 410 `challenge_expired`，尝试耗尽 429 `verification_attempts_exhausted`，已消费/不存在挑战 401 `invalid_challenge`。没有 TOTP 恢复码流程，不应删除库或密钥来绕过 MFA。

### 长期 API 令牌

`GET /api/v1/settings/api-tokens` 返回 `{items:[{id,name,scope,created_at,last_used_at?,use_count}],max}`；`POST /api/v1/settings/api-tokens` 需要 `{name,scope,current_password,revision}`，`scope` 为 `read` 或 `write`，201 返回 `data.token`（64 位十六进制明文，仅此一次）与 `record`；`DELETE /api/v1/settings/api-tokens/{id}` 需要 `{current_password,revision}` 并立即失效。名称 1–64 字符，最多 64 个令牌；SQLite 只保存 SHA-256 摘要。

外部调用使用 `Authorization: Bearer fls_<64hex>`。`read` 令牌只能 GET/HEAD/OPTIONS，写请求返回 403 `token_read_only`；所有令牌不能访问 `/api/v1/auth/*` 和 `/api/v1/settings/*`（403 `token_forbidden`），因此不能管理令牌、改密或关闭第二因素；令牌管理只允许真实 Cookie/Bearer 会话并需要当前密码确认。令牌不使用 CSRF，也不能登录或触发公开 Webhook 端点（其端点只认无会话的独立 Webhook 令牌）。吊销立即生效，使用计数和最近使用时间在列表更新。面板 `/security` 页提供查看、生成、一次性复制与删除入口。

### Telegram 通知验证码

| 方法/路径 | JSON 请求/行为 |
| --- | --- |
| PUT `/api/v1/settings/auth/notification` | `current_password/revision/telegram`；telegram 含 `chat_id/bot_token/api_base`，仅通知验证停用时可保存，成功撤销全部会话；已启用 TOTP 时另需新 `code` |
| POST `/api/v1/settings/auth/notification/enrollment` | `current_password/revision`；给已保存渠道发送确认码，返回绑定发起会话的 challenge，不启用验证 |
| POST `/api/v1/settings/auth/notification/confirm` | `challenge_id/code`；仅发起会话可确认，启用后撤销全部会话 |
| POST `/api/v1/settings/auth/notification/disable` | `current_password/revision`；使用当前已验证会话禁用，成功撤销全部会话 |

配置保存后重新登录，再发起注册并在原会话中确认。通知验证和 TOTP 互斥，不能通过选择不同模式绕过已有第二因素。Bot Token 加密保存，不在状态或日志回显；该 API 当前要求完整替换配置，不能在启用状态直接改收件地址。普通通知的13种渠道管理、测试记录、任务/系统投递、表单选择及通知向导实现见上文，普通入口不能修改、删除、测试认证绑定渠道或向其投递系统事件；Telegram Bot 使用独立配置入口，不能替代本认证 API。

`api_base` 可省略，默认 `https://api.telegram.org`；自托管 API 只允许无用户信息/查询/片段/路径的 HTTPS 原点，或用于本机测试的字面量 loopback HTTP。发送不使用环境代理、不跟随重定向、不自动重试，最长3秒、响应最多16KiB。202 的 `challenge.delivery_status` 为 `sent/failed/unknown`，只有明确协议确认才为 sent；失败/未知不能验证登录，分别返回502 `notification_failed`、503 `notification_unknown`。响应丢失或强制重启不会自动再发。

通知码随机6位，SQLite只保存加密摘要及有界加密历史。渠道60秒持久冷却，`challenge.resend_at` 给出下一次允许时间；提前操作返回429 `resend_cooldown` 和实际 Retry-After。显式重新发送保留原登录challenge和原5分钟期限、模式及remember，不增加5次验证预算，每挑战最多5次发送；所有旧码立即作废且不重用。注册确认挑战不能用作登录或公共重新发送；需要重新注册时在原认证会话中、冷却后发起。

Web `/security` 页面复用以上认证接口，提供密码轮换、TOTP 和 Telegram 验证的配置、确认与停用。密码、TOTP 注册密钥和 Bot Token 只保存在页面内存；写入结果未知时锁定重复操作，不自动重发。敏感变更成功撤销会话后，页面清空输入并返回 `/login?return=/security`。真实浏览器流程与平台原生验收另列路线图。

## 配置

启动参数优先于 `FLS_GO_LISTEN`，其次是数据目录中的 `listen-address`（一行 `HOST:PORT`），最后才用默认值。受管理的服务保留安装时绑定的数据目录，运行时不接受其他数据目录。

| 参数 | 环境变量 | 默认值 |
| --- | --- | --- |
| `--listen HOST:PORT` | `FLS_GO_LISTEN` | 新装 `0.0.0.0:5700`；旧数据目录没有保存地址时保留 `127.0.0.1:5700` |
| `--local` | 无 | 不与 `--listen` 同用。保留有效端口，只允许本机访问 |
| `--data-dir` | `FLS_GO_DATA_DIR` | Linux/Termux 为 `$HOME/fls-data`；已管理实例使用绑定的原目录 |
| `--tls-cert PATH --tls-key PATH` | 无 | 默认不启用，明文 HTTP。成对提供后在同一端口以 HTTPS（HTTP/1.1+HTTP/2）服务；私钥须属主可读（0600/0400） |
| `--trusted-proxies CIDR[,CIDR...]` | 无 | 默认空：不采信任何转发头。列出直连反向代理的 CIDR 后，仅其 `X-Forwarded-Proto: https` 影响同源与 Secure Cookie 判定；地址头仍不采信。每项须为 CIDR，不接受裸 IP、zone 或 IPv4-mapped 前缀 |

在本机打开 `http://127.0.0.1:5700/`；其他设备请用面板主机的 IP 和端口。端口 `0` 用于隔离测试，系统实际分配的端口会写到日志。不要直接向公网开放；如需公网访问，先配置 HTTPS（内置 `--tls-cert/--tls-key` 或反向代理终止）和访问控制。修改监听地址或 TLS 参数后重启。

版本中的 `uncommitted`/`unknown` 表示本地构建未注入提交/构建时间，不表示已经发布。这样的本地二进制不能冒充带确切提交、版本和内嵌 Web 身份的安装包。

## 界面语言（前端 i18n）

面板以中文为源语言：界面文案的中文原文即消息键，`web/src/i18n/en-US.ts` 提供英文对照，未收录的字符串按中文原样显示（增量抽取、永不渲染裸键）。语言判定顺序为 localStorage 面板选择（`fls-go.locale`）→ 浏览器 `navigator.language`（`zh*` 取中文，其余英文）；页脚与初始化/登录/验证页提供 中文/English 切换，选择会持久化并同步 `document.documentElement.lang` 与浏览器标签标题。日期时间随界面语言本地化格式化。已覆盖域：应用外壳导航与路由标题、认证三页、任务域（列表/筛选/批量操作）；其余视图按目录逐域补齐，进度以 `en-US.ts` 为准（快照与占位符一致性测试防漂移，见 `tests/web/unit/i18n.test.ts`）。后端接口文案不受影响，仍按"code 稳定、Message 中文"约定；`i18n` e2e 验证切换与持久化，e2e 夹具默认钉住中文以免既有断言受浏览器语言影响。

## 容器发布与加速源

容器（Linux 运行环境载荷）与程序版本解耦：程序 Release 只含二进制与内嵌 Web；容器归档单独发布在 `runtime-vN` 标签下，更新二进制不重建容器，容器内容变化才递增该标签。当前资产（aarch64）：`fls-go-proot_python_arm64.tar.gz`（Termux proot 基础档，23 个锁定 APT 包闭包，Python 就绪）、`fls-go-proot_full_arm64.tar.gz`（完整档，含 Node/Java 等大包）、`fls-go-chroot_rootfs_arm64.tar.gz`（Magisk/KernelSU 模块 chroot 用的 Debian 层，摘要=debian-rootfs.lock 钉死层，供 ZIP 内附带件损坏时兜底）；配 `SHA256SUMS` 与 `container-manifest.json`（tag、最小可用程序版本、锁来源、逐资产摘要）。构建：前两者由 `packaging/proot/assemble-runtime.mjs` + `fls-go proot pack-runtime` 产出（流程注释在 `packaging/build-container-release.mjs`），工具对目录内资产复验（chroot 件必须等于锁定层）后生成清单；发布用 `gh release upload` 人工执行，**不接入 Release 工作流**——工作流每次全量重建容器既慢又无必要。注意 `gh release create` 会把非 semver 标签标成 latest，创建后立即 `gh api -X PATCH releases/<id> -f make_latest=false` 并复核程序正式版仍占 latest。

Magisk/KernelSU 模块刷入（管理器内安装，Android 已开机、有网络）支持**音量键选择**：`customize.sh` 轮询 `getevent` 最多 30 秒——音量上 = 记录选择，首次开机由 `service.sh` 后台运行 `container-install.sh` 从 runtime 发布下载 proot 完整档（同样走 5 源回退+直连、按清单摘要校验、`unpack-runtime`+`install-runtime` 原子落位到 `/data/linux/fls-go-proot`，日志 `/data/adb/fls-go-native/container-install.log`）；音量下 / 无按键 / 无 getevent 环境 = 默认不下载，行为与旧版一致。选择文件刷入时消费一次，不会在后续重启重复下载；随时可用 `action.sh container full|python|status` 手动拉取或查看。后续增装解释器/包统一走面板「运行环境」（chroot 内 apt/pip）。
消费入口：Termux 一键脚本安装成功后自动 ensure：`FLS_GO_CONTAINER=python|full|skip`（默认 python），容器根 `FLS_GO_PROOT_ROOT`（默认 `$HOME/.fls-go/proot`），已就绪不重复下载；下载经 `fls-go proot unpack-runtime` 全流校验后 `install-runtime` 原子落位，失败只提示不影响安装结果。Magisk/KernelSU 模块 `customize.sh` 在自带 `rootfs.tar.gz` 缺失或校验不过时按 `rootfs.json` 摘要从容器发布拉兜底副本，仍失败不中断刷入（面板「运行环境」可重试）。

加速源：脚本内部 GitHub 下载统一走 `scripts/lib/github-accel.sh`（install.sh 与模块 customize.sh 内嵌同字节副本，installer 测试防漂移）：先对目标 URL 做 16KiB 探测按延迟排序，依次尝试，sha256 不符视为该源失败继续；全部失败回退直连，`FLS_GO_ACCEL=off` 跳过镜像。拉取安装脚本自身的外层命令不套加速源。内置 5 源为 2026-12-30 本机实测（候选 16 个：gh-proxy.com、ghfast.top、ghproxy.net、ghproxy.homeboyc.cn、gh.monlor.com、gh-proxy.org、edgeone.gh-proxy.org、wget.la、fastgit.cc、cors.isteed.cc、mirror.houlang.cloud、ghfile.geekertao.top、hub.gitmirror.com、kkgithub.com、gh.llkk.cc、mirror.ghproxy.com；可用且内容一致仅 6 个，取吞吐前 5，wget.la 约 35 KB/s 落选）：`gh.monlor.com`（1.16 MB/s）、`gh-proxy.com`（0.90）、`edgeone.gh-proxy.org`（0.66）、`gh-proxy.org`（0.34）、`ghproxy.net`（0.16）。镜像仅负责传字节，正确性始终以锁定 sha256 为准；镜像时效性强，改表需重新实测并同步三处副本与文档。

## 基础离线管理

支持 Linux/Termux 匹配平台的离线包、user 模式和停止状态，默认 no-start。Linux 支持 systemd 主机上的 system 安装及 CLI 服务控制；由 systemd 托管的实例还可在 `/service` 面板执行受当前实例绑定的停止/重启。system 更新会先校验包与 schema，停止已确认的活动服务，执行更新事务并核验服务注册；成功后恢复更新前的活动状态。事务或服务状态无法确认时保持停止并保留恢复证据。管理器支持 GitHub Releases 的 `--repo OWNER/REPO` 在线安装/更新，默认选最高稳定版本；预发布需显式 `--channel prerelease`。在线下载仍以 SHA256SUMS 做完整性校验，不是发布签名。`--purge-data` 尚未交付。一键脚本负责在线下载、依赖安装与 PATH 配置。原生 Termux 只能安装 `termux_arm64` 包，不能安装 Linux ELF。

proot 是 Termux 和旧版 APP 的运行环境路线：面板本体仍按对应平台归档安装，proot 负责提供 Debian rootfs 及 Python 等脚本运行环境。原生 Android 模块 ZIP 走另一条路：面板本体仍是原生 Go 进程，但模块已随包附带锁定摘要的 Debian rootfs，可在面板「运行环境」页解包为 chroot，为任务脚本提供 Python 等解释器（见下文原生模块一节）。以下入口仍在开发，命令与参数可能随版本调整，`fls-go proot` 与 `fls-goctl proot` 接受相同参数。

D13 proot 控制入口仍在开发，仅适用于 Linux/Android。`install-runtime` 校验组装清单、ELF 架构和文件布局后，将 runtime 一次性原子安装到独立根 `runtime/`；目标冲突、活动 supervisor 或未知旧进程树均拒绝，不覆盖既有文件。`upgrade-runtime` 在 supervisor 停止后校验新 runtime，并用目录原子交换激活新版本，同时保留 `runtime.previous/`；升级日志可在中断后按 manifest 摘要恢复。`restore-runtime` 按指定目标摘要选择当前或上一版本，重复请求不反向交换；`discard-runtime-previous` 要求明确确认上一版本摘要，并先持久化移出回滚槽再清理。保留有上一版本时拒绝其他版本的升级，避免隐式覆盖回滚点；同一版本的升级重试只返回现状。上述操作不改写 `programs/` 或 `data-root/`。`prepare` 用现有离线发行包校验流程核验 `linux_<arch>` manifest 与两个 Go 二进制，再无覆盖发布到独立根 `programs/`。`supervise` 持有与维护操作相同的锁后才校验配置及 runtime；有未完成升级日志时拒绝启动，须先显式恢复。就绪检查确认 loopback healthz 返回同版本、有效实例身份及启动时间后才报 `running`。`status`/`stop` 使用私有 Unix socket 和 supervisor 锁；stop 必须提供 status 返回的原实例 ID。supervisor 中断后不会接管裸 PID，树释放未知时拒绝重启。

受管启动使用 `select-deployment` 与 `supervise-deployment`。前者停服后复验程序包和当前运行环境，并在私有 `control/deployment.json` 中保存当前部署、上一部署和面板监听地址。首次选择传 `--expected-deployment-sha256 none`，之后传原部署摘要。`deployment-status` 可在停服时核对当前组合。面板可以监听所有网卡；控制命令和就绪检查仍在本机运行。

`supervise-deployment` 在获取 supervisor 锁后重新检查持久选择和两个 manifest 摘要，不从 shell 配置读取程序路径。程序清单变化、runtime 已更新但选择尚未提交、未完成的 runtime 升级都会拒绝启动，不自动选新版本或回滚。`restore-deployment --deployment-sha256` 仅接受已保留的当前或上一部署，复验对应程序包后，在同一锁内恢复目标 runtime 并最后发布部署选择；重复指定同一目标不会反向交换。中断导致失配时保持停服，可重试原选择/目标恢复；缺失的程序包或 runtime 槽位不能凭部署记录重建。

`stop-current` 供编排层使用：由 Go 查询并捕获当前实例，只向该实例请求停止，最多等待30秒确认同一实例进程树释放；期间实例变更或原树状态不明会报错，不追停替代实例、不采用裸 PID。低层 `stop --instance` 仍保留。该入口不构成完整安装编排，后续维护操作仍独立获取锁并拒绝活动 supervisor。

`install-deployment` 先验证已组装的运行环境和完整 Linux 程序包，再停服更新；完成后运行 `supervise-deployment` 启动。省略访问选项会沿用原地址，首次安装默认 `0.0.0.0:5700`。传入 `--local` 只允许本机并保留端口；用 `--listen 0.0.0.0:5700` 恢复，或换成另一个端口。旧 PRoot 模块的 `install-module` 同样支持这两个选项。

安装必须显式指定 `--expected-deployment-sha256`：`none` 用于确认未选择部署的首次安装；原摘要用于绑定已知更新及其重试；`current` 表示本次调用在预检时捕获当前选择，供新的显式安装请求使用，随后仍会持锁复核。结果不确定时应保留原摘要并核对现场，不用 `current` 将旧请求重新绑定到已被其他请求替换的新部署。同目标重试会完整复验并复用既有程序，保留原回滚点；同名不同清单/损坏程序拒绝覆盖。保留有上一 runtime 时仍拒绝第三个不同版本，不隐式丢弃回滚槽；无部署选择且 runtime 不符的旧根也不会被自动接管。

编排失败的 JSON 包含 `stage`；可能已发布文件或切换 runtime 时返回 `unknown`，保留原选择和现场，不自动回滚、重启或清理数据。取消信号在阶段边界处理，文件树复制中的取消可能先完成当前原子发布；若 runtime 与原选择不符，受管启动仍拒绝，可用相同输入和原摘要重试完成，或显式按目标恢复。成功重试会同步程序父目录及 runtime 根，再发布选择，不把仅存在于缓存中的重命名当作持久成功。该命令只编排已解包来源；runtime 专用安全归档及 Android 模块 ZIP 入口见下文。

```sh
fls-goctl proot install-deployment --source-dir /path/to/runtime --archive /path/to/fls-go_VERSION_linux_arm64.tar.gz --checksums /path/to/SHA256SUMS --expected-deployment-sha256 current --json
fls-goctl proot deployment-status --json
fls-goctl proot supervise-deployment --json
```

Runtime 构建输入由 `packaging/proot/fetch-termux-sources.mjs`、`fetch-debian-rootfs.mjs` 和 `fetch-debian-apt.mjs` 获取并验证：Termux InRelease 固定密钥签名、包索引和包摘要；Debian 13 trixie-slim OCI 输入校验锁定的 manifest/config/layer 摘要及 diff ID；Debian APT 锁定 `20261123T000000Z` 快照，以 OCI rootfs 内的 Debian keyring 验证 InRelease，再校验 `Packages.xz` 和所选档位新增包的版本/摘要。基础 `python` 档请求 `ca-certificates tzdata python3 python3-pip python3-venv`，双架构各新增23包，`tzdata` 已由锁定 rootfs 提供。`all` 完整档沿用旧项目完整工具清单，再增加 `bash git curl wget unzip zip xz-utils tar procps iproute2 dnsutils build-essential pkg-config libffi-dev libssl-dev nodejs php-cli ruby perl lua5.4 default-jre-headless`；arm64/armhf 分别新增184/179包。

APT 锁为格式版本2，`profiles` 记录请求，`profile_packages` 选择各档闭包，共享 `packages` 保存精确版本和摘要。闭包绑定对应 rootfs manifest，由隔离状态目录内的 APT 求解，而非自行实现 Debian 依赖语义；生成工具 `resolve-debian-packages.mjs` 同时复验双架构和两档来源，只写新的候选锁文件，不覆盖现有锁。下载器在输出目录旁的 `.OUTPUT_BASENAME.download-cache` 按 SHA-256 缓存已校验材料，目录必须私有且归当前用户所有；重试会重新核验常规文件、大小和摘要，损坏缓存直接报错，不静默使用。网络错误最多尝试3次，单个 deb 上限64 MiB，支持完整档 JRE。

组装器复验来源和闭包后，在暂存 rootfs 内通过本地索引和预置 deb 执行 APT 安装，使用 `--no-download --no-remove --no-install-recommends`；只解包不算成功。批量安装等待上限为30分钟，其他 guest 命令仍为10分钟，给跨架构模拟下的包配置和证书触发器留出时间。deb maintainer scripts、配置和 triggers 会实际执行，发布前检查 `dpkg --audit`、`apt-get check`、锁定包的已配置状态和版本，以及固定148个根证书的 bundle 摘要。索引更新完成后才放入 deb，避免 OCI 的 `docker-clean` 钩子提前清空缓存。失败不发布目标目录。最终 APT 源仍固定为不可变 HTTPS 快照。

两档均创建 `/opt/fls-venv`，`/usr/local/bin/{python,python3,pip,pip3}` 使用 `exec` 包装入口，避免跨目录解释器软链接丢失 venv 定位；发布前实际核验默认入口的 `sys.prefix`、SSL 和 pip。完整档另外检查 Node crypto、PHP/Ruby SSL、Perl、Lua、Java、网络/归档工具、pkg-config，以及 C/C++ 实际编译和执行。APT 缓存的 deb 文件名将版本 epoch 的 `:` 编码为 `%3a`，与 APT 查找规则一致。旧 Python 面板的 Flask/APScheduler 等应用依赖不再预装，脚本第三方包由依赖管理入口安装。该 venv 属于当前 runtime，随槽位交换，不承诺其后安装的包跨 runtime 升级保留。

Runtime 输出包含 `runtime/rootfs`、`runtime/bin/proot`、`runtime/libexec/proot/loader` 和 `runtime/lib/`。构建需要 Linux/Android、Node.js、GNU `tar`、`ar`、`xz`、`gpgv` 和宿主 `apt-get`；Android 同架构组装使用暂存的 proot，其他情况需要宿主 `proot`，跨架构还需要 PATH 中的 `qemu-aarch64` 或 `qemu-arm`。目标目录的父目录必须已存在且目标本身不能存在：

```sh
work=$(mktemp -d)
node packaging/proot/fetch-termux-sources.mjs "$work/termux" aarch64
node packaging/proot/fetch-debian-rootfs.mjs "$work/debian" aarch64
node packaging/proot/fetch-debian-apt.mjs "$work/apt" aarch64 "$work/debian"
node packaging/proot/assemble-runtime.mjs "$work/runtime" aarch64 "$work/termux" "$work/debian" "$work/apt"
```

以上默认构建 `python` 档。完整档须在下载和组装命令末尾都指定 `all`，使用独立输出目录：

```sh
node packaging/proot/fetch-debian-apt.mjs "$work/apt-all" aarch64 "$work/debian" all
node packaging/proot/assemble-runtime.mjs "$work/runtime-all" aarch64 "$work/termux" "$work/debian" "$work/apt-all" all
```

armv7 将架构参数换为 `arm`，使用对应来源目录；已在 Termux arm64 通过宿主 proot/QEMU 完成两档安装和全部组装门禁，基础档101个、完整档257个已配置包，完整档包含明确的 C/C++ 编译和执行。这是跨架构模拟结果，不是 armv7 设备原生运行验收。

已组装的 runtime 可通过专用传输归档离线搬运，不使用普通发行包解包器，也不直接用 shell `tar` 展开载荷：

```sh
fls-goctl proot pack-runtime --source-dir "$work/runtime" --archive "$work/runtime.tar.gz" --architecture aarch64 --json
# 将上一步 sha256 经确认的渠道交给接收端，不能只信任归档旁可被一起替换的摘要。
fls-goctl proot unpack-runtime --archive "$work/runtime.tar.gz" --destination "$work/runtime-unpacked" --architecture aarch64 --archive-sha256 ORIGINAL_ARCHIVE_SHA256 --json
```

目标父目录须已存在、归当前用户所有且权限0700，目标不得存在。`pack-runtime` 的源目录也须私有，归档不能放在源树内；`unpack-runtime` 只发布新的 runtime 来源目录，不安装、停服、选择或启动部署。构建机按显式 `aarch64/arm/amd64` 校验目标 ELF，不要求与宿主架构相同，也不因此扩大运行入口支持的架构。解包后可把该目录交给 `install-deployment --source-dir`；不能在原 live runtime 上直接展开。

专用 TAR.GZ 只接受规范相对成员名、先出现的真实父目录、常规文件和受限软链接。保留 rootfs 的 guest 绝对链接和 libtalloc 别名，但拒绝沿任何链接写入、相对链接越界、重复成员、hardlink、设备、FIFO、稀疏/扩展属性等元数据；PAX 只允许长路径与长链接目标。支持 Debian dpkg 元数据文件名中的合法冒号，宿主绑定路径仍保持原限制。目录须保留所有者读写执行权限；传输不恢复宿主 UID/GID，清除 setuid/setgid，保留普通权限、sticky 位及常规文件时间，原始 runtime 不被修改。该权限收敛仅属于新传输路径，没有改变既有直接目录安装策略。

压缩上限1 GiB、展开 TAR 流上限2 GiB、单文件上限512 MiB、最多100000个可见成员，路径及链接目标各最多4096字节。要求完整 gzip CRC/长度、唯一压缩成员、无 TAR 结束后的内容或压缩流后的附加字节，完整归档 SHA-256、runtime 清单及布局/ELF 校验全部通过后，才同步并无覆盖原子发布。SHA-256 校验完整压缩字节，不是可信签名；原 manifest 摘要仍只代表清单身份。失败/取消清除本次暂存；发布后的目录同步失败返回 `unknown`，不得当作未发生而覆盖重试，应保留现场并核对目标。

该传输路径已用既有 arm64 基础档和 armv7 完整档完成真实往返，21571个常规文件逐字节摘要一致、2647条链接目标保持，特权位清除及sticky位保留；解包后的arm64来源已通过受管安装且数据哨兵不变。最终CLI在实际解包期间收到SIGTERM后返回取消、不发布目标且清理暂存。没有重组装APT或重跑语言门禁；armv7传输验证不等于原生运行验收。

#### 离线 Android 模块

`pack-module` 使用严格校验的完整 `termux_arm64` 和 `linux_arm64` 程序包目录，以及已确认摘要的 runtime 传输归档。两个程序包除平台与平台文件外的身份、Web、schema 和工具链必须一致；独立 bootstrap 必须与 Android 完整包内 `fls-goctl` 完全一致。目前只支持 arm64，不扩大平台矩阵或宣布正式支持。

```sh
fls-goctl proot pack-module --native-package-dir /path/to/fls-go_VERSION_termux_arm64 --package-dir /path/to/fls-go_VERSION_linux_arm64 --archive "$work/runtime.tar.gz" --archive-sha256 ORIGINAL_ARCHIVE_SHA256 --destination "$work/fls-go-module.zip" --json
fls-goctl proot inspect-module --archive "$work/fls-go-module.zip" --json
```

模块 manifest 格式版本2记录11个载荷文件。ZIP 共12个成员：10个平铺普通文件（manifest、模块属性、四个生命周期脚本、bootstrap、两个完整程序包归档和 runtime 归档），以及固定的 `META-INF/com/google/android/update-binary` 和 `updater-script` 安装入口；其他嵌套路径一律拒绝。载荷 SHA-256、大小、固定模式、唯一成员及 JSON 形状全部校验；脚本、安装入口与模块属性必须匹配内置模板，程序包仍走原严格发行包校验，runtime 仍走受限 TAR.GZ 解包和 ELF/清单复验。ZIP 压缩及展开外层总量上限1.5 GiB，runtime 内层限额不变；输出父目录须私有，已有 ZIP 不覆盖。`inspect-module` 不执行载荷或修改独立根。摘要仅证明一致性，不构成发行签名；实际发行输入仍须通过干净 tag/源码构建门禁，不能用本地候选包冒充发行包。

模块由 Magisk/KernelSU App 安装，不支持恢复环境刷入。`customize.sh` 仅流式提取固定名 bootstrap，再由 Go 完整校验 ZIP；与 installer 执行的 `customize.sh` 一样，首次 bootstrap 的执行信任来自所选择的 ZIP，不能把执行后的自校验当作执行前认证。Go 用 `/proc/self/exe` 校验当前执行 inode 属于该完整 Android 包。暂存在私有模块目录，不放入独立 runtime/data 根，也不由 shell 展开 rootfs。

以上 PRoot 模块不兼容旧 `/data/adb/fls-a.sh` 命令，也不会自动接管旧 `/data/fls/project`、`/data/fls/runtime`。旧配置、脚本和日志应先通过旧版支持的导出/备份流程另行保存，再按新版导入能力处理；旧模块回执、投递和诊断历史不会转成新版原生历史。当前模块载荷仅提供 Android arm64；旧版 armv7 模块不能原位升级到该载荷。

**原生模块另走独立路径**：`android_module_arm64` 是实验性 Magisk / KernelSU ZIP，直接运行 Android ARM64（aarch64）Go 程序，不需要 PRoot 或 Termux。模块 ZIP 随包附带固定 SHA-256 的 Debian arm64 rootfs 归档（`rootfs.tar.gz` + `rootfs.json`，摘要锁定在 `packaging/proot/debian-rootfs.lock.json`）：面板以 root 运行，可在「运行环境」页把归档校验后解包到 `/data/linux/fls-go`，随后一键安装 Python、Bash、Node.js 等解释器（chroot 内 apt），任务脚本自动经 chroot 调用。重启后 service.sh 自动补挂载；模块升级保留数据，rootfs 版本变化时面板提示重建并按记录重装解释器。未安装运行环境时行为与旧版一致（仅 Android 原生 sh 与自备解释器）。通过管理器安装后重启，访问 `http://127.0.0.1:5700/`，先停用占用此端口的旧服务。模块 `module.prop` 声明了 `updateJson=https://raw.githubusercontent.com/liyw0205/fls-go/main/version.json`，Magisk / KernelSU 管理器可据此提示模块更新；发布新版本时必须同步更新仓库根目录 `version.json`（`version`、`versionCode` 取模块包的版本与 epoch，`zipUrl` 指向该 Release 的 `fls-go_<version>_android_module_arm64.zip`，`changelog` 指向 Release 附件 `RELEASES.md`），并保持与 `tests/release.test.mjs` 的契约校验一致。数据和日志保存在 `/data/adb/fls-go-native`，不自动迁移旧模块数据。下文 `proot install-module` 不适用于此 ZIP。Windows 和 Docker 部署已取消，不再提供对应安装说明。

`install-module` 复用受管安装编排，校验完成后将原部署摘要、监听参数及原 ZIP 摘要保存在私有 pending 回执，最后才发布模块文件与 installed 回执并解除 pending。成功仍停服，不自动回滚或启动。中断后使用相同 ZIP、模块目录、独立根和监听参数重试；`current` 重试复用 pending 中原摘要，不重新绑定当时现状。pending 时拒绝启动/状态，但经过回执及执行身份校验的 `module-stop` 仍可停止原实例。不得删除 pending 后盲目重发或换包覆盖；独立根恢复仍使用前文显式部署/runtime 命令。

```sh
# 隔离验证可显式换根；实际 installer 使用 /data/adb/fls-go。
fls-goctl proot install-module --archive /path/to/module.zip --module-dir /path/to/private-module --root /path/to/independent-root --expected-deployment-sha256 current --json
/path/to/private-module/fls-goctl proot module-status --module-dir /path/to/private-module --json
```

`service.sh` 通过安装回执绑定独立根，调用 `module-supervise`；`action.sh` 默认显示状态，命令行参数 `start` 为前台监管、`stop` 为原实例停服。`uninstall.sh` 只调用 `module-stop`，不删除独立 runtime、程序、回滚证据或用户数据。安装成功不保留两层归档及暂存副本；保留原 ZIP 供明确重试。干净源码构建的 dev.9003/dev.9004 候选包已在 Termux arm64 隔离根完成 ZIP 校验、安装/升级、health ready、action 启停、pending 后 SIGTERM 与同 ZIP 恢复、卸载停服和数据哨兵保留；首次监管失败暴露的空输出句柄已修复并复验。候选不是发行包；Magisk/KernelSU App 安装及 `/data/adb` 开机、升级/恢复原生验收仍待完成，Termux 验证不代替后者。

以上只生成并原子发布 runtime 文件树。首次安装时可将它一次性原子复制到 Android 独立根；该操作拒绝覆盖：

```sh
fls-goctl proot install-runtime --source-dir "$work/runtime" --root /data/adb/fls-go --json
```

Runtime 清单仍为格式版本2，记录 APT snapshot、签名摘要、包来源和最终 bundle 摘要，以及组装脚本摘要、`python`/`all` 档标记和全部已配置包的版本清单。完整档清单 arm64 约87 KiB、armv7 约85 KiB，需要使用支持128 KiB清单上限的新 `fls-goctl`；原64 KiB上限的旧 CLI 会拒绝它，须先更新管理程序。构建逻辑变更会改变清单身份，避免相同包版本的修正版被当作同版本重试跳过；脚本摘要不等于最终文件树校验或可信签名。安装入口会拒绝旧格式或缺少 CA bundle 的输入。更新使用显式命令：

```sh
fls-goctl proot upgrade-runtime --source-dir "$work/runtime-next" --root /data/adb/fls-go --json
fls-goctl proot runtime-status --root /data/adb/fls-go --json
fls-goctl proot recover-runtime --root /data/adb/fls-go --json
fls-goctl proot restore-runtime --runtime-sha256 TARGET_MANIFEST_SHA256 --root /data/adb/fls-go --json
fls-goctl proot discard-runtime-previous --previous-sha256 PREVIOUS_MANIFEST_SHA256 --root /data/adb/fls-go --json
```

`runtime-status` 在 supervisor 停止后读取槽位，返回 `runtime_sha256`、`previous_runtime_sha256` 和 `recovery_required`，不修改升级日志或槽位。两个摘要是各槽位 `manifest.json` 原始字节的 SHA-256，用来绑定选择/清理目标，不代表整棵 runtime 树的校验或可信签名。发现未完成升级时执行 `recover-runtime`：交换尚未发生则保留原版本并取消候选；已交换则补齐上一版本保留；身份不符则拒绝修改并保留现场。该命令不启动服务，可重复调用。回滚时指定查询到的上一版本摘要；要切回则明确指定另一摘要，不能通过重复同一回滚命令反向切换。清理上一版本不可逆，执行前应确认不再需要回滚；过期摘要不允许清理后来创建的回滚槽。

组装器已实现多层 OCI rootfs 的 whiteout 合并语义：`.wh.<名称>` 删除同名条目、目录内 `.wh..wh..opq` 不透明标记先清空该目录既有内容再由本层回填、解包后剥除全部标记文件；锚点文件（archive keyring、dpkg status）按 OCI 顺序探测，取最上层提供该成员的一层（各层摘要已被锁文件钉死，探测不受网络内容影响）。当前锁定的镜像仍是单层 trixie-slim，行为与既往一致；真实多层来源的端到端组装待更换镜像时在干净主机续验，单元与合成层测试见 `tests/proot-sources.test.mjs`。此前锁定的 arm64 runtime 在 Termux Android 独立测试根中启动 Linux `fls-go` 并通过 `/healthz` 的证据沿用；直接 shell 烟测须避免继承 Termux 注入的 `LD_PRELOAD`，`fls-goctl` 的受管启动使用显式环境列表。arm64 基础档记录全部101个已配置包，经 CLI 安装/实际升级后，默认 Python 入口的 venv/SSL，以及本地 wheel 的 pip 安装、导入、卸载和依赖检查通过。arm64 完整档记录262个已配置包，通过组装门禁和新 CLI 实际安装，安装后 Node crypto、Java 21、C/C++ 编译运行通过。两档产物与干净提交构建的两个本地候选程序包已完成受管启动、成对回退/切回及重复恢复、失配拒绝、同实例停止和数据哨兵保留联验，并修复了当前平铺 healthz 响应的解析错误。受管安装编排的首次安装、运行中升级/取消及原摘要重试、同名冲突/过期请求预检失败不停服、共享锁、保留回滚槽、预检原实例绑定及监听地址保留均已有验证；本次只续验上文新增传输归档边界，不重复这些门禁。候选包只供联验，不是发行物。以上不等于安装到 `/data/adb` 或 Magisk/KernelSU 原生验收；runtime 归档、模块载荷清单、生命周期模板及离线模块 ZIP 均已实现，模块 App 安装和原生开机、升级/恢复验收仍待完成。

准备程序和 runtime 后，最后显式提交部署选择，再用受管入口启动。以下摘要分别取自 `runtime-status` 和原 `deployment-status`；首次选择用 `none`，更新时必须换成原部署摘要：

```sh
fls-goctl proot select-deployment --program-dir /data/adb/fls-go/programs/fls-go_VERSION_linux_arm64 --runtime-sha256 RUNTIME_MANIFEST_SHA256 --expected-deployment-sha256 none --listen 127.0.0.1:5700 --json
fls-goctl proot deployment-status --json
fls-goctl proot supervise-deployment --json
# 在另一终端停止当前实例，确认释放后再执行维护。
fls-goctl proot stop-current --json
fls-goctl proot restore-deployment --deployment-sha256 ORIGINAL_DEPLOYMENT_SHA256 --json
```

下列手工 `supervise` 入口不读取部署选择，仍可用于显式路径调试；受管部署应使用上面的 `supervise-deployment`：

```sh
fls-goctl proot prepare --archive /path/to/fls-go_VERSION_linux_arm64.tar.gz --checksums /path/to/SHA256SUMS --json
fls-goctl proot supervise --program-dir /data/adb/fls-go/programs/fls-go_VERSION_linux_arm64 --json
fls-goctl proot status --json
fls-goctl proot stop --instance INSTANCE_ID --json
```

先从确认的来源取得同一发行的完整包及 SHA256SUMS。解包目录必须保留 `fls-go_VERSION_TARGET` 名称，含双程序、manifest、使用说明和第三方许可说明。包内自证与 SHA256SUMS 是完整性校验，不是可信签名。

```sh
./fls-goctl install --user --package-dir "$PWD" --data-dir "$HOME/.local/share/fls-go-test" --no-start --json
fls-goctl update --user --archive /path/to/fls-go_VERSION_TARGET.tar.gz --checksums /path/to/SHA256SUMS --no-start --yes --json
fls-goctl update --user --repo liyw0205/fls-go --channel stable --no-start --yes --json
fls-goctl update --user --repo liyw0205/fls-go --version v1.2.3-rc.1 --channel prerelease --no-start --yes --json
fls-goctl uninstall --user --yes --json
```

在线 `--version` 可省略、使用 `latest`，或指定 `vMAJOR.MINOR.PATCH[-dev.N|-rc.N]`。省略 `--channel` 等同 `stable`；预发布必须显式使用 `--channel prerelease`。只接受 GitHub `OWNER/REPO`，选择非草稿 Release 和当前平台精确资产；下载大小受限，SHA256SUMS 与包内 manifest、二进制身份及 schema 必须全部通过既有验证。校验失败不会停止服务或触碰安装目录。校验和来自同一 Release，不等于可信签名。

Linux system 模式固定使用 `/opt/fls-go`、`/var/lib/fls-go` 和 `/usr/local/bin`，仅支持 systemd。必须从普通账户经 `sudo` 执行，以校验调用者并将其作为非 root 服务身份；安装会注册并启用 `fls-go.service`，但不会立即启动。服务账号只写运行数据目录，程序目录和 systemd unit 保持 root 管理。system 安装/更新示例：

```sh
sudo ./fls-goctl install --system --package-dir "$PWD" --no-start --json
sudo ./fls-goctl update --system --archive /path/to/fls-go_VERSION_TARGET.tar.gz --checksums /path/to/SHA256SUMS --no-start --yes --json
./fls-goctl service status --json
sudo ./fls-goctl service start
sudo ./fls-goctl service stop
sudo ./fls-goctl service restart
sudo ./fls-goctl service uninstall
sudo ./fls-goctl uninstall --system --yes --json
```

`service status` 为只读查询；变更动作需要 Linux root。Linux 会核对 unit 目录与文件归 root 所有、权限安全、有效命令、运行用户/组、工作目录及 drop-in。服务卸载只移除已验证的服务；系统程序卸载会先卸载服务再移除程序入口，保留运行数据。`/service` 面板提供托管服务的停止和重启。system 模式的离线包更新会协调受管理服务；user 模式更新不会停止任意前台进程，活动实例锁仍会拒绝更新。

受 systemd 托管的运行实例在认证后的 `GET /api/v1/service/control` 返回是否可控、托管模式和当前 `instance_id`。`POST /api/v1/service/control` 接受 `{"action":"stop|restart","instance_id":"..."}`，同时要求 `X-Request-ID`、`Idempotency-Key`，Cookie 会话还要求 CSRF；实例 ID 不匹配时拒绝执行。成功响应为 `202`，附 `service.control` 操作回执，初始状态为 `accepted`，只表示控制请求已持久接收，不表示停止已完成或重启后的实例已就绪。restart 由 systemd 的恢复策略执行；若进程在完成响应前退出，重启恢复会把未完成回执改为 `unknown`，不会自动重放控制动作。Web `/service` 在发送前保存原请求，只允许一个未决控制意图，未知结果须查询原回执，不得换幂等键重试。普通前台进程或不支持的系统服务管理器只读返回 `available:false`，不提供控制动作。

示例的 VERSION/TARGET 与路径必须替换为实际匹配本机的资产。更新与卸载都从安装根外的已核验管理器执行，不修改 PATH。Linux 管理器默认入口为 `$HOME/.local/bin`，Termux 为 `$PREFIX/bin`；脚本可按权限选择 Linux PATH 目录，通过 `FLS_GO_BIN_DIR` 传给管理器。旧安装自动保留入口及数据绑定，不静默更改数据目录。一键脚本仅在需要时为新 Shell 幂等补充 PATH；system 安装不会在安装时立即启动服务，自动启动配置会在系统启动时生效。

程序位于 Linux `$HOME/.local/lib/fls-go/current`；JSON 的 `program_dir`、`data_dir` 返回准确位置。数据根与程序根不得重叠；安装只接受空数据根或此安装之前保留的归属目录，不导入旧实例。安装后直接运行 `program_dir` 中的服务或 Unix 入口：

```sh
fls-go serve --listen 127.0.0.1:5700
```

更新须有严格更高的 SemVer，保留数据并替换双程序，不允许普通同版本替换或降级。安装锁与实例锁不可取得时拒绝操作；不要删除锁文件来绕过占用。已有无归属同名入口、篡改后的程序或链接路径不会被覆盖。

跨 schema 更新须使用已核验的新包内、安装根外的 `fls-goctl`。管理器要求包的 schema 范围与自身一致，并只读检查已有 SQLite header；不兼容或未决数据库 journal 会在替换前拒绝。旧版本管理器不能直接安装 schema 范围不同的新包。真正的完整性、迁移账本与密钥核对在服务启动时完成；当前只提供检查点的隔离数据库恢复，不提供程序降级或完整在线回滚。

`--dry-run` 验证版本和路径但不写目录，不停止或启动服务；JSON 有 `dry_run:true`。更新与卸载需要 `--yes`，该参数不绕过任何校验。更新使用同文件系统原子目录交换。

未完成事务保留 `journal.json`，阻止服务启动。用同一合法输入重试时先核对旧/新文件并恢复；已提交事务只完成清理，不重复替换。损坏或歧义日志返回 unknown，不盲删。失败准备目录与安装归属资料保留供排查，默认卸载移除 current 程序和注册入口、保留全部运行数据，不删除用户解释器。

退出码：0 确认完成；2 参数或确认错误；3 包或归属校验失败；4 不支持；5 权限失败；6 占用或状态未知；7 事务/恢复失败。可移植业务备份与隔离恢复已实现，平台原生验收按路线图跟踪。

SQLite 文件为运行根内的 `data/panel.sqlite`，不是安装程序目录。初次启动创建空设置，后续启动保留设置并核对迁移 checksum；不读取旧 JSON 或旧数据库。运行根、数据库目录与文件应保持私有权限；坏库或新于当前程序的 schema 会拒绝启动，需保留原文件后诊断，不应删除数据库来消除错误。当前不启用 WAL，不提供设置业务 API。

当前源码 schema 为30。schema30 在首次配置状态中增加 Bot `configured` 证据（Bot 类型/修订、有效绑定 ID、原成功身份检测 Job ID/version），与向导 revision 和原请求回执同事务提交；保留既有通知证据、Bot 密文/绑定/旧状态，绑定撤销或 Bot 改配不删除历史证据。schema29 增加三适配器通知目标并保留原渠道密文/引用/投递状态。schema25 在原向导状态中增加通知 `configured` 及渠道/成功测试版本证据；schema24 保存系统事件和来源登录失败/锁定状态，保留原 Run 事件密文及 Job 关联。schema24 到25与 schema23 到24的独立程序升级和强制重启联验已通过。schema23 保存不可变运行通知策略及加密事件证据，只有一次性 Job 关联，不维护第二套发送状态；schema22 保存默认通知策略修订及成员变更触发器。schema21 保存不可变的旧运行日志证据及历史绑定表，供显式日志迁移与认证下载读取。schema20 的旧运行历史主体归属和原 `runs.log_id` 快照保持不变。历史导入已完成定向与真实联验，不创建虚构的 Operation、日志或运行占位。schema19 保存不可变的任务配置写入原绑定，不随任务删除或文件暂存证据清理而丢失。schema18 保存文件写入意图与路径占用，schema17 追加合集归属修订触发器，schema16 保存调度快照，schema15 保存重试快照。schema14 新增不可变的 Run 随机延迟快照；旧执行的延迟快照保持 null，不猜测或重抽历史值。schema13 新增超时快照及停止原因；旧执行的超时快照保持 null，停止原因保持空，不按当前设置猜测历史，也不改写原 Operation 结果。schema12 追加不可变的原操作与执行绑定，不猜测旧执行的认证主体；schema11 追加首次配置步骤状态表，schema10 新增按主体隔离的面板收藏表和索引。schema9 新增账户版本、用户名约束与显式迁移审计，保留操作确认、作业主体、持久输入及原操作映射、原请求回执、认证凭证与会话、TOTP 与登录挑战、通知策略/代码/发送状态及持久冷却、业务关系、稳定键、引用与分页索引。

密钥仅存于同一运行根的 `secrets/instance.key`，不写入 SQLite；TOTP、通知代码摘要与历史、变量、任务环境、代理密码、通知秘密、业务通知正文及预览令牌载荷使用版本化 AES-256-GCM 密文。资源、身份与字段作为认证数据，密文不能在字段或实例间直接搬用。POSIX 使用私有权限。绑定后丢失、损坏或不匹配的密钥会拒绝启动，不会自动重建；诊断时保留原数据库与原密钥。普通卸载保留密钥及数据库；这些存储能力不等于对应业务 API 已交付。

## 旧数据与文件导入

目标管理员须已初始化，目标服务停止；源实例也建议停止，避免文件变动使原预览失效。默认导入仅处理 JSON 数据及路径引用，文件迁移须显式启用：

```sh
fls-go import-legacy --source-dir OLD_FLS_ROOT --data-dir FLS_GO_DATA_DIR --include-scripts
fls-go import-legacy --source-dir OLD_FLS_ROOT --data-dir FLS_GO_DATA_DIR --include-scripts --apply
```

输出 `scripts` 包含独立源摘要、文件状态、已复制/相同/冲突/待处理数量及跳过路径。相同内容不重写，冲突、不安全目标及不可移植路径不覆盖；脚本内容按原字节保存，支持空文件和二进制，不改写内部绝对路径。仅复制常规文件和所需父目录，不保留空目录或跟随链接；最多扫描10000项，复制总量最多512 MiB。源始终只读，POSIX 目标新文件权限为0600或保留源所有者执行位的0700。

JSON 数据仍先单事务提交，文件随后按独立账本逐项复制和无覆盖原子移动，两阶段不承诺整体回滚。失败命令返回非零并保留 JSON 报告，`applied` 可能表明 JSON 数据已提交，须分别检查 `scripts.applied/pending/files`。未决文件阶段阻止服务启动；使用原源目录及同样的 `--include-scripts --apply` 显式恢复，不自动复制变更后的源。暂存/目标内容及身份证据不一致时保留现场，不按临时文件名删除未知文件。重复完成的同源文件导入返回 `scripts.already_run:true`，不重新复制或恢复后来被用户改删的文件。启动服务前核对所有冲突及其任务引用。当前 Termux 环境已完成定向与真实 CLI 验证。

旧运行日志须单独显式启用，可与 `--include-scripts` 组合：

```sh
fls-go import-legacy --source-dir OLD_FLS_ROOT --data-dir FLS_GO_DATA_DIR --include-logs
fls-go import-legacy --source-dir OLD_FLS_ROOT --data-dir FLS_GO_DATA_DIR --include-logs --apply
```

只迁移 `task_history.json` 明确引用的源 `log/` 常规文件，不扫描或复制无引用、安装或调试日志。相对叶名及旧 `log/` 引用可映射，旧绝对路径引用只重定位到固定源日志根，不读取其他目录。共享文件只复制一次、绑定多条历史，保留完整日志而非推断单次重试片段；空文件和二进制按原字节保存。叶名须可移植且不超过255字节，最多10000个日志、合计512 MiB。缺失、链接/特殊文件、非法引用、来源不匹配和目标冲突均报告，不覆盖已有文件或创建虚假下载链接。POSIX 新日志权限0600。

输出 `logs` 有独立摘要、逐文件状态及 `references` 映射意图，`applied:true` 才表示本阶段完成；相同内容的私有目标可绑定，已完成的同源阶段返回 `already_run:true`，不恢复后来被用户改删的文件。日志阶段在 JSON 和可选脚本阶段之后独立执行，不承诺整体回滚；日志证据、历史绑定与阶段完成同事务提交。失败保留已发布文件、回滚未提交绑定并返回非零，未决阻止服务启动；使用原源目录、原 JSON 和相同标志显式恢复。源 JSON 摘要须与原历史归属一致，变更后的源不猜测旧历史的日志归属；原 JSON 不变时可补入原先缺失的日志，再次显式导入。

schema21 以不可变绑定向历史列表、详情、CSV、仪表盘及现有认证下载提供日志 ID，不改写 `runs.log_id` 快照，不创建 Operation、进程或历史开始时间。真实绑定日志在开始时间缺失时也可下载；下载核对原文件身份、内容摘要和长度，原位内容变化或同内容文件替换均拒绝。旧 schema20 实例升级、CLI 预览/应用/重放及真实 HTTP 认证下载联验已通过。

### 运行设置迁移

默认 JSON 导入不改变运行设置，须显式启用，可与两个文件标志组合：

```sh
fls-go import-legacy --source-dir OLD_FLS_ROOT --data-dir FLS_GO_DATA_DIR --include-settings
fls-go import-legacy --source-dir OLD_FLS_ROOT --data-dir FLS_GO_DATA_DIR --include-settings --apply
```

| `data/config.json` 字段 | 可迁移原整数范围 | 生效位置 |
| --- | --- | --- |
| `timezone_offset_hours` | -23..23 | 时间 API 与 Cron 时区 |
| `panel_time_offset_seconds` | 0..9223372036 | 时间 API 与 Cron 虚拟时钟；不重构历史时间 |
| `task_timeout_seconds` | 0..9223372036 | 新执行的超时快照，0关闭 |
| `random_delay_seconds` | 0..120 | 使用默认延迟策略的新执行 |
| `task_types` | 必须是完整支持类型名到布尔值的对象 | 逐扩展名允许运行开关，写入面板设置 `enabled_types` |

不猜缺失字段的默认值，不把字符串、浮点、布尔或 null 强制转为整数，不截断越界值；旧版时间校准保存非负偏移，负值不迁移。`task_types` 必须含11个受支持名称（py/sh/js/ts/ps1/bat/php/rb/pl/lua/jar）及布尔值，不接受未知类型或部分映射；新设置已有 `enabled_types` 时冲突项不覆盖。已有目标字段无论是否等于源值都不覆盖：相等报告 `identical`，不同或无效目标报告 `conflict`。主题、端口、日志策略、运行器类型、在线源、Bot 及认证秘密不由设置阶段迁移；通知渠道和默认策略仍由已有 JSON 阶段处理。所有新增设置字段一次更新，只递增一次修订；原有其他 JSON 字段保留。重复键或不安全源拒绝迁移。

设置与独立的 `settings_complete` 完成账本同事务提交，失败保留原设置，未提交的设置不会留下完成记录。JSON、设置、脚本、日志依次按各自阶段提交，不承诺整体回滚；设置失败时后续文件阶段不执行，JSON 可能已成功，须核对完整报告。检查 `settings.applied/pending/imported/identical/conflicts/invalid/excluded` 及 `keys_before/keys_after/revision_before/revision_after`。同源完成阶段返回 `already_run:true`，修订与计数保留原完成证据，不恢复用户后来的修改。旧 JSON 已导入后可单独启用设置标志；原 JSON 摘要算法、schema20 历史归属和 schema21 日志绑定均不变。

### 其他旧数据策略

CLI 默认输出 `inventory`，只检查固定已知路径，不递归搜寻其他目录。每项包含 `path/policy/reason/state/unit/source_count`，可读 JSON 另带源摘要；数量是源文件的结构计数，不等于有效或已导入条数。列表计条目、作业映射计键、单一状态计快照，回执目录仅计直接常规 JSON 文件，路径元数据只计路径存在，不读取签名回执内容或验证其业务真实性。缺失报告0，损坏、不安全、变化或超限报告 null 与诊断，不能当成空历史。JSON 文件最多32 MiB、最多100000条/字段，回执目录最多100000项；不安全的非迁移文件只报告，不因此覆盖或丢弃原文件。

| 旧数据类别 | 处理策略 |
| --- | --- |
| 合集、任务、全局变量、运行历史、代理/通知配置 | 复用已有 JSON 导入；运行设置、脚本和引用日志须显式启用 |
| 通知投递、代理诊断、脚本调试 | 只读计数保留；不虚构新版投递/诊断回执，不接管旧进程 |
| 脚本拉取/仓库拉取/文件导入/重命名、依赖与在线安装作业 | 只读计数保留；不继续旧文件发布或安装、不复制相关非运行日志 |
| 在线刷新/任务关联/任务导入记录、刷新失败明细 | 只读计数保留；不重放旧刷新或任务创建，不把失败明细当作成功回执 |
| 在线脚本缓存、调度状态、配置应用状态及诊断索引 | 只读计数保留；缓存与调度由新版重建，不继承旧重载结论 |
| 业务签名回执、备份作业、备份/恢复请求及发布账本、面板控制请求 | 只盘点文件或映射数量；不搬用旧签名、恢复归档或执行控制动作 |
| 专用秘密文件、会话、实例身份、PID/锁、源码维护门禁、历史索引和备份目录 | 只检查路径元数据，不读内容或复制；配置中的认证秘密不导入或输出，新认证与实例身份独立初始化 |

`inventory.target_before/target_after` 是本次 CLI 操作前后各自的一次实际数据库数量快照，包括任务、合集、历史、配置项及已绑定日志；它们不是预计条数或旧任务的累计运行次数。应结合 JSON 的导入与跳过计数、可选阶段报告核对，不把 `not_migrated` 项计为迁移成功。重放也重新盘点当前源，但不改变原 JSON 摘要算法；源盘点与实际 JSON 导入摘要不同时返回非零并保留报告，不能用两次不同源快照声称数量已对齐。设置与文件阶段仍以各自的完成状态为准。

## 操作回执

以下 GET 接口需要现有 Cookie 或 Bearer 会话，仅返回当前认证主体的记录；不需要 CSRF，也不执行或重新发送操作。

| 路径 | 返回 |
| --- | --- |
| `/api/v1/operations/{id}` | 原操作、结果快照、版本和追加事件 |
| `/api/v1/operations/by-request/{request_id}` | 原请求或持久别名所对应的同一回执 |

`request_id` 为32位小写十六进制，和幂等键可以不同；响应外层 `request_id` 及 `X-Request-ID` 为查询引用，回执内 `request_id` 始终保留首次请求。响应带 `Cache-Control: no-store`。其他主体或不存在的记录返回404；格式错误返回400；存储故障或证据超限返回503，不泄漏数据库内部错误。

回执结果不是当前资源视图。重启后 prepared/accepted/running 变为 `unknown`，查询仍返回200，不把 unknown 当成功或自动重跑。回执和请求映射各限4096条，事件限128条并预留恢复位；不自动淘汰受保护证据。已有库升级保留旧回执/事件/版本，旧幂等键回填为原请求引用。任务事务和批量作业使用这些回执；任务预览、单次确认和批量 reconcile 已实现。

清理设置保留原 `history_days`，可选新增 `receipt_days`（0..3650天，默认0关闭）。活动配额分别显示 operations 和请求映射的用量；每小时清理仅把超期、最终成功、无别名且不被确认/Run/Job/脚本文件账本引用的回执标记为已归档，从活动计数中释放名额。原 Operation、事件与请求映射永久保留，因此仍可查询并防止重放，归档不会缩小 SQLite 文件或删除审计证据。若所有记录仍有关联或不是成功终态，容量满时不会强制删行；需要人工处理保留策略和受保护引用。

## 任务与作业 API

### 操作预览

`POST /api/v1/operations/preview` 使用现有 Cookie 或 Bearer 会话，Cookie 写请求还须通过同源与 CSRF 校验。请求包含 `kind`、`targets`、`revisions`、`versions` 和 `options`。当前任务类注册 `tasks.create`、`tasks.update`、`tasks.delete`、`tasks.copy`、`tasks.enabled`、`tasks.pinned` 与 `tasks.bulk`；文件类 `scripts.create/scripts.update/tasks.config.update` 见上方摘要预览，合集类见上方五种写入，未注册动作返回409，不会产生令牌。

返回预览项、脱敏影响、精确意图摘要、一次性确认令牌和两分钟过期时间。批量输入按真实执行器规则合并重复目标，逐项提供 `can_apply` 和失败码；不可执行项不会产生对应业务变更，但会由有界作业留下分项失败记录，令牌仍绑定完整批量意图。令牌认证绑定认证主体和当前实例密钥，SQLite 仅保存意图摘要与消费映射，最多4096条；只清理未消费过期项，已消费证据不可变更或删除。

任务写接口接受可选 `confirmation_token`。消费与操作/作业认领及数据库业务写入在同一事务完成；校验或业务操作失败会回滚消费，原同键同意图重放返回原回执且不重复执行。换键、意图、主体或实例不匹配会返回409 `confirmation_required`。任务版本、引用和占用状态仍在实际写事务中重验。为兼容旧客户端，不提供令牌时现有写入行为不变；这不是强制所有写入都须确认的权限边界。

以下接口需要 Cookie 或 Bearer 会话；写请求必须带32位小写十六进制 `X-Request-ID` 和 `Idempotency-Key`，Cookie 写请求还需同源 `X-CSRF-Token`。JSON 请求拒绝重复键、未知字段及超大正文；同键同意图返回原结果，异意图返回409。

| 方法/路径 | 输入与返回 |
| --- | --- |
| GET `/api/v1/tasks` | page/page_size（最多100）、q、collection_id、enabled=true/false；分页任务 |
| GET `/api/v1/tasks/{id}` | 当前任务快照，环境只返回 env_set |
| POST `/api/v1/tasks` | name、command 及可编辑字段；可选 confirmation_token；201，操作回执含 result.task |
| PUT `/api/v1/tasks/{id}` | revision、完整字段及可选 confirmation_token；env 缺省保留，空对象清除 |
| DELETE `/api/v1/tasks/{id}` | revision、可选 confirmation_token；拒绝未释放执行，保留历史和日志 |
| POST `/api/v1/tasks/{id}/copy` | revision、可选 name/confirmation_token；新任务与重新加密环境 |
| POST `/api/v1/tasks/{id}/enabled`、`/pinned` | revision、显式 enabled/pinned 布尔值、可选 confirmation_token |
| POST `/api/v1/tasks/bulk` | action、items[{id,revision}]（最多100），move/remove 另需 collection_id，可选 confirmation_token；202，操作与作业 |
| GET `/api/v1/settings/time` | 只读返回设置修订号、时区偏移和面板时间偏移，不暴露其余设置 |
| GET/PUT `/api/v1/settings/panel` | 读取完整面板配置；按 revision 原子更新时区、校准、全局超时、默认延迟和运行容量，写入返回原操作回执 |
| GET `/api/v1/scheduler` | 当前有效计划、修订、下次虚拟/真实时间及重载/触发诊断 |
| POST `/api/v1/scheduler/reload` | expected_config_revision；202，提交有界重载作业 |
| GET `/api/v1/jobs`、`/api/v1/jobs/{id}` | 分页可筛 kind/status；只返回当前主体作业 |
| POST `/api/v1/jobs/{id}/cancel` | expected_version；202，独立取消回执 |
| POST `/api/v1/operations/{id}/reconcile` | expected_version、action (`verify`/`confirm_applied`/`confirm_not_applied`)；200，独立幂等核对回执；需要未知状态的作业和回执 |

创建/更新支持 remark、config_path（相对路径）、collection_id、proxy_id、env、notify、random_delay、retry、cron、enabled、pinned；引用必须存在。`env` 为按键补丁：省略该字段表示完全不改动环境变量；给出的字符串值新增或覆盖该键；给出的 `null` 删除该键；未提及的键保留原密文，最多 200 项、键名限 ASCII 字母/数字/下划线且以字母或下划线开头（最长 200 字节）、值最长 16384 字节，超限返回 400 `invalid_request`。环境变量值只写不回显，任何读取接口都只返回 `env_set` 键名。Cron 保存与计划应用分离，当前服务回执中的 `scheduler_apply` 为 `pending/scheduler_pending`；历史 `not_available` 回执保持不变，不能当成当前计划状态。任务提交后异步请求重载，失败和原请求重放不重载；运行时启动时及每分钟还会构建候选计划。无效候选保留上一有效计划并报告诊断；每次触发前核对当前任务 revision、enabled 和 Cron，旧配置不能启动新任务。手动重载需提交当前计划修订号，配置未变化时不会增加修订号；修订是本次运行时状态，不跨重启持久化。

面板设置页 `/settings` 按单例 `revision` 保存完整配置，写入与操作回执在同一事务提交；旧 `/api/v1/settings/time` 仍提供兼容的只读时钟投影。时区范围为 -23..23 小时，按固定 UTC 偏移处理，不包含夏令时；面板校准范围为 ±9223372036 秒，只影响面板虚拟时钟和 Cron。全局超时范围0..9223372036秒，0关闭；默认随机延迟范围0..120秒，0关闭；最大并发范围1..32，最大排队范围1..100。全局超时按新运行认领时快照，已认领运行不受后续修改影响。并发变更立即用于新认领；降低并发不会终止已有运行，降低队列上限不会删除已有排队项，新请求在当前排队数达到新上限时拒绝。配置响应中的 `scheduler_apply=pending/scheduler_pending` 表示已请求异步重载，不保证新调度计划有效；无效 Cron 候选继续保留上一个有效计划并通过调度诊断报告。

Cron 使用5或6位表达式，星期为周一0到周日6，日期与星期条件取交集。读取已存时区和面板时间校准换算面板虚拟时间。`GET /api/v1/schedule/preview?cron=<表达式>&count=<1..20>` 需要 Cookie 或 Bearer 会话，按当前面板时钟返回严格递增的下次执行时间 `{cron,timezone_offset_hours,panel_time_offset_seconds,next:[{virtual_at,real_at}]}`（默认 5 次）；非法表达式返回 400 `invalid_cron`，参数错误返回 400 `invalid_request`，不修改计划、不执行任务、不写回执。面板任务表单提供“预览下次执行”按钮。相同表达式重载保留下次触发时间、刷新任务修订，不因频繁刷新推迟执行。每个到期时间只消费一次；迟到超过1秒跳过并推进下次时间，不补跑积压或停机期间的任务。忙碌、队列满或不支持的代理/通知策略会跳过该次触发，不重试触发本身。已认领的 Cron Run 可按自身策略失败重试，不取消已有待重试任务。

`dispatch_enabled` 表示是否安装执行派发器；`dispatches` 保存最近100次触发诊断，含真实/虚拟计划时间、尝试时间、结果和原 Run/Operation ID，只在内存中保留、重启清空。`ready` 仅表示计划成功应用，不表示所有任务执行成功。实际任务结果读取 Run 与原操作，不能只依据触发诊断。机器可读契约见 [调度 OpenAPI 3.1](scheduler-openapi.json)。

### 青龙 task 账号与选项兼容

仅单行 `task` 命令支持 `-l`、`-m <时长>` 与 `now/conc/desi`。`-l` 保持既有日志行为；`-m` 支持秒及 `s/m/h/d` 后缀与小数，和面板全局超时取较小的正值，0 不会关闭面板上限。三种 `now/conc/desi` 模式不使用随机延迟。账号编号按同名变量的已启用账号行从1开始，可选择单个编号、范围或 `max-N`；省略选择使用所有启用行。普通任务使用每个变量第一个启用账号，任务级变量仍优先。

`conc KEY` 对选择的每个账号启动进程，受面板全局并发额度限制；`desi KEY` 把值按选择顺序用 `&` 连接后执行一次。手动停止和超时作用于整批，失败重试沿用认领时的账号值快照，不因中途启停账号而改变。`--` 后参数保持原始 argv；单个账号值里的 `&` 不拆分。账号值在子进程环境及 stdout/stderr 日志中按字面值过滤；用户手写的命令参数仍保留在原任务/回执命令中，因此不要把凭据写入命令文本。

### Webhook 触发 API

每个任务可配置一个外部触发令牌：`POST /api/v1/tasks/{id}/webhook` 与 `DELETE /api/v1/tasks/{id}/webhook`（JSON `current_password/revision`，与凭证轮换同级确认；请求走会话 Cookie/Bearer + CSRF）分别生成/轮换与吊销，明文令牌只在生成响应的 `data.token` 出现一次，SQLite 仅存 SHA-256 摘要；`GET /api/v1/tasks/{id}/webhook` 返回 `configured/created_at/last_used_at/trigger_count`，不含秘密。外部系统调用公开端点 `POST /api/v1/webhooks/<64hex 令牌>` 即触发该任务一次执行（请求体 ≤4 KiB，内容忽略；无需也不接受任何会话，不信任 X-Forwarded-*），成功返回 202 与 `run_id/status`。触发复用手动执行全链路（排队、并发、超时、重试、通知、历史），同任务已有运行占用槽位时按既有语义返回 429 `queue_full`/409 `resource_busy`；令牌进程内限速每分钟 6 次，超限 429 `webhook_rate_limited`（`Retry-After: 60`）。轮换或吊销后旧令牌立即 404 `webhook_unknown`；删除任务级联删除其 Webhook（schema41 `task_webhooks` 表）。面板任务编辑页提供生成/轮换/删除与一次性复制入口。限速状态在进程内，重启重置，不是分布式防护。

### 批量任务归属 API

`POST /api/v1/tasks/bulk` 支持原六种动作及 `move/remove`；后两者必须带非空 `collection_id`。`move` 指定目标合集，允许从其他合集显式移动；`remove` 指定原合集，其他合集的成员返回分项 `collection_conflict`，未归属任务成功记录 `unchanged`。目标合集每项在事务内重查，不要求整批合集 revision。输入1..100项，相同 ID/revision 去重，冲突 revision 拒绝，按首次出现顺序执行。旧六种动作须省略 collection_id 或设为 null。写入拒绝任何查询参数，包括裸 `?`，并沿用严格 JSON、请求身份和 Cookie Origin/CSRF 规则。

每项独立检查任务 revision，归属、任务/合集 revision 与派生 `tasks.collection` 原回执同一事务提交；一项失败不回滚已成功项。只更新归属与修订时间，不改加密环境、Run 快照或执行状态；不停止正在运行的任务。无变化、回滚、重放不请求调度重载。202仅表示认领作业，最终结果从原 `job` 读取；`applied` 是成功事务数，**包含 unchanged，不等于实际归属变化数**。取消只停止未处理项，已成功项保留；重启不自动重排中断作业。

预览 `kind=tasks.bulk`，targets/revisions 绑定任务与版本，options 为 `{"action":"move","collection_id":"目标合集 ID"}` 或 remove，versions 为空；确认不得替换动作、合集或任务顺序。分项原回执的 `result.member` 只含 id/revision/collection_id/state，state 为 moved/removed/unchanged，`previous_collection_id` 保存事务前归属。父作业仍提供 succeeded/failed/unknown 分项及原请求 ID。响应丢失先查原请求；unknown 核对仅使用绑定动作/目标的持久分项回执，不用当前资源推断历史，缺少回执记 not_applied，不重试未提交项。任务或合集后来删除不替换历史结果。契约见[批量任务 OpenAPI 3.1](task-bulk-openapi.json)。Web 已提供八种动作与真实可分页搜索的合集选择器，确认前检查目标 ID 和每项状态。

### 仪表盘只读 API

`GET /api/v1/dashboard` 要求 Cookie 或 Bearer 会话，拒绝所有查询参数。返回 `tasks`（总数、启用、禁用）、`runs`（总数、未释放占位、完整十一种状态计数）、`recent_runs`（最近十条完整 Run）和 `scheduler`。契约见[仪表盘 OpenAPI 3.1](dashboard-openapi.json)。

任务计数与任务列表一样为共享数据；运行统计与近期记录仅包含当前主体的原提交绑定，不猜测未绑定历史的归属。任务统计、运行统计和近期记录来自同一 SQLite 读事务，近期排序与 `/runs` 一致。删除任务保留名称/命令快照与空任务引用；null 退出码不当0，unknown 不当成功，`occupied` 按 `slot_released=false` 计数，不表示正在执行的进程数。

调度状态为随后独立读取的内存快照，与数据库统计不保证原子一致；`pending/degraded` 可以保留旧计划，计划时间不保证执行。数据库不可用或所选近期记录损坏返回503和 `Retry-After: 5`，不返回部分成功；可独立读取 `/api/v1/scheduler`，修复后显式重新读取。接口不缓存，不产生业务写入、作业、操作回执、任务执行或调度重载。通用维护状态服务尚未交付。

登录后的首页仪表盘显示完整状态计数、占位、最近记录与独立调度采样。导航返回、恢复前台和刷新按钮重新读取；读取失败时旧统计有明确标记，调度信息可独立恢复，不自动重试写入或触发执行。未启动、等待重试、延迟和未知状态不会显示虚构的进程或退出证据。最近记录可进入原 Run 详情，删除任务后的快照仍保留。主体、实例或会话变化清空旧数据，失效登录可返回精确首页。

### 执行与历史 API

契约见 [执行 OpenAPI 3.1](runs-openapi.json)。以下接口需要 Cookie 或 Bearer 会话；POST 沿用上述请求 ID、幂等键与 Cookie CSRF 规则，不支持查询参数。

| 方法/路径 | 输入与返回 |
| --- | --- |
| GET `/api/v1/runs` | `page/page_size/q/task_id/status/source/slot_released`；返回 `items/page/page_size/total`，包含未释放占位与历史记录 |
| GET `/api/v1/runs/export` | 与列表相同的筛选，但不接受分页；UTF-8 CSV 附件，当前25列 |
| POST `/api/v1/tasks/{id}/runs` | `{"revision":1}`；202，`data.operation` 与 `data.run`；仅表示认领已提交 |
| GET `/api/v1/runs/{id}` | 原执行快照、状态、真实退出码、时间、日志 ID 和占位释放标志 |
| GET `/api/v1/runs/{id}/operation` | 按主体隔离的持久绑定返回原执行 Operation（含 debug Run），不返回后续停止回执，不修改历史结果字段 |
| POST `/api/v1/runs/{id}/stop` | `{}`；202，持久化停止意图和当前 Run 快照 |
| POST `/api/v1/scripts/debug-runs` | `{"path":"jobs/example.sh"}`；任务无关的脚本调试 Run |
| GET `/api/v1/scripts/debug-runs/{id}/log` | 有界调试日志尾；`lines` 可选1..1200，默认400 |
| POST `/api/v1/scripts/debug-runs/{id}/stop` | `{}`；仅停止本人拥有的调试 Run |
| GET `/api/v1/logs/{id}/download` | 认证主体所属执行的纯文本附件，支持 HTTP Range；不接收文件路径 |

当前源码支持通过 `import-legacy` 显式导入旧 `task_history.json`；导入历史归属目标管理员，列表、详情、CSV 与仪表盘共用主体隔离的读取链路。原生 Run 保持25字段，导入历史增加可选 `legacy_source_id` 为26字段，CSV 保持25列。导入历史是不可变、已释放的终态快照，默认不复制日志，不创建原执行 Operation；其 `/operation` 返回404，Web 详情显示旧历史 ID 而不请求该接口。旧任务/合集32位小写十六进制 ID 可用于任务编辑、配置、合集详情、筛选与任务执行引用；原生类型前缀 ID 继续有效，Run/Operation ID 仍严格要求原前缀。脚本文件需显式启用上面的 `--include-scripts` 阶段，引用日志需启用 `--include-logs`，真实绑定后共用认证下载；真实 CLI 到内嵌 Web 联验已完成。

列表默认第1页、每页20项，页号最多1000000、每页最多100项；筛选只接受一个值，未知、重复和非法参数返回400。`q` 是任务名称或命令快照的字面量子串，最多200个 UTF-8 字节；ASCII 大小写不敏感，不支持 Unicode 大小写折叠，`%` 和 `_` 不作通配符。`status/source/task_id` 精确匹配，留空不筛选；`source` 当前为 `manual/cron/retry/debug`，`slot_released` 传入时必须是 `true/false`。用 `slot_released=false` 可在刷新后发现排队、延迟、重试等待及未知占位，不只表示正在运行的进程。只返回当前主体的记录，不推断旧未绑定记录的归属。任务删除后保留名称和命令，`task_id` 为 null；按已删除任务 ID 筛选不会匹配该记录，可使用名称查询。Debug Run 天生 `task_id=null`，使用 `source=debug` 筛选。

记录按创建时间的真实瞬间纳秒精度倒序，同一瞬间再按 ID 倒序。单次列表的总数和内容来自同一读事务；不同请求各自读取当前快照，记录变化可能移动分页位置。空结果或超出末页时 `items=[]`；未知退出码仍是 null，不能显示为0。

单条 Run、原回执及普通日志接口不接受查询参数；debug 日志尾只接受唯一的 `lines=1..1200` 或无查询参数。原回执接口在一个只读事务中读取 `run_submissions` 的原绑定，核对来源对应的 `tasks.run/tasks.cron/tasks.retry/scripts.debug` 与 `resource_type=run/resource_id`；停止回执不能替代原执行回执，任务删除后仍能读取。无绑定、其他主体或旧无归属记录返回404，非法输入400，坏绑定或回执503；不猜归属、不写业务记录或重新执行。返回实际原请求、版本、事件及原结果形状，旧字段保持原样。Run与Operation的单独GET不是同一个读取快照，状态可以不同，`unknown`不代表成功；成功响应为`no-store`。

Web 运行记录入口为 `/runs`，支持上述筛选，搜索重置页码；刷新、浏览器返回与重新登录保留合法筛选。超出末页时显式回到最后有效页，读取失败不显示成功空列表。非法或重复筛选不读取记录，也不提供全量 CSV 链接。列表显示真实退出码、起止时间、时长和重试关系，null 显示“未记录”；只有已启动且有日志 ID 时提供认证下载，已删除任务不生成任务链接。CSV 为浏览器原生附件 `fls-go-runs.csv`，使用当前完整筛选、不带分页；页面不预先宣称下载成功，不保存 CSV 或 Run 全文到浏览器存储。会话或实例变化会取消并隔离旧读取结果。合法 `/runs/{id}` 详情页读取真实 Run，原生记录另外读取 `/api/v1/runs/{id}/operation`，彼此为独立快照；导入历史不请求该接口。详情保留筛选返回地址、认证恢复和只读手动刷新。原回执不可替换成后续停止回执，读取失败仅局部显示，不覆盖已读 Run。日志尾读通过 `/logs` 页面和日志管理 API 提供；Run 详情页没有单独的尾读接口，脚本调试仍有专用有界日志尾。

导出与列表共用筛选、排序和字段，但使用独立请求的单一读事务，不拼接多页；两次请求之间若状态变化，结果可以不同。空匹配仍有列头，null 为留空单元格，布尔值为 `true/false`，时间为 RFC3339Nano。文本按 CSV 规则转义；首字符为制表/换行/回车，或忽略前导空白/BOM 后以 `= + - @` 开始的文本会加单引号，避免表格公式执行；数值列保持数值。查询和首条损坏在发送 CSV 前返回 JSON 错误；中途损坏、取消或写入失败会中断传输，不追加 JSON，也不把截短文件当成功。客户端下载必须确认传输完整。导出期间持有数据库连接，慢下载会暂时延迟其他数据库操作；生产服务 HTTP 写入超时为15秒。列表和导出均为只读、禁止缓存，不会自动执行或重跑任务。

Cron 由内部派发器认领，不增加接受客户端 `source` 或计划时间的执行入口。原执行 `source=cron`、Operation 为 `tasks.cron`；不可变的 `scheduled_at` 保存 UTC 计划时间，`scheduled_virtual_at` 保存原面板时区/偏移下的时间。schema16 将 `(task_id, scheduled_at)` 永久绑定原 Run；同一触发在修改、删除、重启后仍只读取原记录，不产生第二次执行。绑定、Run、日志记录与原 Operation 同事务提交，失败整体回滚；手动/重试及历史 Run 的两项时间为 null。Cron 的重试只通过 `retry_of` 关联原执行，不复制计划身份。原生 Run 为25字段，导入历史带可选 `legacy_source_id` 为26字段，CSV 仍为25列；原 Operation 的17/19/20/23字段历史结果保持不变。机器可读契约见 [执行 OpenAPI 3.1](runs-openapi.json)。

同键同意图只返回原 Run，不启动第二次进程或重抽延迟；不同 revision 冲突。任务修改或删除不改写执行名称/命令快照。单任务未释放占位（含等待中的 Run）返回409 `resource_busy`，下述新手动请求取消旧待执行重试除外。默认全局最多4个执行占位，包含 `starting/delaying/running/unknown`，不含 `queued/retry_wait`；满额时进入先进先出的等待队列，默认最多100条，队列满返回429 `queue_full` 和 `Retry-After: 5`，不留下已接受的操作或 Run。202 的 `data.run.status` 可为 `starting`、`delaying` 或 `queued`，均只表示认领已提交。排队期间不启动执行 worker、不创建日志文件或进程，保留认领时的命令和环境快照；前一 Run 资源释放且终态与原 Operation 共同提交后才出队。终态、延迟转入准备、重试认领或出队事务失败会停止派发和新认领。

`random_delay` 沿用任务策略：`mode=none` 关闭，`custom` 在1到 `seconds` 之间随机抽取，`default` 读取已存设置 `random_delay_seconds`，未配置或0关闭，合法上限120秒。实际抽取值作为不可变 `delay_seconds` 认领时保存；同键重放、后续改设置或任务不改变它。延迟从出队后开始，使用可取消的计时器，占执行容量但不创建日志文件或进程，开始时间/退出码为 null，不计入执行超时或运行次数。停止延迟会记录 `stopped/stop_requested_while_delaying`，原 Operation 为 `cancelled`；关闭会取消计时器，不等待剩余延迟。

禁用任务（包括更新表单和批量禁用）或删除任务与取消当前实例的无日志排队/延迟 Run 在同一事务中提交，原执行 Operation 追加 `task_cancel` 事件并记为 `cancelled`，Run 为 `stopped`，消息分别为 `task_disabled_before_start/task_deleted_before_start`。`stop_reason=stop_requested` 表示主动取消，详细动作见消息；删除清空 `task_id` 但保留历史。失败/冲突整体回滚，不提前唤醒计时器或移除队列；同键重放不取消后来的新 Run，重新启用不恢复已取消的 Run。准备中已持有日志但尚无进程时，禁用只持久化取消意图，等日志释放后终结为 `start_failed`，不启动脚本；此时删除仍返回409 `resource_busy`。禁用不隐式停止已运行脚本，删除运行/未知占位仍拒绝。手动执行是明确命令，可执行已禁用任务；禁用只取消该操作提交时的旧待执行 Run。未启动的历史 unknown 不被当前任务变更自动核对。

停止接口按 Run ID 和原操作键幂等：事务提交 `stop_requested` 后才向当前服务持有的受管句柄发送信号，不按 PID 查找或接管进程。仍在队列中的 Run 会被移出并记录 `stopped/stop_requested_while_queued`，原执行 Operation 为 `cancelled`，开始时间和退出码为 null，不创建日志文件或进程，也不增加执行次数。已出队但进程尚未启动时会记录 `start_failed/stop_requested_before_start`，不会启动命令。Linux/Termux 先发 SIGTERM，最多等待5秒，再对原进程组 SIGKILL 并最多等待5秒确认回收。202 只表示停止意图已持久化，客户端应查询 Run 直到 `slot_released`；停止 Operation 的 `succeeded` 表示意图写入成功，不代表进程已经退出。已完成、重启后为 `unknown`、丢失进程身份或当前实例没有句柄的 Run 返回409 `execution_unavailable`。已启动的 Run 只有在停止请求已成功发出、退出码已知且进程树与日志均释放后才记为 `stopped`。相同幂等键重放不重复发信号或核对。信号或强制升级失败时可用新请求 ID/幂等键重试；回收观察失败成为 `unknown`，但当前实例仍持有原句柄时，也可显式重试回收。正常已接受信号的重复停止和正在核对时的新请求仍拒绝，不自动换键。

原句柄证明进程树释放并同步关闭日志后，Run 与原执行 Operation 在同一事务中核对完成，原 Operation 追加 `reconcile` 事件；保留实际退出码和首个停止原因，包括 `task_timeout`。失败保持原占位和 `unknown`，不启动第二次任务。成功核对只清除该 Run 的回收故障，其他回收或数据库等故障仍阻止新认领/派发；故障期间同键执行请求仍可读取原 Run。关闭后的资源重新检查也同步保存上述核对结果，不只更新内存。重启后的未知记录不接管，没有通用未知执行核对 API。

`retry.attempts` 为额外重试次数（0关闭，最多5次），`interval_seconds` 为5..3600秒，任务表单缺省60秒。已确认 `failed/start_failed/timeout` 的执行只有在进程树、日志均释放且终态提交成功后才可重试；成功、用户停止、禁用、删除、关闭及 unknown 不自动重跑。每次重试有独立 Run、日志与 `tasks.retry` Operation，次数从1递增；前一次失败回执保持失败，不被后续成功覆盖。失败终态、原 Operation 和下一 Run/Operation 的认领在同一事务中提交，之后才创建计时器。通过 `retry_run_id` 读取下一次执行，`retry_of` 指向前一次；停止等待中的重试应使用该重试 Run 的 ID。间隔保存在不可变 `retry_interval_seconds` 中；schema15前的历史值仍为 null。

`retry_wait` 保留单任务占位，但不占全局执行容量，不创建日志文件或进程，不增加运行次数，也不计执行超时。间隔结束后进入现有 FIFO 队列或开始延迟；队列满时保持 `retry_wait`，等有容量后再入队，不挤占已有队列。重试链保留初次认领的命令、环境、超时、随机延迟上限和重试策略快照，每个新 Run 单独抽取一次延迟；已认领后修改任务/设置不改变它，脚本文件内容仍在执行时读取。新手动请求可同事务取消尚未准备/启动的旧重试（含队列/延迟），消息 `task_superseded_before_start`；版本、容量或写入失败整体回滚，同键重放不取消新重试。已准备、运行或 unknown 的重试仍返回409，不被新请求替换。停止、禁用/删除和关闭唤醒旧计时器，取消为 `stopped/cancelled`；禁用后重新启用不复活旧重试。重试身份仅在当前实例内有效，不是账户会话令牌，不按旧身份接管执行。

任务代理已接入，行为见代理章节；应用已注入普通通知服务，执行认领捕获 `default/custom` 原策略并在终态创建通知事件，不再统一返回 `unsupported_operation`。未注入服务的独立 runner 仍拒绝非 `none` 策略，避免静默忽略。全局和任务环境秘密仅解密传入子进程，不放入回执；脚本自行输出的内容会进入受认证保护的日志，也可能经选定渠道发送为业务正文，不自动脱敏。任务表单已提供通知选择和保存预检，但不承诺配置在保存后不变；实际执行仍按认领事务固定的版本处理，渠道停用或认证绑定会明确拒绝新执行。其他边界见普通通知章节。

首次手动认领从已保存设置读取 `task_timeout_seconds`，缺省1800秒，0禁用，整数范围0..9223372036；非法值或重复键拒绝认领并回滚，不静默改成默认值。值作为不可变的 `timeout_seconds` 保存在 Run 中，认领后改设置不改变该次执行及重试链，同键重放不重读当前策略。超时从实际进程开始按单调时钟计算，不包含排队、重试等待或命令构造时间，也不使用面板虚拟时间。到期先共同提交 Run 的 `stop_requested/stop_reason=task_timeout` 与原 Operation 的 timeout 事件，再向原句柄请求优雅停止及5秒后强制升级。释放前仍是 `running`；只有信号接受且进程树、日志释放后才记 `timeout/task_timeout`，原 Operation 为 `failed`，保留真实退出码（优雅处理TERM返回0仍是超时）。先到的用户停止或服务关闭原因不会被超时覆盖，超时原因也不会被后续关闭覆盖。信号未接受或资源未释放不伪称超时已完成，仅已确认的失败/超时按重试策略继续。超时意图或终态提交故障保留原占位，阻止新认领/派发；已有受管句柄只用于资源清理，不把清理当作已提交的终态。

终态 Run 与原 Operation 同事务保存；成功要求真实退出码为0、受管进程组/Job Object已释放、日志已同步关闭。日志建档或进程启动失败不伪造开始时间、退出码或成功；终态保存失败保留占位并拒绝新认领。下载校验原日志文件身份，拒绝替换、符号链接和硬链接；排队、重试等待、延迟或准备前取消的 Run 只有日志记录，下载返回409 `log_unavailable`，不返回空的成功日志。关闭取消等待队列、重试等待与延迟，只停止本次会话拥有的句柄，并等进程和日志资源回收后释放实例锁。重启时旧未释放记录（含 `queued/retry_wait/delaying`）与原 Operation 共同记为 `unknown`，不按旧 PID 接管或杀进程、不自动出队或重跑；仍保留占位与已存重试关系/间隔/延迟/超时/停止原因。通用未知执行核对仍未实现；日志尾读可通过日志管理 API 获取，不单独提供 Run 日志尾读接口；脚本调试具有独立的有界日志尾。执行容量和队列容量可通过面板设置 API 调整（`max_active_runs` 上限 32、`max_queued_runs` 上限 100，即时生效并持久化）。原 Operation 保留其历史快照形状，旧结果可能没有 `retry_of/retry_run_id/retry_interval_seconds/delay_seconds/timeout_seconds/stop_reason`；客户端应读取 Run 接口获取当前完整字段。

批量仅支持 enable/disable/pin/unpin/copy/delete；同 ID 同 revision 合并，冲突版本拒绝。逐项事务保留成功、失败和未处理数量，不把部分成功当全成功。作业和原操作为 `unknown` 时，reconcile 在单一事务中追加事件并同步更新作业及原操作；需新请求 ID、幂等键和当前 `expected_version`。目前仅 `tasks.bulk` 注册核对器：它校验每项派生请求 ID、规范化意图摘要及同事务终态回执，不读取任务当前字段，也不会重排缺少回执的项。`verify` 按证据生成全成功/部分/未应用结果；`confirm_applied` 要求全部存在成功回执，`confirm_not_applied` 要求一项也没有，证据混合或损坏会拒绝并保持 `unknown`。新数据库事务保证回执、作业和原操作共同提交或共同回滚。默认2个执行器、100条等待队列，每类最多100个作业；满队列返回429，证据容量不足返回503，均不留下已接受的孤立操作。运行取消只发信号，已完成分项不回滚；页面离开或查询取消不会取消作业。重启后未完成作业与原操作一致变 unknown，普通重放不会重新入队。终态保存失败保留未完成状态并拒绝新作业，需保留证据后诊断。

任务页可选择当前页任务并预览上述八种批量动作，也可从每行“更多任务操作”选择启停、置顶、复制或删除，复用单项预览与作业。确认后显示原操作、关联作业及逐项结果；结果保留至显式刷新列表。预览有效期内仍可能发生版本冲突，逐项失败不会覆盖其他成功结果。写入前必须保存原请求引用；保存失败不提交，写入结果未知时跨页面重挂载保持锁定，先查询原请求，不自动换键重试。选择不跨页保留。时间兼容 API 仍只读，返回 `revision`、`timezone_offset_hours` 和 `panel_time_offset_seconds`；完整配置读写由 `/api/v1/settings/panel` 提供，配置页面为 `/settings`。

## 迁移检查点

已有有效数据库需要升级 schema 时，服务在写入迁移前使用 SQLite Backup API 创建同一读事务的快照，保存在运行根 `data/migration-checkpoints/ID/`。schema 7→8 新增操作确认时同样先生成并验证检查点，原任务、回执、密文和匹配实例密钥保持不变。新库和普通重启不生成检查点。数据库完整性、外键、迁移 checksum、文件摘要和已有密钥指纹校验通过并同步文件后才继续迁移；失败保留原库和检查点证据。

每个运行根最多保留 16 个检查点（包括未完成目录），单库上限 2 GiB，并预检可用空间。达到容量上限会拒绝迁移，不自动删除旧证据。这是本机物理快照，不是可移植逻辑导出，不包含脚本、日志或密钥副本；schema 2 及之后的快照仍依赖原运行根的匹配密钥。

确认源实例已停止后，用新包的独立管理器校验或恢复。`ID` 是检查点目录的 32 位小写十六进制名称：

```sh
./fls-goctl database verify --data-dir /path/to/source-runtime --checkpoint ID --json
./fls-goctl database recover --data-dir /path/to/source-runtime --checkpoint ID --target-dir /path/to/new-recovered-runtime --yes --json
```

两条命令必须取得源实例锁，不会停止活动服务。恢复目标必须不存在、父目录已存在且路径无链接，不能位于源运行根内。恢复只复制检查点数据库和所需原密钥，不覆盖源数据，不安装程序、不自动启动，保留快照的旧 schema；确认与旧 schema 兼容的程序后才能启动。新程序启动旧 schema 会再次执行迁移。

schema 3 及之后的检查点包含当时的认证凭证摘要和会话，schema 4 还包含 TOTP 状态与挑战，schema 5 包含通知验证状态与代码摘要，schema 6 包含原请求回执映射，schema 7 包含作业主体/输入和原操作映射，schema 8 还包含操作确认摘要及消费映射。恢复目录不得与源实例同时对外启用。当前已有凭证轮换 API，但尚无轮换界面或独立的恢复后会话处理策略，只用于隔离本机验证，不应把恢复实例直接投入生产。

恢复失败的目标保留 `.fls-go-recovery.pending`，服务拒绝启动；不要删除标记来绕过校验，应保留该目录并恢复到另一个新目录。成功后生成 `.fls-go-recovery.json`。数据库命令退出码为 0 成功、2 参数或确认缺失、5 权限失败、6 源实例占用、7 校验或恢复失败。数据库与密钥文件同步落盘，但不宣称普通目录 fsync 或物理断电恢复已验。

## 业务备份与恢复

`fls-goctl backup` 创建包含 SQLite 数据库、匹配的 `secrets/instance.key`、脚本、日志及 `data/` 下业务数据的可移植归档。迁移检查点和 `.fls-go-data.json` 安装归属标记不进入归档。创建备份前必须停止源服务；命令也会取得 `instance.lock`，活动实例会被拒绝。归档带有逐文件 SHA256 清单，并在预览/恢复时验证 SQLite 完整性、schema 和密钥配对。

备份包含实例密钥和业务内容，ZIP 本身没有加密。创建结果限制为 POSIX 私有文件权限；复制到其他介质时也要保持访问受限。不要将归档放在公开目录或与源运行根相同的位置。

```sh
./fls-goctl backup create --data-dir /path/to/source-runtime --output /path/to/private-backups/fls-backup.zip --json
./fls-goctl backup preview --archive /path/to/private-backups/fls-backup.zip --json
./fls-goctl backup restore --archive /path/to/private-backups/fls-backup.zip --target-dir /path/to/new-runtime --yes --json
```

`preview` 会校验归档内所有文件摘要，不写入运行根。恢复目标的父目录必须已存在，目标本身必须不存在；完整运行根先写入同父目录的私有暂存目录，再无覆盖发布。校验或写入失败时不会发布目标；如果清理暂存失败，保留该私有暂存目录以供检查，不要手工复用它。恢复实例使用源实例的凭证和密钥，不要同时启用源与恢复实例。

创建/恢复若在发布后遇到目录同步错误，JSON 回执状态为 `unknown`，归档或目标可能已经存在。先检查回执中给出的路径和实际目录，再决定后续操作；命令不会覆盖已有路径。备份受数据库镜像 2 GiB、归档业务数据 8 GiB 和可用空间限制。

### WebDAV 备份（上传与恢复）

认证页面 `/backups` 的「WebDAV 远程备份」卡片可把本地备份上传到 WebDAV 网盘长期保存，或直接从网盘下载恢复；本地最多保留最近 5 份副本的规则不变，上传不影响本地副本。接口见[WebDAV 备份与清理 OpenAPI](webdav-cleanup-openapi.json)。

- 配置：`GET/PUT /api/v1/backups/webdav`。`endpoint` 必须是 `http://` 或 `https://` 开头的绝对地址，且不能带 userinfo、查询参数或片段；`directory` 追加在 endpoint 路径之后（自动 MKCOL 创建，禁 `..`/反斜杠/控制字符，最长 1024 字节）；`username` 最长 200 字节。密码只写不读：响应只返回 `password_set`；保存时 `password` 为 `null` 或空字符串表示保持原密码，非空表示替换，`clear_password=true` 才清空。写入使用乐观锁 `revision`，冲突返回 409 `stale_revision`。
- 连接测试：`POST /api/v1/backups/webdav/test` 对给定配置（或 `{}` 表示已保存配置）执行 PROPFIND → MKCOL → 写 64 字节探针 → 读回比对 → 删除探针，并把结果写入 `last_test`。测试失败仍是 HTTP 200，`data.ok=false` 并给出 `code`（`auth_failed`/`unreachable`/`unsupported`/`not_found`/`too_large`/`invalid_request`）；错误消息与任何回执都不含密码。测试用的临时输入不会落库。
- 远端列表：`GET /api/v1/backups/webdav/files` 只返回通过归档命名规则（`backup-YYYYMMDD-HHMMSS-xxxxxxxx.zip`）的普通文件，目录和其它文件不展示。
- 上传：`POST /api/v1/backups/webdav/push`，`{"create":true,"contents":[...]}` 会先创建一份本地备份再上传；`{"name":"backup-...zip"}` 上传本地已有归档。上传后用 HEAD 核对远端大小与本地一致。删除远端：`POST /api/v1/backups/webdav/delete`。本地副本不受影响。
- 恢复：`POST /api/v1/backups/webdav/restore`（`{"name":"backup-...zip","contents":[...]}`）。服务从 WebDAV 下载归档到私有临时文件（上限 64 MiB），校验摘要后走与本地归档恢复完全相同的 `backups.restore` 流水线：暂存到用户确认的内容、写入待重启标记、自动重启后应用并完成原 Operation 回执（`restore_restart` → `succeeded`）。下载的临时文件无论成功失败都会删除；正在运行的恢复不会被后续请求并发覆盖（同一时间只允许一个备份/恢复操作，忙时 429 `backup_preview_busy`）。
- 网络：WebDAV 请求默认直连；如需代理，在 `/proxies` 的「功能模块代理总览」里为「WebDAV 备份」（scope `backup`）绑定网络代理，不绑定或代理不可用时直连。
- 密码与归档都在本机加密/私有权限保护；WebDAV 服务器端存储的是未加密的 ZIP（含实例密钥和业务数据），请使用受信任且有访问控制的 WebDAV 账号。

每日 WebDAV 自动备份的计划端点是 `GET/PUT /api/v1/backups/webdav/schedule`，用 `{enabled,daily_at,keep_count,revision}` 和修订号保存；写入回执中带计划快照。回执和计划在同一 SQLite 事务里提交，原 request ID / 幂等键 / 相同计划内容重放返回同一 Operation，不会再次增加 revision 或因旧 revision 误报 stale；同一键改变计划返回409。启用要求已配置 WebDAV 连接。服务每15秒核对到点计划，在指定分钟认领一个完整备份作业并按面板日期防重；错过时间不补跑，面板时间回拨也不重复提交。上传及远端长度/摘要验证成功后，只轮转该计划登记的文件，不触碰手动本地备份或未知远端文件。失败通知普通渠道的 `webdav_backup_failed` 事件，详细结果留在备份页。

### 在线预览与隔离恢复

认证页面 `/backups` 先上传并只读校验，再由用户确认恢复到新的独立目录；它不是旧 `/backup` 页面的兼容别名，不提供在线创建或下载。预览 `POST /api/v1/backups/preview` 只接受一个名为 `archive` 的 multipart 文件，拒绝多文件、其他字段和任何查询参数（含裸 `?`）。归档及展开载荷各最多64 MiB；在线入口要求单磁盘 ZIP32，无归档注释或 ZIP64，先有界核对实际中央目录条目再分配 ZIP 对象。所有文件摘要、SQLite 完整性、schema 及数据库/密钥配对通过后才返回五项脱敏摘要，不返回逐项清单、路径、正文或密钥摘要。预览不创建 Operation/Job，不授权恢复，也不保证恢复后的程序或平台可直接运行。

上传 ZIP 存于当前实例私有 `.backup-preview/preview-<随机32位十六进制ID>.zip`；数据库校验仅使用同目录的私有 `scratch-<同ID>`，不将脚本或日志解包到当前运行根。正常完成清除该请求拥有的 ZIP 和 scratch 后才返回，清理异常不当成成功。启动在持 `instance.lock`、HTTP 监听前只清理固定合法名称并通过私有身份/类型检查的中断 ZIP 和 scratch；未知或不安全条目留待维护，不按临时名盲删。预览与恢复共用一个活动上传槽，另一个请求在读取正文前返回429 `backup_preview_busy` 和 `Retry-After: 5`，不无限排队；单次请求 I/O 窗口最多120秒，校验上下文更短。

恢复接口 `POST /api/v1/backups/restore` 使用原始 `application/zip` 正文，不是 multipart/JSON；拒绝查询参数（含裸 `?`），不接收目标目录或激活选项。必须各带单个 `X-Request-ID`、`Idempotency-Key`（均为32位小写十六进制）、`X-Backup-SHA256`（归档原始字节的64位小写十六进制 SHA-256）和 `X-Confirm-Restore: new-isolated-root`。Cookie POST 另需精确同源 Origin/CSRF；Bearer 不混用 Cookie。服务在读取归档正文或发布前持久认领 `backups.restore` Operation，绑定提交主体及声明的归档摘要；首次提交核对实际上传摘要。原键/原请求重放只返回原历史回执，不消费正文、不重新校验当前归档、不重新解包或发布，即使原目标后来被删除也不会重建；改变声明摘要返回409幂等冲突。

目标固定为当前运行根的同级私有目录 `<runtimeRoot>.restores/restore-op_<原Operation的32位十六进制ID>`，不是当前运行根内的目录。完整副本先写入该同级目录下的 `.fls-go-restore-op_<同ID>.part`，全部校验和同步后再无覆盖发布；不接受自定义路径，不覆盖已有目标，不改写当前业务数据/密钥/脚本/日志，不激活、不启动、不执行脚本或重载调度。结果中的 `restore_id` 等于 `restore-` 加原 Operation ID，`activated` 始终为 `false`，只有 `succeeded` 附带脱敏 `preview`。同级目录已有10个条目时拒绝新恢复；已发布根、保留的未知暂存及其他条目均占容量，不自动删除旧证据来腾出名额。恢复实例包含源凭证和密钥，不要与源实例同时对外启用。

HTTP 200 仅表示取得 `succeeded` 或 `failed` 的原终态；`ok:true` 不等于恢复成功，必须检查 `data.state`。已知校验、已有目标、容量或其他确定未发布错误记为 `failed/backup_restore_failed`；发布是否发生、发布后同步、恢复清理或终态提交证据不确定时保留 `unknown` 或原待定状态。HTTP 202 返回 `prepared/accepted/running/unknown`，只是原回执，不证明成功。响应丢失、超时或离开页面后只 GET `/api/v1/operations/by-request/{原request_id}` 或 `/api/v1/operations/{原op_id}`；GET 只读原回执和事件，不恢复、不清理、不重试。不存在回执也不能证明没有发布。不要自动重执行，也不要为未知恢复创建新键绕过原请求。

浏览器提交前按实例/主体保存有界原请求 ID、幂等键和状态引用；保存失败不发恢复请求。归档字节、摘要、文件名、内部路径和确认内容不进入普通持久存储。哈希绑定实际提交的同一个 `File`；预览后仍需独立人工确认。未知原请求跨刷新/重新登录保留并阻止新预览和恢复，页面恢复只查询原请求；离开只取消本地等待，不能证明服务端已停止或未发布。

启动将未完成 Operation 标记为 `unknown`，**不会删除或发布恢复暂存，也不会删除已发布恢复根**。当前没有自动恢复、激活或恢复专用核对入口。遇到未知结果，应先停止当前服务，读取并记录原 request/Operation ID，检查 `<runtimeRoot>.restores` 下该原 ID 对应的目标和暂存，保留回执、目录及文件证据再人工决定后续操作；不能仅按名称删除暂存、复用目标或换新键重发。`.backup-preview` 的受限启动清理不覆盖这些恢复证据。

### 恢复后的日志身份与 SQLite 安全限制

归档数据库在第一次完整性检查前就在同一专用连接上设置1 MiB值/行与 SQL 长度上限、触发深度1、约4 MiB缓存和校验期限；检查只处理私有副本。哈希正确但数据库损坏、账本/schema/密钥不匹配或表达式超限时，预览返回422 `invalid_backup`，不当作暂时不可用的503。恢复成功回执必须包含五项预览，失败/未知回执不包含成功预览；别名查询保留原请求回执身份。

复制日志会改变文件身份。恢复只在已校验、尚未发布的新运行根中重绑清单精确包含的 `log/<relative_path>`，保留日志 ID、内容摘要（含旧日志摘要）、时间、运行历史和原操作记录；未被归档复制的日志记录不猜测、不改写。预览只验证归档，不执行此重绑，因此预览成功仍可能在恢复专用检查时失败。

上传数据库按不可信数据处理：重绑前逐项精确核对 `logs` 表、主键自动索引、资源索引及两个旧日志不可变触发器，要求匹配内置可信迁移 SQL；额外触发器/索引、替换视图或修改过的表定义会拒绝，而不是执行上传的 SQL。仅暂时移除并用内置 SQL 重建旧日志 UPDATE 保护，事务只更新精确匹配行的文件身份；专用连接关闭外键级联及可信 schema，不启动上传程序。扫描最多50000行，日志 ID 最多1 KiB、相对路径最多4 KiB（UTF-8 字节），保留绑定总量最多16 MiB；单个 SQLite 值/行与 SQL 长度最多1 MiB、触发深度1、缓存约4 MiB，并限制页面增长为现有页数加最多16 MiB且不超过2 GiB数据库上限，重绑上下文最多2分钟。超限/不安全数据库拒绝恢复，不截断成成功。这些保护不表示可安全直接运行归档内脚本，真实浏览器、故障生命周期和平台原生验收仍按路线图分别跟踪。

### 本地 build-only 实验性预发布

`v0.1.0-dev.22` 按明确授权在本地固定工具链构建，未运行 CI，也未取得该提交的 Linux/Windows 原生生命周期验收。发布清单明确记录 `build_only_publication:true`、`publishable:false` 和实际 `missing_native_smoke`；所有平台保持 `build_only`，不是受支持部署。显式 `--allow-build-only` 仅允许 `dev` 预发布，验包与发布两个阶段都必须选择；默认、rc 和 stable 原生验收门禁不放宽。该模式只上传经过版本/提交/Web摘要/文件清单/校验和验证的包，不伪造烟测报告，不能替代原生验收。
