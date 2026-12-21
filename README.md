# fls-go

简体中文 | [English](README.en.md)

FLS 脚本任务管理面板的独立重构版本，采用 **Go 后端 + Vue 3 / TypeScript 前端**。Web 界面内嵌在程序中，运行时不需要 Node.js；用户脚本仍依赖对应的 Python、Shell、Node.js 等运行环境。

> 当前为开发阶段，部分能力仍待真实浏览器和原生平台验收，发行包能力以对应版本为准。它是独立实现，不会自动读取或接管旧版 FLS 实例；旧数据迁移和兼容边界见下文。

> `v0.1.0-dev.22` 为本地交叉构建的 **build-only 实验性预发布**，没有运行 CI，也未完成对应版本的 Linux/Windows 原生生命周期验收。发布清单保留 `publishable:false` 与缺失验收项；不要用于生产工作负载。

## 主要功能

| 模块 | 功能 |
| --- | --- |
| 任务管理 | 创建、编辑、启停、置顶、复制、删除、搜索筛选、分页，支持合集和当前页批量操作 |
| 任务执行 | 手动运行、停止、Cron 调度、全局并发与排队容量、随机延迟、执行超时、失败重试 |
| 运行记录 | 查看状态、退出码、耗时、重试关系、日志下载、详情、筛选和 CSV 导出 |
| 脚本文件 | 浏览、编辑、创建、导入、重命名、删除、仓库拉取和脚本调试；修改前预览，拒绝覆盖冲突 |
| 在线脚本 | 获取在线目录、导入任务，按确认结果安装脚本，查看分页作业历史、日志与原请求 |
| 环境与依赖 | 管理全局环境变量和任务级环境变量；检测 Python、Shell、Node.js 等运行器，管理 Python 包 |
| 通知与机器人 | 管理普通通知渠道、默认通知、测试和重试；接入 Telegram、QQ 官方 Bot、OneBot v11 |
| 日志与代理 | 按账户搜索、尾读和清理日志；配置代理并执行连接检测 |
| 账户安全 | 用户名/密码登录、Cookie 会话、TOTP、Telegram 验证，支持密码轮换和会话撤销 |
| 面板设置 | 配置时区、时间校准、全局超时、默认随机延迟、容量和脚本类型开关 |
| 备份与安装 | 停服 CLI 创建备份；Web 校验及确认后恢复到新隔离目录；离线安装、更新、卸载和平台服务控制 |
| 旧版迁移 | 导入旧 fls 的任务、合集、运行历史、代理和通知配置；部分记录不迁移，详见运行说明 |

### 界面

登录后可通过左侧或手机导航访问主要页面：

- 任务：`/tasks`，创建 `/tasks/new`，编辑 `/tasks/<id>/edit`，配置 `/tasks/<id>/config`
- 脚本与在线扩展：`/scripts`、`/online-scripts`、`/dependencies`
- 运行与排障：`/runs`、`/runs/<id>`、`/logs`、`/proxies`
- 通知与机器人：`/notifications`、`/bots`
- 环境与系统：`/collections`、`/environment`、`/settings`、`/security`、`/service`、`/backups`

首次访问 `/setup` 创建管理员账户；已有账户通过 `/login` 登录。多因素验证启用后进入 `/verify`。任务、脚本生成和外部进程的输出不会被自动脱敏，请勿在日志中打印敏感值。

## 下载与安装

