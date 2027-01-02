# CI 与平台生命周期验收

## 2027-01-01 核对记录

本地基线 `0378458`，工作树含未提交开发内容。只读查询了公开仓库。`gh api repos/{owner}/{repo}/actions/permissions` 返回 `enabled=false`，`gh workflow list --all` 列出的 CI、Release、Android Module Candidate 均为 `disabled_manually`。仓库自托管 runner 数为 0，工作流指定 GitHub 托管的 `ubuntu-24.04` 和 `ubuntu-24.04-arm`。账单汇总接口返回 404 并提示缺 `user` 权限，无法确认剩余额度。排队原因未查明。

- [Release 51967252049](https://github.com/liyw0205/fls-go/actions/runs/51967252049) 的 `v0.1.1` 在 `validate-tag` 报 `No verified targets for this channel`，退出 1。后续所有 job 跳过。此历史失败发生在生成矩阵之前。
- [51967063994](https://github.com/liyw0205/fls-go/actions/runs/51967063994)、[51963459602](https://github.com/liyw0205/fls-go/actions/runs/51963459602) 和 [Android 候选 50327699306](https://github.com/liyw0205/fls-go/actions/runs/50327699306) 查询时仍 queued。恢复 Actions 前需由维护者核实旧任务的事件、tag、发布意图及是否仍可能运行。
- [CI 48731864727](https://github.com/liyw0205/fls-go/actions/runs/48731864727) 在旧提交上执行过 Web 类型、单测、依赖审计、构建、Go 测试、vet、race、actionlint、govulncheck、服务测试和 amd64 打包集成与 Playwright。当前提交没有这些远端结果。历史 CI 也没有验证当前 tag 发布资产。

## 2027-01-02 本地优化轮次补充

本轮只在仓库隔离夹具和临时运行目录操作，不修改 GitHub 设置/runner、生产服务、数据或网盘。空设备路径在一个本地工具执行环境中丢失，已确认这是命令启动环境异常；未发现新测试会删除/替换宿主设备，清理/文件测试均限定在 Go `t.TempDir` 或 Playwright 临时运行根。此环境异常修复后，10个受影响 Go 包通过完整定向串行回归；包含 task 命令与真实受管账号进程、订阅同步/清单安装、环境多账号、操作/清理、WebDAV 计划/轮转、通知事件及相关存储/迁移。

定向 `-race` 无法在当前 Android 15/aarch64 用户空间启动：Go ThreadSanitizer 输出 `unsupported VMA range; Found 39 - Supported 48`，失败发生于各包测试初始化之前，不是业务 race 断言。该结果不代表 race 通过，完整 race 仍需在具有48位 VA 的受支持 Linux runner 上执行；当前 GitHub Actions 全局禁用，无法远端补跑。

补充全量本地门禁证据：`GO_TEST_PARALLEL=2 bash scripts/check-local.sh` 于2027-01-02退出0；包含仓库/缓存测试布局、gofmt、`git diff --check`、Web 类型检查、全部 69 个 Vitest 文件/746 项测试、Vite 构建、17 个 workflow/layout 契约测试，以及 `./cmd/... ./internal/...` 所有 Go 包串行测试。Web bundle 638.96 kB（gzip 202.81 kB）并触发 Vite 大块与 ineffective dynamic import 警告，但构建退出0。之后全包 `node scripts/go-tests.mjs vet -p 1 ./cmd/... ./internal/...` 退出0，`npm audit --audit-level=low` 为0 vulnerabilities，actionlint退出0，govulncheck在升级 `golang.org/x/net` 到 v0.64.0 后报告 `No vulnerabilities found`。当前 Android 用户空间 race 仍不可运行，见上文。最终以显式隔离 E2E 二进制执行的 Chromium 全套 87 项为通过；此前共用临时二进制被 teardown 清理导致的一次全套失败不计入业务失败，后续独立二进制运行退出0。

### 2027-01-02 v0.1.12 本地发布记录

GitHub Actions 仍为 `enabled=false`、三个工作流 `disabled_manually`，tag 不会触发远端流水线，因此本次 `v0.1.12` 由本机按同一套发布脚本构建与校验后手工发布，没有远端 CI、远端 Playwright 或远端发布资产验证。

- 发布提交 `2c3b889bb5181870819c106bcc89fe972b061425`，tag `v0.1.12` 指向该提交（此前一个提交 `8275d97` 的发布说明误留了 v0.1.11 整段旧内容，在无 Release、Actions 关闭的前提下修正说明并强制移动 tag，见下方「发布说明修正」）。
- 本机用仓库锁定工具链构建：Go 1.26.12（`/usr/local/go/bin`，与 `packaging/toolchains.json` 一致）、Node 24.15.0 与 npm 11.17.0（本机系统 Node 为 24.22.3 / npm 11.19.1，与锁定值不符，另行下载官方 Node 24.15.0 并安装 npm 11.17.0 后才运行发布脚本）。
- `node packaging/build-web.mjs --tag v0.1.12 --commit 2c3b889...` 生成绑定版本/提交的 `web/dist`（sha256 `95941d67e5d75809421ef3e237aa40230f4ad456c03dc594576115316311907b`）。
- `node packaging/build-release.mjs` 与 `node packaging/verify-release.mjs` 生成并校验四个目标归档，`publishable: true`、`missing_native_smoke: []`、schema max 52；四个目标均为 `verification.status: build_only`。`node packaging/build-variants.mjs` 生成三个 Lite 裸程序。
- `node packaging/publish-release.mjs --phase prepare/publish` 创建草稿、上传 11 个资产（4 标准包、3 Lite、`SHA256SUMS`、`SHA256SUMS-lite`、`RELEASES.md`、`release-manifest.json`），逐个回读校验大小与 SHA256 后发布为 latest。
- 已发布：<https://github.com/liyw0205/fls-go/releases/tag/v0.1.12>，2027-01-02T06:55:17Z，非草稿、非预发布，资产名与本地清单一致。
- 本次环境访问 Docker registry 失败，Android 模块 ZIP 所需的 rootfs 层取自本机既有副本，先核对与 `debian-rootfs.lock.json` 一致的 sha256 `48fb00926fe468d83ca04ee6775f36350d17e0f328dfcb03aadb5de0c52ae3f6`，再放入 `dist/cache/module-rootfs/`，由 `ensureModuleRootfs` 再次校验后使用；未走在线拉取路径。
- 未验证项与本轮前文一致：四个目标的干净原生主机生命周期、Linux systemd、原生 Termux、Magisk/KernelSU 模块与 D13 均未在目标设备执行；`-race` 仍因当前 Android 用户空间 39-bit VA 无法启动。

发布说明修正：`8275d97` 的 `RELEASE_NOTES.md` 在 v0.1.12 段落后残留了 v0.1.11 的整段内容（含「schema 升级到 47」与 `fls-go_0.1.11_*.tar.gz` 下载名），会让 Release 正文和 `RELEASES.md` 资产给出错误的 schema 与文件名。提交 `2c3b889` 只删除这段残留，本地 workflow/layout 契约测试 17 项重跑通过，随后 `main` 与 tag 一并更新并重新构建全部资产；已在发布后确认 `RELEASES.md` 不再包含 `0.1.11`。

可重复的只读查询和本地检查如下。在已安装 Web 锁定依赖的仓库根运行，使用仓库指定的 Go 和 Node。省略集成环境变量时，原生和打包集成用例会按条件跳过。

```sh
gh workflow list --all
gh api repos/{owner}/{repo}/actions/permissions
gh run list --limit 12 --json name,event,headSha,status,conclusion,url
gh run view 51967252049 --log-failed
gh api repos/{owner}/{repo}/actions/runs/48731864727/jobs --jq '.jobs[] | [.name,.conclusion,.steps[].name]'
node --test --test-concurrency=1 tests/workflows.test.mjs tests/test-layout.test.mjs tests/smoke.test.mjs tests/publisher.test.mjs tests/release.test.mjs tests/installer.test.mjs tests/proot-sources.test.mjs
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 -shellcheck= -pyflakes= .github/workflows/*.yml
```

CI 仅手动触发。Release 还监听 `v*` push。两者均从同次工作流的 Web dist 执行 Go 格式检查、构建、测试、vet、race、actionlint 和 govulncheck。Web job 执行 typecheck、测试、`npm audit --audit-level=low`。Playwright 与打包集成只在 amd64 执行。Release 对每个选中目标构建归档，始终以 `--require-smoke` 校验资产。当前四个目标的 `native_smoke` 均为 false，`has_smoke=false` 时只跳过原生矩阵与其报告下载，资产记录为 `build_only`。有目标则必须完成原生矩阵与报告校验。缺输出、失败、取消或其他依赖跳过均不能放行。

远端续验需要维护者授权、启用仓库和相应工作流、确认托管 runner 可用，并将变更放到获准验证的分支。优先运行无发布权限的 CI，记录链接及每一步结果。Release 手动 `dry_run=true` 会检出**已有 tag** 的源码和打包脚本，旧 tag 不包含这次新输出，不能证明新版本通过。禁止靠创建或推送真实 tag 试跑。同一版本应选择一个 publisher，自动发布启用时不要并行走本机发布。正式烟测报告只能由原生发布脚本生成，以下探针不生成报告，也不修改平台清单。

## 设备与证据

本轮主机为 Ubuntu 用户空间、aarch64、Android 15 内核，缺少 systemd 和独立原生 Termux shell。没有获准刷入的 root 测试设备。下列各项均未在目标主机执行。`sh scripts/platform-acceptance.sh host TARGET` 本机五项均退出 1。脚本只进行前置检查，`health` 读取回环接口，`capture` 仅新建私有密钥指纹文件，`retained` 比对指纹与 SQLite 文件头。保留业务数据还需登录核对合成记录。

| 目标 | 安装 / 启动 | 升级 / 恢复 | 留存 / 卸载 | 所需环境 |
| --- | --- | --- | --- | --- |
| `linux_amd64` | 未跑 | 未跑 | 未跑 | 干净 x86_64 systemd 主机、普通 sudo 账户 |
| `linux_arm64` | 未跑 | 未跑 | 未跑 | 干净 aarch64 systemd 主机、普通 sudo 账户 |
| `termux_arm64` | 未跑 | 未跑 | 未跑 | 干净的原生 Termux arm64 账户 |
| `android_module_arm64` | 未跑 | 未跑 | 未跑 | Magisk、KernelSU 各记录一次原生 ZIP 流程 |
| `d13_arm64` | 未跑 | 未跑 | 未跑 | 旧 PRoot 模块候选包与获准的 root 设备 |

只在可还原的隔离测试环境操作。使用可信来源的合成账户、私有备份目录和独立端口，禁止接入生产目录。新装可能监听所有网卡，先隔离网络。准备 A、B 两个递增版本的同架构完整包、对应 SHA256SUMS、提交 SHA、经过校验的解包目录，保留 `fls-go_VERSION_TARGET` 名称。管理器为包内的单程序 `fls-go`。跨 schema 时从安装根外使用对应版本管理器。`health` 需 curl、jq，可从同一设备的普通 Termux 运行。`capture` 和 `retained` 需能读取测试目录，依赖 dd、wc、sha256sum。将探针复制到测试主机，设置 `probe` 为其绝对路径。

```sh
sh "$probe" host "$target"
sh "$probe" health "$platform" "$version" "$commit" 5700
sh "$probe" capture "$data" "$private/key.baseline"
sh "$probe" retained "$data" "$private/key.baseline"
```

`version` 不带 v，`commit` 用预先确认的完整 SHA。Linux 的 `platform` 与目标相同，Termux 和原生 ZIP 为 `android_arm64`，D13 运行的是 `linux_arm64`。首次启动后创建一个禁用的手动任务，记下名称和 ID 并执行一次 `capture`。每次重启、更新、恢复后运行 `health`，核对新实例 ID、版本、提交、schema，执行 `retained` 并检查原账户、合成任务及脚本仍存在。卸载后确认服务与入口已移除，再执行 `retained`。记录日期、设备/系统与管理器版本、包名与摘要、步骤、退出码和异常。指纹、密钥、令牌、备份 ZIP 与原始日志留在私有目录。

## Linux systemd 和 Termux

对每个架构从相同的干净快照分别做离线和在线两轮。以下 `$A`、`$B` 为解包目录绝对路径，`$archiveB` 和 `$sumsB` 指向 B 的压缩包和校验文件，`$tagB` 为已发布稳定版本。首次安装前核实没有同名实例、服务、入口与已有数据。

```sh
# Linux systemd。普通用户通过 sudo 操作，核验服务 User 为原普通用户。
data=/var/lib/fls-go
sudo "$A/fls-go" install --system --package-dir "$A" --no-start --json
systemctl is-enabled fls-go.service
systemctl show fls-go.service -p User -p ActiveState
sudo "$A/fls-go" service start
"$A/fls-go" service status --json
```

核对注册后尚未启动，手动启动后先按上文建记录并采集基线。验证 CLI `service restart`、面板 `/service` 的重启和停止、原回执及实例切换。手动启动后重启主机，确认开机自启。先以错误校验文件做一次预检，确认更新失败且原活动实例 ID 不变，再执行正确更新。每轮只选下列一条更新命令，检查更新后恢复活动状态。另从停止状态更新并确认仍停止。

```sh
sudo "$B/fls-go" update --system --archive "$archiveB" --checksums "$sumsB" --no-start --yes --json
# 在线轮次从 A 快照开始
sudo "$B/fls-go" update --system --repo liyw0205/fls-go --version "$tagB" --channel stable --no-start --yes --json
```

```sh
# Termux，从原生 shell 运行。首次启动在前台，另开会话检查。
data="$HOME/fls-data"
"$A/fls-go" install --user --package-dir "$A" --data-dir "$data" --no-start --json
"$PREFIX/bin/fls-go" serve --listen 127.0.0.1:5700 --data-dir "$data"
# 完成基线检查，Ctrl-C 停服。每轮仅选一条更新命令。
"$B/fls-go" update --user --archive "$archiveB" --checksums "$sumsB" --yes --json
"$B/fls-go" update --user --repo liyw0205/fls-go --version "$tagB" --yes --json
"$PREFIX/bin/fls-go" serve --listen 127.0.0.1:5700 --data-dir "$data"
```

恢复验收时停止服务，Linux 用 `sudo "$B/fls-go" service stop`，Termux 用 Ctrl-C。以数据所属普通用户在新私有目录操作。恢复到新根后必须实际启动并登录核对，原根保留。

```sh
"$B/fls-go" backup create --data-dir "$data" --output "$private/check.zip" --json
"$B/fls-go" backup preview --archive "$private/check.zip" --json
"$B/fls-go" backup restore --archive "$private/check.zip" --target-dir "$private/restored" --yes --json
sh "$probe" retained "$private/restored" "$private/key.baseline"
"$B/fls-go" serve --listen 127.0.0.1:15702 --data-dir "$private/restored"
# 检查 15702 的 health 与合成记录，Ctrl-C 停服，再按平台执行对应卸载。
sudo "$B/fls-go" uninstall --system --yes --json
# Termux 使用下行
"$B/fls-go" uninstall --user --yes --json
sh "$probe" retained "$data" "$private/key.baseline"
```

Linux 核对 `/usr/local/bin/fls-go`、`/opt/fls-go/current/fls-go` 和 unit 已移除。Termux 核对 `$PREFIX/bin/fls-go`、`$HOME/.local/lib/fls-go/current/fls-go` 已移除。对保留的运行根再次用外部程序隔离启动并核对任务。

## Android 模块和 D13

在获准的测试机上通过管理器 App 安装，分轮还原快照，不同时占用 5700。两条路径分别使用以下变量。

```sh
# 原生发布 ZIP
module=/data/adb/modules/fls-go-native
data=/data/adb/fls-go-native
# 旧链路 D13 候选 ZIP 另开一轮
module=/data/adb/modules/fls-go
data=/data/adb/fls-go/data-root
```

1. 记录管理器版本，检查 A、B 归档及摘要。D13 额外用受信任的 `fls-go proot inspect-module --archive "$zip" --json` 检查候选。原生包不走该入口。
2. App 刷入 A 后重启，先执行 `sh "$module/action.sh" status` 和 `health`，确认没有手动启动也能就绪。建合成任务并 `capture`。用 `action.sh stop` 和 `start` 检查启停。D13 的 `start` 是前台监督进程，另开终端核实。原生 ZIP 另检查安装解释器、运行脚本、重启后 `/data/linux/fls-go` 的 proc、sys 和数据绑定恢复。
3. App 升级至 B 并重启，核实 `status`、`health`、`retained`、原有任务和实际执行结果。禁用模块重启确认停服，重新启用重启验证恢复。原生 ZIP 另按上面的停服备份与恢复流程验证合成记录，用模块目录下的程序并使用独立私有测试路径。
4. D13 另在可还原快照上演练中断恢复。记录原部署摘要、候选 ZIP 摘要与 pending 状态。仅在确认存在对应未完成操作后，使用原 ZIP、原参数经管理器续装，重启并核对部署、实例、任务和数据。没有中断条件则将该项留为未验，未知结果不重发。
5. App 卸载并重启，检查模块入口消失、原端口停止、独立数据根仍可 `retained`。重新安装同版并登录核实合成记录，随后按测试机约定还原快照。分开记录 Magisk 和 KernelSU 结论。
