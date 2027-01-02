# fls-go

简体中文 | [English](README.en.md)

FLS Go 是一个脚本任务管理面板。你可以从浏览器编辑脚本、安排定时任务、查看结果和配置通知。面板自身不需要 Node.js；运行脚本所需的 Python、Shell 或 Node.js 在面板的「运行环境」中查看。

> 当前为开发阶段，部分能力仍待真实浏览器和原生平台验收，发行包能力以对应版本为准。它是独立实现，不会自动读取或接管旧版 FLS 实例；旧数据迁移和兼容边界见下文。

> 平台范围已调整：不再支持 Windows 和 Docker。从下一个开发预发布起只发布 Linux amd64 / arm64、Termux arm64 和原生 Android 模块 ZIP 共 4 个目标，精简包 3 个。安卓模块已随包附带锁定摘要的 chroot rootfs，面板内可安装/检测/调用 Python 等运行环境（真机刷入验收仍待完成）。

> `v0.1.2-dev.1` 是收缩前发布的试用版，不替代正式版；它的 Windows 和 Docker 资产保留可下载，但不再更新。各平台的实测范围以该版本的发布说明为准。用独立的数据目录测试，升级前先备份。

## 主要功能

| 模块 | 功能 |
| --- | --- |
| 任务管理 | 创建、编辑、启停、置顶、复制、删除、搜索筛选、分页，支持合集和当前页批量操作 |
| 任务执行 | 手动运行、停止、Cron 调度、全局并发与排队容量、随机延迟、执行超时、失败重试 |
| 运行记录 | 查看状态、退出码、耗时、重试关系、日志下载、详情、筛选和 CSV 导出；运行历史与后台作业可按保留天数自动清理（0 为关闭） |
| 脚本文件 | 浏览、编辑、创建、导入、重命名、删除、仓库拉取和脚本调试；修改前预览，拒绝覆盖冲突 |
| 在线脚本 | 获取在线目录（支持按分类筛选与搜索）、导入任务，按确认结果安装脚本，查看分页作业历史、日志与原请求 |
| 订阅管理 | 按 cron 或手动拉取 Git 仓库到脚本目录，按扩展名与白/黑名单筛选，依据 `tasks.json`、青龙声明或目录扫描自动新增/更新/删除任务；支持按订阅查看历史、取消同步和显式依赖清单安装 |
| 环境与依赖 | 管理分组和同名多账号全局环境变量（默认账号兼容旧 `.env`，JSON 可导出所有账号），以及任务级环境变量；检测 Python、Shell、Node.js 等运行器，管理受控 Python/npm 依赖 |
| 通知与机器人 | 管理普通通知渠道、默认通知、测试和重试；脚本可直接调用青龙 `notify.py`/`sendNotify.js` 主动发通知；接入 Telegram、QQ 官方 Bot、OneBot v11 |
| 日志与代理 | 按账户搜索、尾读和清理日志；配置代理并执行连接检测 |
| 账户安全 | 用户名/密码登录、Cookie 会话、TOTP、Telegram 验证，支持密码轮换和会话撤销 |
| 面板设置 | 配置时区、时间校准、全局超时、默认随机延迟、容量和脚本类型开关 |
| 备份与安装 | 备份或恢复面板数据（支持上传到 WebDAV 长期保存、按面板时区自动备份/轮转及从 WebDAV 恢复），安装、更新、卸载与管理服务 |
| 旧版迁移 | 导入旧 fls 的任务、合集、运行历史、代理和通知配置；部分记录不迁移，详见运行说明 |

### 界面

登录后可通过左侧或手机导航访问主要页面：

- 任务：`/tasks`，创建 `/tasks/new`，编辑 `/tasks/<id>/edit`，配置 `/tasks/<id>/config`
- 脚本与在线扩展：`/scripts`、`/online-scripts`、`/dependencies`
- 运行与排障：`/runs`、`/runs/<id>`、`/logs`、`/proxies`
- 通知与机器人：`/notifications`、`/bots`
- 环境与系统：`/collections`、`/environment`、`/settings`、`/security`、`/service`、`/backups`

启动后从本机读取初始密码，再打开面板登录。已有账户继续用原来的密码。请勿让任务脚本把密码或令牌打印到日志中。

## 下载与安装