从 [GitHub Releases](https://github.com/liyw0205/fls-go/releases) 下载与平台匹配的归档及同一版本的 `SHA256SUMS`：

| 平台 | 归档后缀 | 状态 |
| --- | --- | --- |
| Linux x86_64 | `linux_amd64.tar.gz` | 本版本仅构建验证，未完成原生验收 |
| Linux ARM64 | `linux_arm64.tar.gz` | 本版本仅构建验证，未完成原生验收 |
| Termux ARM64 | `termux_arm64.tar.gz` | 实验性原生包，不等同于 Linux ARM64 包 |
| Windows x86_64 | `windows_amd64.zip` | 本版本仅构建验证，未完成原生验收 |
| Windows ARM64 | `windows_arm64.zip` | 仅构建验证 |

Termux 中不要使用 Linux 归档；在 proot 容器内使用对应 Linux 归档。不同平台和归档不能混装。

### 一键安装（Linux / Termux）

```sh
curl -fsSL -o fls-go-install.sh \
  https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh

sh fls-go-install.sh install
fls-go serve --listen 127.0.0.1:5700
```

脚本会检查并补齐必要的下载与解压工具，校验归档后安装，不自动启动服务。可在命令后追加：

```sh
sh fls-go-install.sh install --version v0.1.0-dev.22
sh fls-go-install.sh install --data-dir /absolute/path/to/data
```

默认情况下，Linux 将程序安装到可用的用户 PATH 目录，找不到时使用 `$HOME/.local/bin`；Termux 使用 `$PREFIX/bin`。数据目录默认是 `$HOME/fls-data`，Windows 是 `%LOCALAPPDATA%\fls-go`。

### 手动安装

Linux 示例：先校验归档，再使用新包中的管理器安装。替换版本号和目标平台后执行：

```sh
VERSION=0.1.0-dev.22
TARGET=linux_amd64

sha256sum --check --ignore-missing SHA256SUMS
tar -xzf "fls-go_${VERSION}_${TARGET}.tar.gz"
cd "fls-go_${VERSION}_${TARGET}"
./fls-goctl install --user --package-dir "$PWD" --no-start --json
"$HOME/.local/bin/fls-go" serve --listen 127.0.0.1:5700
```

Windows 请在 PowerShell 中校验和安装：

```powershell
Get-FileHash -Algorithm SHA256 .\fls-go_*.zip
Expand-Archive .\fls-go_*.zip -DestinationPath .
# 进入解压后的目录，按上一步得到的校验值与 SHA256SUMS 对照
.\fls-goctl.exe install --user --package-dir . --no-start --json
.\fls-go.exe serve --listen 127.0.0.1:5700
```

`fls-go` 与 `fls-goctl` 的职责不同：前者运行面板，后者负责安装、更新、卸载、服务控制和备份恢复。上面多条命令路径请按实际安装位置调整。查看可用选项：

```sh
fls-go --help
fls-goctl --help
```

## 使用

### 创建账户与登录

服务启动后打开 `http://127.0.0.1:5700/`，首次进入 `/setup` 设置管理员用户名和密码。

- 用户名：3–32 个 ASCII 字母、数字、下划线、点或连字符，区分大小写。
- 密码：8–32 个 Unicode 字符，不允许控制字符。
- 首次创建账户只允许通过本机 loopback 地址访问，不要通过代理或公网地址初始化。

登录后按提示进入 `/onboarding` 首次配置向导，可配置通知渠道和 Telegram / QQ / OneBot 机器人并完成身份测试，也可显式跳过。只有确认成功的测试或身份检测结果才用于完成对应步骤；创建配置本身不会自动完成向导或触发消息发送。

### 任务与脚本

- 在 `/tasks` 创建任务，填写名称、命令、Cron 表达式和可选配置。
- 常见的脚本任务命令使用 `task 相对路径.py`、`task 相对路径.sh` 等形式；脚本相对于数据目录下的 `scripts/` 解析，也可在面板中编辑脚本。
- 任务运行时会把任务 ID、任务名称和进程标识写入子进程环境变量，并保留全局环境变量、任务级环境变量和代理配置的优先顺序。
- Cron 任务按调度计划执行，不补跑服务停机期间错过的执行。
- “停止”是停止请求，不等于进程已经退出；页面会根据实际运行状态显示结果。写操作结果未知时先查询原请求或回执，确认前不要重复提交。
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

- 全局环境变量在 `/environment` 管理。值加密保存，接口只返回键名和修订信息；任务运行时才解密并传给脚本。
- 任务可在表单中覆盖自己的环境变量；全局变量、任务变量和代理设置的真实生效顺序见运行说明。
- `/dependencies` 检测 Python、Bash、Node.js 等可用运行器，并管理 Python 包安装任务。运行器缺失时，安装前会显示实际检测结果。
- `/proxies` 保存代理配置和检测结果。代理用于任务脚本时，具体环境变量和失效时行为见运行说明。

### 通知、机器人与账户安全

- 普通通知渠道在 `/notifications` 管理，支持测试、任务终态通知、系统事件通知、历史记录和人工重试。
- 机器人接入在 `/bots`：
  - Telegram：机器人令牌、会话/用户白名单、身份检测和绑定。
  - QQ：官方机器人凭证、场景绑定、身份检测和消息去重。
  - OneBot v11：反向 WebSocket 接入，独立 Token 和来源限制。
- Bot 只提供帮助、状态、任务列表等查询能力，不提供远程执行任意 Shell 任务的入口。
- `/security` 是账户安全页。可修改密码、启用或停用 TOTP、配置 Telegram 二次验证。敏感操作会撤销当前会话，完成后需要重新登录，旧验证码或旧会话不可继续使用。

## 更新、备份与卸载

### 更新

更新前停止服务，下载新版本的归档及对应的 `SHA256SUMS`，校验并解压。使用**新包中的** `fls-goctl`：

```sh
./fls-goctl update --user \
  --archive /path/to/fls-go_VERSION_TARGET.tar.gz \
  --checksums /path/to/SHA256SUMS \
  --no-start --yes --json
```

更新会保留数据与密钥，不支持同版本替换或降级。Windows 使用 `fls-goctl.exe` 和 ZIP 归档；更新路径、平台与命令示例见[运行说明](docs/RUNNING.md)。不要手动删除数据库锁文件或实例密钥来绕过占用和身份校验。

### 备份与恢复

创建业务备份必须先停止服务，再通过 `fls-goctl backup create` 执行：

```sh
# 创建备份
./fls-goctl backup create \
  --data-dir "$HOME/fls-data" \
  --output /path/to/private-backups/fls-go-backup.zip

# 检出备份内容，不写入目标目录
./fls-goctl backup preview \
  --archive /path/to/private-backups/fls-go-backup.zip

# 恢复到新的运行目录，不会覆盖已有目录
./fls-goctl backup restore \
  --archive /path/to/private-backups/fls-go-backup.zip \
  --target-dir /path/to/new-data \
  --yes --json
```

备份包含数据库、实例密钥、脚本、日志及业务数据，**不会给归档加密**，请妥善保存，不要上传到公共位置。恢复完成后需用恢复后的程序和数据目录启动服务；确认可用前不要覆盖原目录或删除原备份。更完整的备份、旧数据导入及恢复边界见[运行说明](docs/RUNNING.md)。

认证页面 `/backups` 可上传预览并明确确认恢复；在线 ZIP 与展开载荷各最多64 MiB，较大备份使用 CLI。恢复只发布到新同级目录，不替换或启动当前实例；响应丢失或结果未知时只查询原请求，不换键重试。页面不提供在线创建或下载备份。

### 卸载

先停止服务，再运行：

```sh
sh fls-go-install.sh uninstall --yes
```

手动安装时使用 `./fls-goctl uninstall --user --yes --json`（Windows 使用 `fls-goctl.exe`）。卸载会移除程序和入口，但默认保留数据目录；未实现的 `--purge-data` 不会被接受。删除用户脚本和解释器前请自行确认数据。

## 常见问题

- **启动后无法初始化**：确认服务监听的是 `127.0.0.1`，并且你是从本机访问；不要把首次初始化开放到公网。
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
