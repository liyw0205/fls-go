本版改进任务编辑页：可以在面板里直接编辑任务环境变量，长表单改为分区导航，选择类控件改用浮窗。

### 本版变化

- 任务环境变量可编辑：任务编辑页新增「代理与环境变量」分区，可新增变量、覆盖已有键的值或删除某个键。变量值仍加密保存且不回显，留空表示保持原值；没有改动时保存请求完全不带 `env` 字段，因此改名称、备注不会清空既有变量。
- 接口契约调整：`tasks` 创建/更新的 `env` 改为按键补丁（字符串=新增或覆盖，`null`=删除，省略=不改动），不再因为提交部分变量而删掉其余键。
- 编辑页布局：分成基本信息 / 命令与配置 / 定时规则 / 代理与环境变量 / 通知 / 其他设置六个分区，顶部提供粘性分区导航（点击跳转、滚动高亮）；启用与置顶开关上移到名称、备注之后；编辑页右上角不再放「新建任务」。
- 选择类控件浮窗化：代理选择、通知自定义渠道、合集筛选与批量移动目标、功能代理和下载加速源，统一改成点击触发行打开叠加对话框，不再在卡片中间向下展开把后续字段挤走；搜索、分页、清除、延迟测试与未知请求恢复逻辑保持不变。
- 端到端测试：在 360px 手机视口验证环境变量真实生效（改备注不清空、覆盖/删除/新增后执行输出确实变化）、分区导航可用、浮窗开合正常且页面无横向滚动。

### 下载 / Downloads

- 标准包：`fls-go_0.1.7_linux_amd64.tar.gz`、`fls-go_0.1.7_linux_arm64.tar.gz`、`fls-go_0.1.7_termux_arm64.tar.gz`、`fls-go_0.1.7_android_module_arm64.zip`，配 `SHA256SUMS` 校验。
- 精简包（3 个裸程序）：配 `SHA256SUMS-lite` 成套校验。
- 完整清单与逐目标验证记录见 `release-manifest.json`；容器归档仍使用独立的 `runtime-v1` 发布。数据库仍为 schema 42，升级不涉及迁移。

### 验证范围（诚实说明）

本正式版基于本机全量验证：Go 单元/契约/集成、前端单测与构建、49 项浏览器端到端测试全部通过。四个目标在干净原生主机上的生命周期烟测仍未执行，`release-manifest.json` 中 `native_smoke` 一律为 false；本次界面验收覆盖本机 Chromium 的 360px 与 1280px 视口，未覆盖真机浏览器与其他浏览器内核。请先在隔离目录试用再用于重要工作负载。

### English summary

Task environment variables are now editable in the task editor (add / overwrite / delete per key; values stay write-only and untouched keys are never rewritten), the long form is split into sections with a sticky section navigator, enable/pin moved up, and all selection pickers (proxy, notification channels, collections, service/accelerator proxies) open as overlay dialogs instead of expanding inline. `env` on task create/update became a per-key patch. Verified by full local gates plus 360px and 1280px browser end-to-end runs; clean-host native smoke reports remain pending.
