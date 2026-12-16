# fls-go

简体中文 | [English](README.en.md)

FLS 脚本任务管理面板的独立重构版本，采用 Go 后端与 Vue 3 + TypeScript 前端。Web 界面内嵌在程序中，运行面板无需 Node.js；用户脚本仍需相应的 Python、Node.js 等环境。

## 功能

- 中文响应式界面，适配桌面和手机浏览器。
- 用户名和密码初始化、管理员登录、Cookie 会话、TOTP 和 Telegram 验证码。
- `/security` 账户安全页支持密码轮换、TOTP 与 Telegram 验证配置、启停，以及敏感变更后的重新登录。
- 首次登录后的通知向导支持渠道配置、测试和成功确认；机器人步骤支持 Telegram、QQ、OneBot 配置，并须通过成功身份检测、选择有效绑定后显式确认，也可跳过。
- Telegram、QQ 官方 Bot 与 OneBot v11 基础配置、身份测试、一次性绑定与撤销、双方白名单及帮助/状态/分页任务查询；三适配器通知目标与共用管理已接通并完成阶段验证，schema30 接通 Bot 向导成功确认，五字段证据与原回执同事务保存，确认不再检测或发送，后续撤销/改配置不改写原结果。
- 源码已提供13种普通通知渠道管理、默认策略、任务表单通知选择、测试/任务终态/系统事件投递、业务历史及显式重试，并接通通知向导。
- 任务搜索、筛选、分页、创建和编辑，支持非敏感草稿与版本冲突处理。
- 任务行操作菜单、当前页多选与批量启停、置顶、复制、删除，带预览确认和逐项回执。
- 任务运行与停止、执行状态和退出码、日志下载，以及刷新后的原请求恢复。
- 运行历史搜索、状态与来源筛选、分页、运行详情，以及同条件完整 CSV 下载。
- 日志管理支持按账户搜索、日志尾读、带版本校验的删除和自动保留策略；运行中、结果未知及旧版迁移日志受保护。
- 全局环境变量支持查看键名、创建、替换和版本绑定删除；值加密保存，仅在任务执行时解密传给子进程，不经管理 API 返回。
- 原操作回执查询、关联作业进度、取消和未知批量作业核对。
- 内置 MissAV 官网入口与面板本地收藏，收藏数据按当前账户隔离。
- SQLite 存储、环境变量加密，以及离线安装、更新和卸载。
- `fls-goctl` 业务备份预览与隔离恢复，包含数据库、实例密钥、脚本和日志。

MissAV 当前仅提供官网跳转和面板本地收藏；官网账号登录及与官网收藏同步尚未实现。收藏只保存页面链接和自定义标题，不抓取视频内容。

