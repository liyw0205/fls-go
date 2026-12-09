# 运行基础工程

当前交付服务健康诊断、版本查询、SQLite 存储与秘密加密边界，以及基础离线安装管理，没有认证、任务调度或业务 API。公开预发布见仓库 Releases；三核心平台已有基础离线 smoke，正式部署仍待独立验收。请使用独立运行目录，保持默认本机监听，不接入真实工作负载。

## 从源码构建

工具链版本见 `packaging/toolchains.json`：Go 1.26.12、Node 24.15.0、npm 11.17.0。先构建 Web，再构建依赖内嵌资产的 Go 程序：

```sh
npm --prefix web ci
npm --prefix web run build
go build -trimpath -o bin/fls-go ./cmd/fls-go
go build -trimpath -o bin/fls-goctl ./cmd/fls-goctl
```

构建后的程序运行不需要 Node.js。Windows 输出文件使用 `.exe` 后缀。当前没有 Termux 原生发行包；Android 工具链或运行检查不能代替 Linux、Windows 的独立部署验收。

归档原生检查同时核对宿主内核、CPU 和 Node 的 ELF/PE 文件头，不只信任平台标签。Linux 检查要求可读取内核/proc 证据、常规 Linux 加载器且进程未被跟踪；Windows 检查要求系统 Windows PowerShell 和可用的只读 CIM 查询。成功报告含 `native_host`，缺少或矛盾的宿主证据会阻止核验和发布。这些检查不是签名或可信宿主证明。

## 启动与检查

```sh
./bin/fls-go version --json
./bin/fls-goctl version --json
./bin/fls-go serve --listen 127.0.0.1:15700 --data-dir "$PWD/.test-fls-go/manual"
```

浏览器访问 `http://127.0.0.1:15700/`，显示真实连接状态、版本、平台、启动时间、实例身份与内嵌 Web 摘要。刷新失败时显示错误并保留上次记录，不能把旧记录当当前连接成功。

`GET /healthz` 和 `GET /api/v1/health` 返回健康 JSON；未实现的业务 API 返回 JSON 404。`Ctrl+C` 或 SIGTERM 关闭服务并释放实例锁；同一运行目录的第二个进程退出码为 6。

## 配置

独立程序的参数优先于环境变量，环境变量优先于默认值。受管理的服务使用安装时绑定的数据根，忽略 `FLS_GO_DATA_DIR`，拒绝指向其他数据根的 `--data-dir`，确保服务与管理器使用同一实例锁。当前尚无持久化业务配置。

| 参数 | 环境变量 | 默认值 |
| --- | --- | --- |
| `--listen` | `FLS_GO_LISTEN` | `127.0.0.1:5700` |
| `--data-dir` | `FLS_GO_DATA_DIR` | Linux/Android 为 `$HOME/.local/share/fls-go`；Windows 为 `%LOCALAPPDATA%\fls-go` |

端口 0 用于自动分配隔离测试端口，实际地址输出到服务日志。对外监听必须显式指定地址；当前没有认证，不应开放公网。

版本中的 `uncommitted`/`unknown` 表示本地构建未注入提交/构建时间，不表示已经发布。这样的本地二进制不能冒充带确切提交、版本和内嵌 Web 身份的安装包。

## 基础离线管理

仅支持 Linux/Windows 匹配平台的离线包、user 模式和停止状态，默认 no-start。在线 `--repo`、system 模式、服务管理、运行中协调及 `--purge-data` 返回不支持。原生 Android 不能安装 Linux ELF；当前没有 Termux 发行包。

先从确认的来源取得同一发行的完整包及 SHA256SUMS。解包目录必须保留 `fls-go_VERSION_TARGET` 名称，含双程序、manifest、使用说明和第三方许可说明。包内自证与 SHA256SUMS 是完整性校验，不是可信签名。

```sh
./fls-goctl install --user --package-dir "$PWD" --data-dir "$HOME/.local/share/fls-go-test" --no-start --json
fls-goctl update --user --archive /path/to/fls-go_VERSION_TARGET.tar.gz --checksums /path/to/SHA256SUMS --no-start --yes --json
fls-goctl uninstall --user --yes --json
```

示例的 VERSION/TARGET 与路径必须替换为实际匹配本机的资产。Windows 使用 `.exe` 和 `.zip`；更新、卸载须从安装根外执行已核验的 `fls-goctl.exe`，当前不会覆盖活动自身 exe，也不安装 SCM 服务或修改 PATH。Unix 安装器创建 `$HOME/.local/bin/fls-go` 和 `fls-goctl` 入口，不修改 Shell 配置。

程序位于 Linux `$HOME/.local/lib/fls-go/current` 或 Windows `%LOCALAPPDATA%\Programs\fls-go\current`；JSON 的 `program_dir`、`data_dir` 返回准确位置。数据根与程序根不得重叠；安装只接受空数据根或此安装之前保留的归属目录，不导入旧实例。安装后直接运行 `program_dir` 中的服务或 Unix 入口：

