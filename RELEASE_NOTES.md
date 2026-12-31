本版给在线脚本目录加上「分类」：脚本源 fls-scripts 的 `category` 字段现在会进入面板，并能按分类筛选。

### 本版变化

- 目录条目带分类：`GET /api/v1/online-scripts` 的每个脚本始终返回 `category`，空字符串表示源没有给出分类；响应新增 `categories` 汇总（当前搜索词下出现的分类与计数，按名称排序，未分类排在最后，计数不受已选分类影响）。
- 筛选能力：`q` 现在也会匹配分类名（搜「网盘」能出全部网盘脚本）；新增 `category` 查询参数做精确筛选，大小写不敏感、不做前缀匹配，`category=未分类` 或 `none` 命中源里没有给分类的脚本，空值等于不过滤；参数校验与 `q` 同规则（≤200 字节、拒绝控制字符），非法值返回 400。
- `/online-scripts` 页面在搜索框下方新增分类 chip 一排（全部 / 各分类 / 未分类，带计数），点选写入地址栏并回到第 1 页，翻页保留所选分类；脚本卡片与详情弹窗显示分类，未分类不显示徽标。
- 兼容与降级：分类属于可选展示元数据，源缺字段、超长（>40 字符）或含控制字符时按空分类处理，不会让整份目录刷新失败；发布快照的 `metadata` 仅在脚本真有分类时才多出该键，因此旧条目的版本哈希保持不变，已绑定的安装/导入快照不会被无谓地判为过期。注意源本身内容变化会改变目录版本，需要刷新后重新选择，这是数据变化而非本次改动引入的行为。
- 契约同步：`docs/online-scripts-openapi.json` 的 `Script`、新增 `ScriptCategory`、`Catalog` 与 GET 参数已同步；运行说明写明筛选与降级语义。

### 下载 / Downloads

- 标准包：`fls-go_0.1.8_linux_amd64.tar.gz`、`fls-go_0.1.8_linux_arm64.tar.gz`、`fls-go_0.1.8_termux_arm64.tar.gz`、`fls-go_0.1.8_android_module_arm64.zip`，配 `SHA256SUMS` 校验。
- 精简包（3 个裸程序）：配 `SHA256SUMS-lite` 成套校验。
- 完整清单与逐目标验证记录见 `release-manifest.json`；容器归档仍使用独立的 `runtime-v1` 发布。数据库仍为 schema 42，升级不涉及迁移。

### 验证范围（诚实说明）

本正式版基于本机全量验证：Go 单元/契约/集成（含新增分类透传、筛选、降级、旧缓存快照可核验用例）、前端 60 文件 705 项单测与构建、49 项 Playwright 端到端全部通过。另用真实 fls-scripts 目录（22 条，含 5 个分类）在 360px Chromium 验证 chip 渲染、点选筛选与搜索联动后确认；该联网用例依赖外部源，未纳入常驻门禁。四个目标在干净原生主机上的生命周期烟测仍未执行，`release-manifest.json` 中 `native_smoke` 一律为 false。请先在隔离目录试用再用于重要工作负载。

### English summary

The online script catalog now carries the source's optional `category`: every item always exposes it (empty = none), the response adds a `categories` summary, `q` also matches category names, and a new `category` query parameter filters by exact, case-insensitive name (`未分类`/`none` selects uncategorized items). The `/online-scripts` page gains a category chip row that stays in the URL and resets paging, and cards show the category badge. Malformed source values degrade to empty instead of failing the whole refresh, and published snapshots only change bytes for scripts that actually gained a category, so old version hashes keep verifying. Verified by full local gates plus a live-CDN browser check; clean-host native smoke reports remain pending.