从 [GitHub Releases](https://github.com/liyw0205/fls-go/releases) 下载与平台匹配的归档及同一版本的 `SHA256SUMS`：

| 平台 | 归档后缀 |
| --- | --- |
| Linux x86_64 / ARM64 | `linux_amd64.tar.gz` / `linux_arm64.tar.gz` |
| Termux ARM64 | `termux_arm64.tar.gz` |
| Magisk / KernelSU ARM64 | `android_module_arm64.zip` |

这就是当前的 4 个发布目标。Linux x86_64 / ARM64 和 Termux ARM64 另提供单文件精简包（Lite），共 3 个精简包，用同一发布的 `SHA256SUMS-lite` 校验。

Termux 请用 `termux_arm64` 归档，不要使用 Linux 归档；要在 Termux 或旧版 APP 里得到 Linux 运行环境，请用下文的 proot 方式。不同平台和归档不能混装。

### Linux / Termux：安装、更新或卸载

每行是独立命令，选择需要的一行。依次是普通安装、仅本机安装、更新和卸载（保留数据）：

```sh
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh install
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh install --local
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh update --yes
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh uninstall --yes

脚本内部的 GitHub 下载（安装包、Termux proot 容器）自动走内置测速的多源加速并在失败时回退直连；拉取脚本本身不经加速源。容器层级用 `FLS_GO_CONTAINER=python|full|skip` 选择，详见 docs/RUNNING.md「容器发布与加速源」。
```

默认选最新正式版；试用 `v0.1.2-dev.1` 时，给安装、更新命令追加 `--version v0.1.2-dev.1`。用 `--variant lite` 安装单文件精简包。缺少工具时，脚本用系统包管理器补齐；Linux 可能需要 `sudo`。有 systemd 且以 root 安装时默认注册并启动服务；其他情况可加 `--start`，或按提示手动运行。用 `--no-start` 保持停止。

Linux 优先用可写的命令目录，Termux 用 `$PREFIX/bin`。数据默认在 `$HOME/fls-data`，可用 `--data-dir` 指定绝对路径。更新会保留已记录的数据目录和监听设置；有自定义服务时先按原方式停服。下载校验失败时不替换现有程序。

### Android 模块（Magisk / KernelSU）

Magisk 或 KernelSU 用户在管理器中安装 ARM64 ZIP 并重启，卸载也在管理器中完成。模块运行原生 Go 面板，不需要 Termux，并随包附带固定 SHA-256 的 Debian rootfs（校验值锁在发布锁文件）。管理器内刷入时可用音量键选择容器档位：音量上 = 首次开机后台从容器发布下载 proot 完整档（加速源回退，SHA-256 校验），音量下或不按键 = 默认不下载，之后随时可用 `action.sh container full` 或面板补装。在面板「运行环境」页点「安装 Linux 运行环境」即可离线解包到 /data/linux/fls-go（旧位置自动迁移一次），之后 Python、Bash、Node.js 等解释器一键安装（chroot 内 apt），任务脚本自动经 chroot 调用；重启自动补挂载，模块升级保留数据（rootfs 换版时提示重建并可重装解释器）。未安装运行环境时仍可继续使用设备自备的 Android 兼容解释器。首次真机 Magisk/KernelSU 刷入验收见对应版本发布说明。

模块以 root 运行，建议仅本机访问。授权 root shell 中运行 `sh /data/adb/modules/fls-go-native/action.sh local` 切到本机，运行 `sh /data/adb/modules/fls-go-native/action.sh lan` 恢复全网；切换保留端口。卸载保留数据。

### Termux 与旧版 APP：proot 运行环境（仍在开发）

想让面板跑在一个完整的 Linux 运行环境里（Debian rootfs、Python、Node.js 等），或者在旧版 APP 的部署方式里继续用，请走 proot 入口，而不是 Android 模块 ZIP。相关命令仍在开发，参数和行为可能随版本调整，请先用独立数据目录在测试设备上验证：

```sh
fls-go proot install-deployment --source-dir /path/to/runtime --archive /path/to/fls-go_版本_linux_arm64.tar.gz --checksums /path/to/SHA256SUMS --expected-deployment-sha256 none --local --json
fls-go proot deployment-status --json
fls-go proot supervise-deployment --json
```

`--local` 只允许本机访问，省略时首次部署允许其他设备连接；`--listen HOST:PORT` 可指定地址和端口。运行环境的来源锁定、组装、离线搬运、模块打包与回退步骤见[运行说明](docs/RUNNING.md)。这套 proot 部署不兼容旧的 `/data/adb/fls-a.sh` 命令，也不会自动接管旧版数据；请先用旧版支持的导出或备份流程另存，再按新版导入能力处理。

### 手动运行和访问范围

按同一发布的 `SHA256SUMS` 校验后再解压。标准包和精简包都使用同一个 `fls-go` 来运行面板、管理安装和备份。手动运行时选择以下一条：

```sh
./fls-go serve
./fls-go serve --local
./fls-go serve --listen 0.0.0.0:5700
./fls-go serve --listen 0.0.0.0:5700 --tls-cert /etc/letsencrypt/live/example/fullchain.pem --tls-key /etc/letsencrypt/live/example/privkey.pem
```

新装默认允许其他设备连接。在本机打开 `http://127.0.0.1:5700/`；其他设备请用面板所在设备的 IP 和端口。只向可信网络开放，不要直接发布到公网；对公网提供访问前配置 HTTPS（可用 `--tls-cert/--tls-key` 内置 TLS，或反向代理终止）和访问控制。反向代理明文回源时，用 `--trusted-proxies CIDR[,CIDR...]` 显式列出其直连地址；只有命中这些 CIDR 的直连来源所带的单个 `X-Forwarded-Proto: https` 才影响同源校验与 Secure Cookie，转发地址头仍不采信，本机初始化也不放宽。`--local` 和 `--listen` 二选一。优先级是启动选项、`FLS_GO_LISTEN`、数据目录内的 `listen-address`、默认值。`--local` 保留选中的端口，改为本机访问；修改启动选项或配置文件后需要重启。

## 使用

### 创建账户与登录

首次启动会生成 `admin` 和随机密码。请在运行面板的设备上读取数据目录内的 `initial-credentials.json`，不要公开分享该文件。登录后修改密码，改密后面板会删除初始密码文件。已有账户不会被重置。

- 用户名：3–32 个 ASCII 字母、数字、下划线、点或连字符，区分大小写。
- 密码：8–32 个 Unicode 字符，不允许控制字符。
- 若要手动创建账户，使用 `fls-go serve --local --manual-setup` 并在同一设备上打开 `/setup`；不要使用代理。

登录后按提示进入 `/onboarding` 首次配置向导，可配置通知渠道和 Telegram / QQ / OneBot 机器人并完成身份测试，也可显式跳过。只有确认成功的测试或身份检测结果才用于完成对应步骤；创建配置本身不会自动完成向导或触发消息发送。

### 任务与脚本

- 在 `/tasks` 创建任务，填写名称、命令、Cron 表达式和可选配置。
- 常见的脚本任务命令使用 `task 相对路径.py`、`task 相对路径.sh` 等形式；脚本相对于数据目录下的 `scripts/` 解析，也可在面板中编辑脚本。
- 任务运行时会把任务 ID、任务名称和进程标识写入子进程环境变量，并保留全局环境变量、任务级环境变量和代理配置的优先顺序。
- Cron 任务按调度计划执行，不补跑服务停机期间错过的执行。
- 点击「停止」后，请等页面确认任务已经退出。正在确认操作结果时，不要重复提交。
- 任务删除后运行历史仍保留。默认情况下，运行日志不会被自动删除，需按账户设置保留策略。

例如，可创建一个名为“每日检查”的任务：

```text
command: task checkin.py
cron: 0 8 * * *
```

`task checkin.py` 会使用系统可用的 Python 运行 `scripts/checkin.py`。任务的工作目录和环境变量可在任务配置中查看与调整。

### 运行与日志

- `/runs`：按状态、来源、任务名称或命令筛选运行记录，下载当前筛选范围的 CSV。
- `/runs/<run_id>`：查看一次运行的命令、状态、开始/结束时间、退出码、日志和原执行回执。
- `/logs`：按账户查看和清理已生成日志；日志文件与数据库中的运行记录不是同一个概念。
- 浏览器访问 `/log/<task_id>` 需要已登录会话，可读取该任务最近一次运行的日志尾部；接口返回 JSON，不是脚本配置文件。

### 环境变量、依赖和代理

- 全局环境变量在 `/environment` 管理。值加密保存，元数据接口只返回键名、分组和修订信息；任务运行时才解密并传给脚本。支持分组筛选与分组管理，以及 `.env` 文本批量导入（跳过或覆盖同名键）和按需导出下载；明文只出现在显式导出的文件里，不进入操作回执或浏览器存储。
- 任务编辑页的「代理与环境变量」分区可直接新增、覆盖或删除任务级环境变量：值加密保存且不会回显，留空表示保持原值，未改动的键在保存时不受影响；全局变量、任务变量和代理设置的真实生效顺序见运行说明。
- 「运行环境」检测面板所在设备的 Python、Bash、Node.js 等。支持自动安装时可在页面安装、再检测；需要手动配置时按页面提示操作。面板运行在 Linux 或 Android 上，`.bat` 和 `.ps1` 脚本无法在这里运行，已有文件仍可查看和编辑。
- `/proxies` 保存代理配置和检测结果。代理用于任务脚本时，具体环境变量和失效时行为见运行说明。

### 通知、机器人与账户安全

- 普通通知渠道在 `/notifications` 管理，支持测试、任务终态通知、系统事件通知、历史记录和人工重试。
- 机器人接入在 `/bots`：
  - Telegram：机器人令牌、会话/用户白名单、身份检测和绑定。
  - QQ：官方机器人凭证、场景绑定、身份检测和消息去重。
  - OneBot v11：反向 WebSocket 接入，独立 Token 和来源限制。
- Bot 只提供帮助、状态、任务列表等查询能力，不提供远程执行任意 Shell 任务的入口。
- `/security` 是账户安全页。可修改密码、启用或停用 TOTP、配置 Telegram 二次验证；还可在“API 令牌”中创建只读或读写令牌供脚本调用面板 API，明文只在创建时显示一次，可随时删除。令牌不能访问账户与设置接口，敏感操作会撤销当前会话，完成后需要重新登录。
- 任务表单的定时规则可点“预览下次执行”，按面板时区和时间校准显示未来几次执行时间。
- 通知渠道列表可执行“离线校验”，只检查字段和格式，不发送消息。
- 系统设置页显示受信反向代理配置与最近采信情况。

## 更新、备份与卸载

### 更新

优先使用上方的一键更新命令。手动更新时，先备份并停服，校验新归档后使用**新包中的** `fls-go`：

```sh
./fls-go update --user \
  --archive /path/to/fls-go_VERSION_TARGET.tar.gz \
  --checksums /path/to/SHA256SUMS \
  --no-start --yes --json
```

更新会保留数据与密钥；详见[运行说明](docs/RUNNING.md)。若更新失败，先查看脚本给出的恢复结果；不要删除数据库的锁或密钥。

### 备份与恢复

以下是命令行备份和在新目录验证恢复的示例：

```sh
# 创建备份
./fls-go backup create \
  --data-dir "$HOME/fls-data" \
  --output /path/to/private-backups/fls-go-backup.zip

# 检出备份内容，不写入目标目录
./fls-go backup preview \
  --archive /path/to/private-backups/fls-go-backup.zip

# 恢复到新的运行目录，不会覆盖已有目录
./fls-go backup restore \
  --archive /path/to/private-backups/fls-go-backup.zip \
  --target-dir /path/to/new-data \
  --yes --json
```

备份包含数据库、实例密钥、脚本、日志及业务数据，**不会给归档加密**，请妥善保存，不要上传到公共位置。恢复完成后需用恢复后的程序和数据目录启动服务；确认可用前不要覆盖原目录或删除原备份。更完整的备份、旧数据导入及恢复边界见[运行说明](docs/RUNNING.md)。

在线备份和恢复请打开面板的「备份管理」。恢复前先预览内容，确认要恢复的范围；如果页面正在确认结果，请不要重复提交。

### 卸载

使用上方与安装方式匹配的卸载命令。手动用标准包管理器安装时，请停服后使用 `./fls-go uninstall --user --yes`。卸载保留数据目录，不删除已有脚本和解释器。

## 常见问题

- **不知道首次登录密码**：在面板所在设备读取数据目录里的 `initial-credentials.json`，而不是查服务日志。如果密码已改，请使用现有账户。
- **任务显示“结果未知”或停止后仍显示运行**：停止请求和进程实际退出是两回事，请等待状态刷新或查看原请求。服务重启后，旧进程不会按旧 PID 被继续控制。
- **找不到 Python/Node.js**：在 `/dependencies` 查看运行器状态；确保运行面板的用户环境包含对应可执行文件，必要时配置 `FLS_PYTHON`、`FLS_BASH`、`FLS_NODE`。
- **备份恢复后日志无法读取**：先确认恢复程序和目录一致性，不要修改数据库绕过日志文件身份检查；请参考运行说明中的恢复边界。
- **Cron 任务漏跑**：服务停机期间错过的执行不会自动补跑，重新启动后请检查调度状态并手动运行或重新安排。

## 开发与文档

- [运行与配置](docs/RUNNING.md)：构建、运行、认证、备份恢复、数据边界与 API。
- [项目说明](docs/PROJECT.md)：项目定位、技术边界和安全约束。
- [重构路线图](docs/REFACTOR-ROADMAP.md)：功能迁移状态、待验收项与后续工作。
- [执行 API](docs/runs-openapi.json)、[脚本 API](docs/scripts-openapi.json)、[通知与 Bot API](docs/bots-openapi.json) 等位于 `docs/`。

本项目不会自动导入旧版 FLS 数据，也不会修改旧 FLS 仓库或 Android App。旧版数据如需迁移，请使用对应导入命令并先查看导入报告；部分历史记录和旧进程不会被接管或重放。
