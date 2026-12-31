本版修复 v0.1.5 任务编辑页在手机上显示 Webhook 卡片时的横向溢出。

### 本版变化

- Webhook 卡片横向溢出修复：长说明里的触发地址与一次性完整 URL 现在自动换行，操作按钮在窄屏下换行并均分宽度，页面不再被拉宽或出现横向滚动。
- 端到端测试新增校验：在 360px 手机宽度下，生成 Webhook 前后任务编辑页都不超出视口。

### 下载 / Downloads

- 标准包：`fls-go_0.1.6_linux_amd64.tar.gz`、`fls-go_0.1.6_linux_arm64.tar.gz`、`fls-go_0.1.6_termux_arm64.tar.gz`、`fls-go_0.1.6_android_module_arm64.zip`，配 `SHA256SUMS` 校验。
- 精简包（3 个裸程序）：配 `SHA256SUMS-lite` 成套校验。
- 完整清单与逐目标验证记录见 `release-manifest.json`；容器归档仍使用独立的 `runtime-v1` 发布。

### 验证范围（诚实说明）

本正式版基于本机全量验证：Go 单元/契约/集成、前端单测与构建、安装与发布链集成测试全部通过。四个目标在干净原生主机上的生命周期烟测仍未执行，`release-manifest.json` 中 `native_smoke` 一律为 false；Webhook 卡片的浏览器验收只覆盖本机 Playwright 360px 视口。请先在隔离目录试用再用于重要工作负载。

### English summary

Fixes horizontal overflow of the Webhook card in the task editor on phones (long URL wraps, action buttons wrap/equal width on narrow screens), with an e2e check at 360px before and after issuing a webhook. Published on local full verification; clean-host native smoke reports remain pending — trial in an isolated directory first.