```sh
fls-go serve --listen 127.0.0.1:5700
```

更新须有严格更高的 SemVer，保留数据并替换双程序，不允许普通同版本替换或降级。安装锁与实例锁不可取得时拒绝操作；不要删除锁文件来绕过占用。已有无归属同名入口、篡改后的程序或链接路径不会被覆盖。

跨 schema 更新须使用已核验的新包内、安装根外的 `fls-goctl`。管理器要求包的 schema 范围与自身一致，并只读检查已有 SQLite header；不兼容或未决数据库 journal 会在替换前拒绝。旧 dev.4 管理器不能直接安装 schema 2 的新包。真正的完整性、迁移账本与密钥核对在服务启动时完成；当前只提供检查点的隔离数据库恢复，不提供程序降级或完整在线回滚。

`--dry-run` 验证版本和路径但不写目录，不停止或启动服务；JSON 有 `dry_run:true`。更新与卸载需要 `--yes`，该参数不绕过任何校验。Unix 使用同文件系统原子目录交换；Windows 的停止实例替换有持久化恢复日志，不把它宣称为活动进程自替换。

未完成事务保留 `journal.json`，阻止服务启动。用同一合法输入重试时先核对旧/新文件并恢复；已提交事务只完成清理，不重复替换。损坏或歧义日志返回 unknown，不盲删。失败准备目录与安装归属资料保留供排查，默认卸载移除 current 程序和注册入口、保留全部运行数据，不删除用户解释器。

退出码：0 确认完成；2 参数或确认错误；3 包或归属校验失败；4 不支持；5 权限失败；6 占用或状态未知；7 事务/恢复失败。服务启动已实现 SQLite schema 的事务迁移；完整在线更新、服务控制、可移植业务备份恢复与 Windows 自替换 helper 尚未交付。

SQLite 文件为运行根内的 `data/panel.sqlite`，不是安装程序目录。初次启动创建空设置，后续启动保留设置并核对迁移 checksum；不读取旧 JSON 或旧数据库。运行根、数据库目录与文件应保持私有权限；坏库或新于当前程序的 schema 会拒绝启动，需保留原文件后诊断，不应删除数据库来消除错误。当前不启用 WAL，不提供设置业务 API。

当前 schema 为 2，包含业务关系、稳定键、引用与分页索引。密钥仅存于同一运行根的 `secrets/instance.key`，不写入 SQLite；变量、任务环境、代理密码和通知秘密使用版本化 AES-256-GCM 密文。资源、身份和字段作为认证数据，密文不能在字段或实例间直接搬用。POSIX 使用私有权限，Windows 校验当前用户专属 DACL。绑定后丢失、损坏或不匹配的密钥会拒绝启动，不会自动重建；诊断时保留原数据库与原密钥。Windows 不宣称目录 fsync 或物理断电已验。普通卸载保留密钥及数据库；这些存储能力不等于对应业务 API 已交付。

## 迁移检查点

已有有效数据库需要升级 schema 时，服务在写入迁移前使用 SQLite Backup API 创建同一读事务的快照，保存在运行根 `data/migration-checkpoints/ID/`。新库和普通重启不生成检查点。数据库完整性、外键、迁移 checksum、文件摘要和已有密钥指纹校验通过并同步文件后才继续迁移；失败保留原库和检查点证据。

每个运行根最多保留 16 个检查点（包括未完成目录），单库上限 2 GiB，并预检可用空间。达到容量上限会拒绝迁移，不自动删除旧证据。这是本机物理快照，不是可移植逻辑导出，不包含脚本、日志或密钥副本；schema 2 的快照仍依赖原运行根的匹配密钥。

确认源实例已停止后，用新包的独立管理器校验或恢复。`ID` 是检查点目录的 32 位小写十六进制名称：

```sh
./fls-goctl database verify --data-dir /path/to/source-runtime --checkpoint ID --json
./fls-goctl database recover --data-dir /path/to/source-runtime --checkpoint ID --target-dir /path/to/new-recovered-runtime --yes --json
```

两条命令必须取得源实例锁，不会停止活动服务。恢复目标必须不存在、父目录已存在且路径无链接，不能位于源运行根内。恢复只复制检查点数据库和所需原密钥，不覆盖源数据，不安装程序、不自动启动，保留快照的旧 schema；确认与旧 schema 兼容的程序后才能启动。新程序启动旧 schema 会再次执行迁移。

恢复失败的目标保留 `.fls-go-recovery.pending`，服务拒绝启动；不要删除标记来绕过校验，应保留该目录并恢复到另一个新目录。成功后生成 `.fls-go-recovery.json`。数据库命令退出码为 0 成功、2 参数或确认缺失、5 权限失败、6 源实例占用、7 校验或恢复失败。Windows 已同步数据库和密钥文件，但不宣称普通目录 fsync 或物理断电恢复已验。