全局环境变量 API 契约见[环境变量 OpenAPI](docs/environment-openapi.json)，操作边界见[运行说明](docs/RUNNING.md#全局环境变量管理)。

当前为预发布版本。源码后端已提供手动与 Cron 任务执行、停止、有界排队、随机延迟、执行超时、失败重试、禁用/删除时取消待执行任务、执行记录筛选/分页与 CSV 导出、执行状态查询、原执行回执查询和认证日志下载 API；公开发行包的能力以对应版本为准。任务页面支持运行、停止与刷新恢复，停止意图不等于任务已退出，写入结果未知时保留原请求查询而不自动重新执行。运行记录页面保留筛选与页码，展示实际退出码、时间与重试关系，支持同条件完整 CSV、已启动日志下载和按 Run 查看详情。详情页分别显示当前 Run 快照与持久绑定的原执行回执，不以停止回执替代，也不改写历史结果；删除任务后仍保留历史。Cron 按计划自动触发，重启不补跑停机期间的任务；保存回执与计划应用状态分开。独立日志管理页提供安全尾读、版本校验删除和按账户设置的保留策略；跨页批量选择尚未提供。建议使用独立目录，保留默认本机监听，不用于正式工作负载。

源码提供认证仪表盘页面与只读 API，首页展示真实任务计数、主体隔离的十一种运行状态、未释放占位和最近十条记录，并显示独立调度快照；[接口契约](docs/dashboard-openapi.json)列明一致性与失败边界。导航返回、恢复前台和手动刷新重新读取，不触发执行或调度重载。读取失败明确区分旧统计与可独立读取的调度信息；会话失效后重新登录返回首页，不保留旧主体数据。

源码提供认证合集列表、详情、增改删、真实成员数量及最多100项原子加入/移出的[合集 API](docs/collections-openapi.json)，与任务列表共享归属数据。写入支持版本检查、真实预览和原操作回执；删除合集只解除归属，不删除或停止任务。[批量任务 API](docs/task-bulk-openapi.json)另提供逐项事务的跨合集移动与移出作业，保留部分成功及原回执，不停止执行。Web 合集页提供分页搜索、编辑/删除确认、成员查看与添加/移出；任务页支持合集筛选及八种批量动作。成员管理复用逐项作业，不与整批原子成员 API 混用，结果未知时只查询原请求。

源码现已提供认证的[脚本文件 API](docs/scripts-openapi.json)及 `/scripts` 页面：目录分页、路径面包屑、搜索、内容/版本、版本化附件下载、文本创建和既有文本更新、单文件/归档导入、HTTP(S) 仓库拉取、脚本调试，以及任务配置文件读取和原绑定写入。任务列表和编辑页可进入配置文件。文本创建/修改和目录创建先预览摘要，再确认保存；创建和导入均不覆盖目标，schema31–34 账本与更新共用路径占用。同键重放不重建已删除目标，启动恢复和显式核验不重新发布；导入/仓库拉取 Job 提供进度/取消，unknown 不自动重放。浏览器仅持久保存原请求标识，不保存脚本、路径或确认令牌。未决或清理未决操作保持锁定，只查原请求或显式核对原文件证据；文件/任务绑定冲突保留内存草稿，需显式重读。文本最多2 MiB，导入最多64 MiB，检查与下载最多512 MiB；更新保留权限、持久原回执和任务原修订/路径，任务改绑或删除后同键仍不重写，清理失败不改写成功结果。Windows 更新使用本地卷上的 `ReplaceFileW`，创建使用无覆盖发布，缺失或混合证据保持未知，不自动发布或回滚，不承诺目录 fsync 或物理断电恢复。任务配置写入与任务变更/进程启动共用协调锁，文件 I/O 不在 SQL 事务中。引用变更预览只显示精确 `config_path` 与受限结构化命令影响；成功重命名后可显式选择、预览、确认配置路径变更，恢复时复核原引用版本。不自动改写任意命令。D03.1–D03.5 源码能力均已实现并有定向验证；真实浏览器和平台原生验收另列，不等于文件专项已完成 Windows 原生验收。

在线脚本通过认证的 `/online-scripts` 页面提供内置目录搜索/刷新、目录版本绑定的任务导入和安装确认。安装为异步作业，使用通用作业取消与主体隔离的日志尾；raw 脚本最多32 MiB、目标不覆盖，源提供的安装命令必须由用户确认后才执行。作业取消或重启不代表副作用未发生：停止后的部分安装保留 `partial`，重启未完成安装标为 `unknown`，均可读取已有安装日志但不会自动重放。[在线脚本 API 契约](docs/online-scripts-openapi.json)。真实浏览器及平台原生验收另列。

`/settings` 提供面板时区与时间校准、全局超时、默认随机延迟、最大并发及排队容量的修订保护设置；原始请求未知时先核对回执，不自动重发。时间设置写入后异步请求 Cron 计划重载，`pending` 不代表新计划已生效。[面板配置和调度 API 契约](docs/scheduler-openapi.json)。

`/dependencies` 提供运行器检测、Python 包搜索和分页、安装/卸载确认及作业历史；检测与安装使用任务同一 `FLS_PYTHON`、`FLS_BASH`、`FLS_NODE` 配置。安装复用幂等 Job 和本人日志，失败保留退出码；取消或超时可能留下部分变更，重启后的未知结果不会自动重试，可检查当前环境后显式确认。[依赖与运行器 API 契约](docs/dependencies-openapi.json)。

D03.2 的文件/目录重命名删除及任务配置引用显式映射已接通。账本覆盖前置拒绝、暂存恢复、发布后未知结果、终态提交和清理失败；恢复不会重发或发布未知动作，旧 schema33 回执可在清理恢复时保持不可变。配置映射仅更新用户选择的 `config_path`，响应丢失或刷新后查询原回执并按原引用版本重载影响；Shell command 不自动改写。真实浏览器及平台原生验收仍单独待验收。

## 下载

从 [GitHub Releases](https://github.com/liyw0205/fls-go/releases) 下载对应平台的归档及同一版本的 `SHA256SUMS`：

| 平台 | 归档后缀 |
| --- | --- |
| Linux x86_64 | `linux_amd64.tar.gz` |
| Linux ARM64 | `linux_arm64.tar.gz` |
| Termux ARM64 | `termux_arm64.tar.gz`，实验性原生 Android 包 |
| Windows x86_64 | `windows_amd64.zip` |
| Windows ARM64 | `windows_arm64.zip`，仅完成构建验证 |

Termux 使用原生 Android 包，不能安装 Linux 包；proot 内使用对应 Linux 包。Termux 与 Windows ARM64 尚不作为正式部署承诺。

## 安装

### 一键脚本（Linux / Termux）

支持 Linux x86_64/ARM64 与 Termux ARM64。脚本自动检测并安装缺失的 `curl`、`tar`、`gzip`、`sha256sum`、`awk`、`jq` 及 HTTPS 证书，支持 Termux `pkg` 和 Linux 常见包管理器；Linux 安装依赖时需要 root 或 `sudo`，依赖齐全时普通用户即可运行。不指定版本时安装最新公开版本，包括预发布；归档通过 SHA256 校验后才安装，不自动启动。

程序名为 `fls-go`。Linux root 优先安装入口到可写的 `/usr/local/bin`，普通用户使用可写的用户 PATH 目录，找不到时使用 `$HOME/.local/bin` 并为新 Shell 补充 PATH；Termux 使用 `$PREFIX/bin`。默认数据目录为 `$HOME/fls-data`，更新保留原安装记录的目录，不自动迁移旧数据。

```sh
curl -fsSL -o fls-go-install.sh https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh && sh fls-go-install.sh install
fls-go serve --listen 127.0.0.1:5700
```

首次下载需要可用的 `curl`；也可从仓库下载脚本后执行，脚本会补齐运行依赖。脚本提示已补充 PATH 时，在当前终端执行它输出的 `export PATH=...`，或打开新终端后启动。指定版本可用 `sh fls-go-install.sh install --version v0.1.0-dev.17`，独立数据目录可追加 `--data-dir /absolute/path`。脚本和归档校验不是发行签名，应确认下载来源。

### 手动安装

Linux 示例：将 `VERSION` 和 `TARGET` 改为下载的版本及本机平台。在下载目录执行，先确认校验成功，再解压安装。当前仅支持用户模式，不需要 root，不自动启动服务或修改 Shell 配置。

```sh
VERSION=0.1.0-dev.17
TARGET=linux_amd64
sha256sum --check --ignore-missing SHA256SUMS
tar -xzf "fls-go_${VERSION}_${TARGET}.tar.gz"
cd "fls-go_${VERSION}_${TARGET}"
./fls-goctl install --user --package-dir "$PWD" --no-start --json
"$HOME/.local/bin/fls-go" serve --listen 127.0.0.1:5700
```

访问 `http://127.0.0.1:5700/`，首次设置用户名和密码，确认后进入登录页。用户名为 3 至 32 个 ASCII 字母、数字、下划线、点或连字符，区分大小写；密码为 8 至 32 个 Unicode 字符，不允许控制字符，不自动去除空格。无需管理员令牌或引导令牌。账户创建只允许本机直接访问 loopback 监听地址，不通过代理或对外监听初始化。

默认数据目录：Linux/Termux 为 `$HOME/fls-data`，Windows 为 `%LOCALAPPDATA%\fls-go`。安装时可用 `--data-dir` 指定独立目录。首次登录后的通知向导可创建渠道、测试并确认成功结果，或显式跳过；通知确认不会再次发送。机器人步骤和独立 `/bots` 页面支持 Telegram/QQ/OneBot 基础配置、身份检测、绑定与撤销；配置不自动完成向导，可在成功身份检测后选择有效绑定并显式确认，也可跳过。schema27 保留 Telegram 凭证/游标/绑定，并加入 QQ 独立凭证、场景身份和持久消息去重，使用 `/help`、`/status`、`/tasks [page]` 查询，不提供聊天执行 Shell；schema28 接通同面板端口 `/ws` 的 OneBot v11 反向 WebSocket，使用独立 Token、实际 TCP 来源限制、机器人身份确认及私聊/群授权隔离，不新增端口。schema29 接通三适配器通知目标与共用管理，协议/迁移/UI 定向验证、独立程序升级/实际投递/强制重启和目标360/1280像素真实浏览器阶段核验通过；schema30 接通 Bot 向导成功确认，五字段证据与原回执同事务保存，确认不再检测或发送，后续撤销/改配置不改写原结果。独立 `/notifications` 页面支持普通渠道管理、测试/任务终态/系统事件投递、业务历史和显式重试；任务表单支持不通知、默认策略和自定义渠道，并在保存前校验选定渠道。schema24 接通认证页面打开事件和3次实际凭证失败后锁定300秒的单次告警；schema25 保存通知向导配置证据，与原回执同事务提交，未知请求只恢复原结果，不自动重发。Telegram 的隔离升级/强制重启和360/1280像素真实 Termux Chromium 工作流已验证；QQ 的有效专项、独立升级、TLS 接入及强制重启不重发已验证，OneBot 的协议/迁移/HTTP/UI 专项、构建、独立升级/重启不重发及360/1280像素浏览器配置恢复均已通过；代理/普通通知剩余浏览器及平台原生验收仍待完成。发行包及已有预览以各自版本为准；源码与验收状态见[重构路线图](docs/REFACTOR-ROADMAP.md)，Bot 操作见[运行说明](docs/RUNNING.md#telegram-bot-基础接入)。Telegram 验证码仍用于独立的登录二次验证配置。

Windows 使用 `Get-FileHash -Algorithm SHA256` 对照 `SHA256SUMS`，解压 ZIP 并保留归档中的完整目录。在解压目录执行 `fls-goctl.exe install --user --package-dir . --no-start --json`，再从返回的 `program_dir` 运行 `fls-go.exe serve --listen 127.0.0.1:5700`。安装器不修改 Windows PATH，也不注册系统服务。

## 更新

先停止服务。一键更新下载更高版本、校验后调用新包管理器：

```sh
curl -fsSL -o fls-go-install.sh https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh && sh fls-go-install.sh update --yes
```

不指定版本时更新到最新公开版本，也可追加 `--version vVERSION`。已有安装的入口与数据目录自动保留；传入 `--data-dir` 时必须与原记录一致。更新后仍需手动启动。以下为手动更新方式：

先停止服务，下载更高版本的归档和对应 `SHA256SUMS`，校验并解压。使用**新包中**的管理器，在安装目录之外执行；将下列路径替换为实际下载路径：

```sh
./fls-goctl update --user --archive /path/to/fls-go_VERSION_TARGET.tar.gz --checksums /path/to/SHA256SUMS --no-start --yes --json
"$HOME/.local/bin/fls-go" serve --listen 127.0.0.1:5700
```

更新保留数据与密钥，不支持同版本替换或降级。user 模式须先停止实例；Linux/Windows system 模式会协调已验证的 systemd/SCM 服务停止与恢复。Windows 使用新包的 `fls-goctl.exe` 和 ZIP 路径。不要删除锁文件来绕过占用。

### 旧版令牌账户迁移

从 dev.15 或更早版本升级后，如果登录页提示迁移，先停止面板，再在**原数据目录**执行新版命令：

```sh
fls-go auth migrate --data-dir "$HOME/fls-data"
fls-go serve --listen 127.0.0.1:5700
```

自定义目录须替换为原目录，Windows 使用 `fls-go.exe` 和原 Windows 数据路径。按终端提示隐藏输入旧管理员令牌、用户名和两次新密码；已启用二次验证时还需有效验证码。不要将密码放在命令参数中。迁移保留任务、回执、密钥及已启用的二次验证，成功后撤销旧会话和挑战，旧令牌不能再登录。失败时保留原账户，不通过删库或删密钥解决。

## 卸载

先停止服务。一键卸载无需下载发行包，默认保留全部运行数据：

```sh
curl -fsSL -o fls-go-install.sh https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh && sh fls-go-install.sh uninstall --yes
```

已下载脚本时直接运行 `sh fls-go-install.sh uninstall --yes`；使用过自定义数据目录时传入同一 `--data-dir`。以下为手动卸载方式：

先停止服务，再从安装目录之外执行。Windows 使用解压包中的 `fls-goctl.exe`：

```sh
"$HOME/.local/bin/fls-goctl" uninstall --user --yes --json
```

卸载移除程序和注册入口，默认保留数据库、密钥与运行数据，不删除用户脚本的解释器。当前不支持 `--purge-data`。

## 更多说明

- [运行与配置](docs/RUNNING.md)：源码构建、认证、数据恢复和 API。
- [项目说明](docs/PROJECT.md)：项目定位与功能边界。
- [重构进度与待开发](docs/REFACTOR-ROADMAP.md)：旧版功能覆盖状态和后续优先级。

本项目不自动导入旧 FLS 数据，也不修改旧 FLS 仓库或 Android APP。
