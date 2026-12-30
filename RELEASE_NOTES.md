本版把「跑脚本的 Linux 环境」在 Android/Termux 两条路都接进了产品：安装时可选档，装完后面板直接管。

### 本版变化

- 任务 Webhook 触发：每个任务可生成一个一次性展示的令牌地址，外部系统 `POST /api/v1/webhooks/<令牌>` 即可触发执行（无需登录、请求体忽略、每分钟 6 次限速）；走手动执行同一链路——排队、并发、超时、重试、通知、历史全部一致；轮换或删除立即失效，任务删除级联清理（schema41）。任务编辑页提供生成/轮换/删除与复制入口。
- proot 容器纳入面板：Termux 装了 runtime 容器档后，面板「运行环境」的检测、apt 安装解释器、pip 包管理与任务脚本执行自动落到容器内；状态接口新增 `environment`（host|chroot|proot），页面明示当前落点。模块 chroot 与 proot 容器互斥择一，容器缺席时行为与旧版一致。
- Magisk/KernelSU 刷入音量键选档：管理器内安装时按音量上键 = 首次开机后台从容器发布下载完整档（5 源加速回退 + SHA-256 校验）；音量下或不按键 = 默认不下载，之后可用 `action.sh container full` 或面板补装。
- HTTPS 增强：`serve --tls-redirect PORT|HOST:PORT` 可另开明文监听，把全部请求按校验过的 Host 以 308 指向 HTTPS；不运行业务、不设 Cookie、不信任转发头。
- 容器发布体系（runtime-v1，独立于程序版本）：proot 基础档（Python 就绪）/完整档 与 chroot 锁定 rootfs 兜底件；一键脚本首次安装自动 ensure（`FLS_GO_CONTAINER=python|full|skip`），脚本内 GitHub 下载默认经过 5 个实测加速源、失败逐源回退、最后直连（详见 docs/RUNNING.md）。

### 下载 / Downloads

- 标准包：`fls-go_0.1.4_linux_amd64.tar.gz`、`fls-go_0.1.4_linux_arm64.tar.gz`、`fls-go_0.1.4_termux_arm64.tar.gz`、`fls-go_0.1.4_android_module_arm64.zip`，配 `SHA256SUMS` 校验。
- 精简包（3 个裸程序）：配 `SHA256SUMS-lite` 成套校验。
- 完整清单与逐目标验证记录见 `release-manifest.json`；容器归档在独立的 `runtime-v1` 发布中。

### 验证范围（诚实说明）

本正式版基于本机全量验证：Go 单元/契约/集成、前端单测与 Playwright e2e、安装脚本套件、发布链集成（确定性构建、篡改拒绝、身份绑定）全部通过。四个目标在干净原生主机上的生命周期烟测仍未执行，`release-manifest.json` 中 `native_smoke` 一律为 false；Webhook/proot 面板/音量键的真机端到端验收同样待设备。请在隔离目录试用后再用于重要工作负载。

### English summary

Task webhook triggers (per-task token URL, public POST, 6/min rate limit, full manual-run lifecycle), the panel now detects/installs/runs through an installed proot container on Termux (new `environment` field: host|chroot|proot), Magisk volume-key container pick on flash (volume up = fetch the full tier on first boot via the five-mirror accelerator chain with SHA-256 verification), `serve --tls-redirect` for 308 HTTP→HTTPS signposting, and the detached `runtime-v1` container release. Published on local full verification; clean-host native smoke reports and on-device acceptance of the new flows are still pending — trial in an isolated directory first.
