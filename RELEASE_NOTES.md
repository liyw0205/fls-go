## v0.1.0-dev.37 更新内容

- **发行包内移除 `manifest.json`**：版本、commit、构建时间、平台架构、数据库 schema 兼容范围等信息直接内嵌在 `fls-go` 二进制中。
  - 命令行安装/更新（`fls-go install` / `fls-go update`）改为直接静态读取二进制内嵌身份进行校验，并支持安装目录快照与失败回滚。
  - 下载完整性继续由 Release 页面上的 `SHA256SUMS` 文件校验。
  - 一键安装脚本自动根据系统架构（`x86_64`、`aarch64`、Termux arm64）识别并下载对应平台的包。
- 至此 Full 完整包内容精简为：`fls-go` 二进制 + 运行说明 `RUNNING.md` + 第三方许可说明（`THIRD_PARTY_NOTICES`），Lite 仍为单个二进制。
