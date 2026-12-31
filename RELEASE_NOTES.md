本版把面板接入与自动化接口补齐：长期 API 令牌、Cron 下次执行预览、通知渠道离线校验，以及面向反向代理部署的受信反代模式与诊断。

### 本版变化

- 长期 API 令牌（schema42）：账户安全页可创建命名的只读 / 读写令牌，明文只在生成时显示一次，数据库仅存 SHA-256 摘要，可随时删除并立即失效。外部脚本使用 `Authorization: Bearer fls_<64hex>` 调用业务 API；只读令牌只能查询，任何令牌都不能访问账户或设置管理接口，令牌管理需要真实登录会话和当前密码。
- 受信反向代理模式：`serve --trusted-proxies CIDR[,CIDR...]`（默认空）允许在反向代理终止 TLS 后明文回源；仅当直连来源命中配置 CIDR 且只带一个 `X-Forwarded-Proto: https` 时，才按 HTTPS 判定同源校验与会话 Cookie Secure。X-Forwarded-For 等地址头、登录限流、审计和本机初始化限制不受影响。系统设置页显示已配置 CIDR 与最近采信统计（只保留计数与布尔值，不保存地址或头内容）。
- Cron 下次执行预览：任务表单新增“预览下次执行”，按面板时区与时间校准显示未来若干次触发时间；`GET /api/v1/schedule/preview` 复用调度器同一套解析规则，非法表达式明确报错，不修改计划、不执行任务。
- 通知渠道离线校验：通知列表新增校验入口，`GET /api/v1/notifications/{id}/validate` 检查必填项、URL、模板、请求头、SMTP 与 Telegram 格式，不联网、不发送、不产生作业；返回字段级问题且不回显配置值。
- 文档与测试：RUNNING / README 同步新接口与说明，补充 Go 与 Web 测试，schema 版本更新到 42 并同步旧备份迁移夹具。

### 下载 / Downloads

- 标准包：`fls-go_0.1.5_linux_amd64.tar.gz`、`fls-go_0.1.5_linux_arm64.tar.gz`、`fls-go_0.1.5_termux_arm64.tar.gz`、`fls-go_0.1.5_android_module_arm64.zip`，配 `SHA256SUMS` 校验。
- 精简包（3 个裸程序）：配 `SHA256SUMS-lite` 成套校验。
- 完整清单与逐目标验证记录见 `release-manifest.json`；容器归档仍使用独立的 `runtime-v1` 发布，本版未改动。

### 验证范围（诚实说明）

本正式版基于本机全量验证：Go 单元/契约/集成、前端单测与构建、安装与发布链集成测试全部通过。四个目标在干净原生主机上的生命周期烟测仍未执行，`release-manifest.json` 中 `native_smoke` 一律为 false；受信反代、API 令牌、Cron 预览与通知校验的浏览器/真机端到端验收同样待设备。请先在隔离目录试用再用于重要工作负载。

### English summary

Long-lived API tokens (named read-only or read+write, SHA-256 stored, shown once, revocable, blocked from account/settings endpoints), trusted reverse-proxy mode via `--trusted-proxies CIDR[,CIDR...]` with read-only diagnostics on the settings page, cron next-run preview in the task form and `GET /api/v1/schedule/preview`, and offline notification channel validation (`GET /api/v1/notifications/{id}/validate`, no network, field-level issues, no echoed values); schema 42. Published on local full verification; clean-host native smoke reports and on-device acceptance of the new flows are still pending — trial in an isolated directory first.
