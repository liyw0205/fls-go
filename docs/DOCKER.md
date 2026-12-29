# 用 Docker 运行 fls-go

在 Docker 宿主机的终端操作。需要 Linux 容器、Docker CLI、`curl`、`jq`、`tar`、`sha256sum` 和 `awk`。脚本按 Docker **服务器**架构选择 amd64（x86_64）或 arm64（aarch64），不在宿主机安装软件。各平台的实测范围见对应版本的发布说明。

## 选择一条命令

安装后容器自动启动。**默认在宿主机所有 IPv4 网卡发布 5700 端口**；只向可信网络开放。公网访问请先配置 TLS 和访问控制。只在本机使用，或准备通过 SSH 转发端口时，请用第二条。

```sh
# 安装，允许其他设备访问
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install-docker.sh -o fls-go-docker.sh && sh fls-go-docker.sh install

# 安装，仅本机访问
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install-docker.sh -o fls-go-docker.sh && sh fls-go-docker.sh install --local

# 更新，保留原来的发布地址、端口和数据卷
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install-docker.sh -o fls-go-docker.sh && sh fls-go-docker.sh update --yes

# 卸载容器，保留数据卷和镜像
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install-docker.sh -o fls-go-docker.sh && sh fls-go-docker.sh uninstall --yes
```

默认只选 GitHub 最新稳定版。要安装或更新到指定版（含预发布版），在相应命令最后加 `--version vX.Y.Z`，换成[版本列表](https://github.com/liyw0205/fls-go/releases)中的完整标签，例如 `vX.Y.Z-rc.1`。如稳定版还没有 Docker 包，脚本会提示改用指定版本，不会自动选择预发布版。

在宿主机打开 `http://127.0.0.1:5700/`；其他设备请使用宿主机的 IP 和端口。首次登录请在**私密终端**执行 `docker exec fls-go cat /data/initial-credentials.json` 查看账号和初始密码，登录后立即修改。请勿把凭据发到聊天中或截屏分享。检查服务可运行 `curl -fsS http://127.0.0.1:5700/api/v1/health`。容器内部始终监听 `0.0.0.0:5700`，是否允许远程访问取决于宿主机发布地址。

首次安装可在 `sh` 前指定 `FLS_PORT`、`FLS_CONTAINER`、`FLS_VOLUME`，如 `FLS_PORT=15700 FLS_CONTAINER=my-fls FLS_VOLUME=my-fls-data sh fls-go-docker.sh install --local`。默认容器名 `fls-go`，默认数据卷为 `容器名-data`。使用其他容器名时，更新、卸载也要在 `sh` 前设同一个 `FLS_CONTAINER`。安装不会覆盖同名容器；不要让两个容器同时写同一个卷。

## 离线安装和更新

从同一个可信发布版本下载对应架构的镜像归档和 `SHA256SUMS`，放在同一目录，再复制安装脚本到宿主机。镜像内已有完整基础系统，不用先解包或另拉镜像。把下列示例中的文件名换成实际名称：

```sh
sh fls-go-docker.sh install --local --archive "./fls-go_X.Y.Z_docker_linux_amd64.tar.gz"
sh fls-go-docker.sh update --yes --archive "./fls-go_X.Y.Z_docker_linux_amd64.tar.gz"
```

旧写法 `sh fls-go-docker.sh ./fls-go_X.Y.Z_docker_linux_amd64.tar.gz` 仍可用于首次安装；和在线安装一样，默认允许其他设备访问，可加 `--local`。脚本核对包名、架构、SHA-256 和镜像配置后才导入，不会覆盖同标签的其他内容。手动加载时使用 `docker load --input 文件名`，不要用 `docker import`。

## 数据和恢复

账户、数据库、密钥、脚本和运行环境放在 `/data` 数据卷。更新前建议停止任务并备份该卷。安装器会先验包，保留旧容器直至新面板通过健康检查；如果新容器无法启动或检查失败，会尝试恢复旧容器并检查其状态。**恢复容器不会撤销数据库变更**。如新版本已迁移数据且旧版不能打开，请停止容器，用备份恢复到独立卷，再用 `FLS_VOLUME` 指向恢复后的卷。请勿删除原卷。

卸载后要重新使用同一份数据，使用相同卷名重新安装即可。切换访问范围也可先卸载保留卷，再加或去掉 `--local` 重新安装，记得重填自定义端口。Compose 或自行添加挂载、网络的容器请使用原部署方式更新。

## 给任务安装运行环境

镜像基于锁定校验值的 [Alpine Linux 3.22.8 minirootfs](https://dl-cdn.alpinelinux.org/alpine/v3.22/releases/)，自带 `sh`、`apk` 和 HTTPS 根证书。打开面板“运行环境”，安装任务所需的 Python、Bash 或 Node.js 等；安装 TypeScript 前先装 Node.js。首次下载软件需要容器能连接对应的软件源。失败时检查容器 DNS、代理和证书，不要关闭证书校验。可通过 Docker 客户端代理配置为新建容器传递 `HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY` 及小写形式，不要将带密码的代理地址粘贴到公共日志。

容器只在内部安装依赖，不要求特权模式或 Docker 套接字。`/data/runtime` 保存 APK 缓存和已选包列表、Python 虚拟环境和 npm 全局工具。重建时启动脚本先用缓存恢复软件包；缓存不全时会尝试联网补齐。请保留完整数据卷，不要把特定架构的依赖直接搬到另一种架构。若要在终端手动安装并持久化软件，用 `docker exec fls-go apk add bash`；直接使用 `/sbin/apk` 或手改容器文件系统不会记录到持久目录。

构建镜像时，归档工具会按 `packaging/docker-base.json` 验证官网下载文件和解压后的镜像层。离线构建可设置 `FLS_DOCKER_BASE_DIR` 指向含 `alpine-minirootfs-3.22.8-x86_64.tar.gz` 和 `alpine-minirootfs-3.22.8-aarch64.tar.gz` 的目录。
