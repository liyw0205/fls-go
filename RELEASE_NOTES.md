## fls-go v0.1.3

本版聚焦面板接入方式与批量操作体验，并把英文界面推进到核心域。历史版本说明见各 Release 自带的 RELEASES.md 资产。

### 本版变化

- 内置 HTTPS：`fls-go serve --tls-cert/--tls-key` 在同一监听端口启用 HTTPS（HTTP/1.1 与 HTTP/2，TLS 1.2+）。启动前校验证书与私钥配对、有效期与私钥权限（须属主可读，0600/0400），不通过即拒绝启动、不降级明文。TLS 下会话 Cookie 自动带 Secure；仍不信任 X-Forwarded-* 头。
- 任务跨页批量选择：任务列表的选择集跨分页保留并随刷新同步修订；支持本页全选、按当前筛选全选（单次批量上限 100，超出如实提示）、跨页计数与一键清除；危险操作仍必须先预览再确认。
- 英文界面（增量）：外壳导航、登录/初始化/验证页与任务域（列表、筛选、批量操作）随界面语言切换；首开按浏览器语言自动选择，支持面板内 中文/English 切换并持久化；其余视图保持中文原文。
- proot 运行环境组装：实现 OCI 多层镜像 whiteout 合并语义（`.wh.` 删除标记与目录不透明标记，锚点文件按最上层取值）；当前锁定镜像仍为单层，既有产物行为不变。

### 下载 / Downloads

- 标准包：`fls-go_0.1.3_linux_amd64.tar.gz`、`fls-go_0.1.3_linux_arm64.tar.gz`、`fls-go_0.1.3_termux_arm64.tar.gz`、`fls-go_0.1.3_android_module_arm64.zip`，配 `SHA256SUMS` 校验。
- 精简包（3 个裸程序）：配 `SHA256SUMS-lite` 成套校验。
- 完整清单与逐目标验证记录见 `release-manifest.json`。

### 验证范围（诚实说明）

本正式版基于本机全量验证：Go 单元/契约/集成测试、前端单测与 Playwright e2e、安装脚本套件、发布链集成（确定性构建、篡改拒绝、身份绑定）全部通过。四个目标在干净原生主机上的生命周期烟测仍未执行，`release-manifest.json` 中 `native_smoke` 一律为 false；请在隔离目录试用后再用于重要工作负载。

## fls-go v0.1.3

Built-in HTTPS (`serve --tls-cert/--tls-key`, HTTP/1.1 + HTTP/2, strict pre-start validation of the key pair and private-key permissions), cross-page bulk task selection with filter-wide select-all (cap 100 per operation), incremental English UI covering the shell, auth pages and the task domain with browser-language detection and a persistent switcher, and OCI whiteout merge semantics in the proot runtime assembler (the locked image stays single-layer, existing artifacts unchanged). Published on local full verification; native smoke reports on clean hosts are still pending, so `native_smoke` stays false — trial in an isolated directory before critical workloads.
