# 在单机上安装 Tollarch

[English](README.md)

> 如果下载了 `tollarch-selfhost.tar.gz`，请解压到空目录，按[从发布包安装](#从发布包安装)操作。如果使用 Git 仓库里的文件，请按[从源码安装](#从源码安装)操作。首次启动前先在本地账号和 OIDC 之间选定一种。详见[安装与登录](../../docs/guide/install.zh-CN.md)。

要在这台主机上为其他人提供 Tollarch 服务，请按本页说明用 Compose 部署。如果先自己用，[一条 `docker run`](../../docs/guide/install.zh-CN.md#新建实例) 命令就能启动第一个实例。如果已经用这条命令启动了实例，请停在这里：下面的步骤会另外创建一个空实例。它不会搬走原实例的数据，还要用原实例占着的端口。

## 启动 Tollarch

### 从发布包安装

发布包里的 `compose.yaml` 已经固定了该版本的镜像。把它放进一个空目录。使用 OIDC 时，先按下文[使用 OIDC 登录](#使用-oidc-登录)填好 `.env`。然后启动 Tollarch。命令会等到 Tollarch 就绪才返回。如果失败，用 `docker compose logs tollarch` 查看原因。

```sh
docker compose up -d --wait
```

使用本地账号（默认）时，读取一次性初始化口令，再从下面的第 3 步继续。使用 OIDC 时没有初始化口令，也没有初始化页面。身份提供商会把浏览器带回 `TOLLARCH_PUBLIC_URL` 指向的地址，所以要先配好[公开 HTTPS 地址](#使用公开-https-地址)，再打开这个地址，通过身份提供商登录。

```sh
docker compose exec tollarch tollarch-server setup-token
```

### 从源码安装

仓库里的 `compose.yaml` 默认使用本地的 `tollarch` 镜像，不会自动拉取。如果指定其他本地镜像，请先构建。使用已核实的发布镜像时，设置 `TOLLARCH_IMAGE`，用 `docker compose config --images` 确认镜像地址，再运行 `docker compose pull --policy always tollarch` 拉取。发布包里的配置会按固定的摘要拉取镜像。

1. 在仓库根目录运行 `docker build -t tollarch .`。将 `deploy/selfhost/compose.yaml` 复制到空目录，选择未使用的 Compose 项目名，避免复用已有数据卷。
2. 在该目录的 `.env` 中分两行写入 `COMPOSE_PROJECT_NAME=tollarch-pilot` 和 `TOLLARCH_IMAGE=tollarch`。先运行 `docker compose config --images`，确认输出为 `tollarch`。如果使用 OIDC，先写入[使用 OIDC 登录](#使用-oidc-登录)一节的配置。然后启动 Tollarch。命令会等到 Tollarch 就绪才返回。

   ```sh
   docker compose up -d --wait --pull never
   ```

   使用本地账号时，读取一次性初始化口令。使用 OIDC 时跳过这一条和第 3 步。先配好[公开 HTTPS 地址](#使用公开-https-地址)，再打开这个地址，通过身份提供商登录。

   ```sh
   docker compose exec tollarch tollarch-server setup-token
   ```

3. 使用本地账号时，在宿主机上打开[初始化页面](http://localhost:8080/setup)，输入一次性口令，创建管理员并下载凭证封存密钥，将备份放在数据卷之外。邀请远程用户前先配置 HTTPS。然后[接入供应商](../../docs/guide/connect-provider.zh-CN.md)，[给同事或服务账号开通模型](../../docs/guide/member-setup.zh-CN.md)。

## 使用公开 HTTPS 地址

邀请远程成员前，先配置 HTTPS 反向代理。代理转发到 `127.0.0.1:8080`，传递公开 `Host` 和协议，并关闭响应缓冲以支持流式输出。Tollarch 的 HTTP 端口应继续只监听回环地址。在 `.env` 中将 `TOLLARCH_PUBLIC_URL` 设为 HTTPS 源地址，例如 `https://ai.example.com`。首次安装且使用本地账号时，从该地址打开 `/setup`。在 `.env` 中将 `TOLLARCH_TRUSTED_PROXIES` 设为 Tollarch 看到的反向代理地址或网段（逗号分隔，例如 `127.0.0.1/32` 或内网反代 CIDR），并让反代传递 `X-Forwarded-For` 或 `X-Real-IP`，使登录、首次设置与接入码限流按真实客户端分别计数，避免所有请求共用反代地址。

可选配置及默认值见 `.env.example`。留空使用默认值。`TOLLARCH_PORT` 可修改主机端口，默认 `8080`。若修改了 `TOLLARCH_PORT` 且直接通过该宿主机端口访问（前面没有反向代理），请在该端口打开 `/setup` 或将 `TOLLARCH_PUBLIC_URL` 设为匹配的地址（例如 `http://localhost:<端口>`），因为容器内的 Tollarch 无法获知宿主机映射端口。修改后运行 `docker compose up -d` 生效。

## 使用 OIDC 登录

首次设置前选定 OIDC。已初始化的本地账号实例目前不能原地切换到 OIDC。在身份提供商登记回调地址：公开 HTTPS 源地址加 `/auth/callback`。在 `.env` 中设置 `TOLLARCH_PUBLIC_URL`、`TOLLARCH_OIDC_ISSUER`、`TOLLARCH_OIDC_CLIENT_ID`、`TOLLARCH_OIDC_CLIENT_SECRET` 和 `TOLLARCH_ADMIN_SUB`（管理员的准确 `sub`）。同时设置 `TOLLARCH_SESSION_SECRET`（至少 32 字节）和 `TOLLARCH_CREDENTIAL_SEAL_KEY`。配置 OIDC 后，Tollarch 会跳过本地账号设置，不显示初始化页面，也不会自动生成这两把密钥。

源码中的 `init-selfhost.sh` 是可选工具。配置 OIDC 或需要自行管理会话密钥与封存密钥时，可用它准备 `.env`。默认首装会自行生成并保存这两把密钥。

## 备份凭证密钥

首次设置成功后，从页面下载凭证密钥。下载只有一次：第二次请求 `POST /setup/backup` 会返回 `404`，下载前重启 Tollarch 也会返回 `404`。关闭页面只会隐藏下载按钮，该备份仍可由已登录的管理员会话获取，直到完成下载或重启 Tollarch。如果错过了下载，可用 `docker compose cp tollarch:/keys/credential-key tollarch-credential-key.txt`（使用 `docker run` 时用 `docker cp <container>:/keys/credential-key tollarch-credential-key.txt`）从 `tollarch-keys` 卷复制出同一把密钥，存入主机和数据卷之外、限制访问的密钥库后删除本地副本。若自行设置了 `TOLLARCH_CREDENTIAL_SEAL_KEY`，请备份该值。保留 `tollarch-keys` 和 `tollarch-data` 两个卷：自动生成的密钥位于 `tollarch-keys`，丢失封存密钥后，Tollarch 无法解密已经保存的上游凭证或代理密钥。

## 接入内网模型

Tollarch 默认禁止访问私网与回环地址。在 `.env` 中将 `TOLLARCH_EGRESS_ALLOW_CIDRS` 设为受信任的上游地址或网段，以逗号分隔，例如 `10.20.30.12/32,10.20.31.0/28`。优先放行单个主机地址。`TOLLARCH_ALLOW_LOOPBACK_EGRESS=1` 还会放行 **Tollarch 网络命名空间内**的回环地址，仅在上游也位于该环境时开启。这些设置会扩大 Tollarch 能访问的内部服务范围，应缩小放行范围，只允许受信任的运维人员修改。`169.254.0.0/16` 内的链路本地地址始终禁止访问，包括云元数据端点。

## 视频需要的内存

Compose 文件没有设置内存上限。Tollarch 空闲时约占 90 MiB。带视频的请求处理期间，每段视频约占其大小十倍的内存：一段 7 MiB 的视频让总占用最高到 210 MiB，八段同时处理最高到 800 MiB。如果你给容器设置内存上限，而成员会发送视频，请至少设为 1 GiB。上限为 256 MiB 时，同时处理两段这样的视频就会让进程退出。

## 加载签名插件包

签名插件包用来添加可选插件，例如 [tollarch-plugins](https://github.com/caoergou/tollarch-plugins) 里的用量读取插件。不做以下步骤，Tollarch 不会加载任何插件包。以下命令适用于 Linux 主机。

1. 把 [compose.extensions.yaml](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/compose.extensions.yaml) 放到 `compose.yaml` 旁边。发布包里已经带上。
2. 创建主机目录，再复制已签名的插件包，这里假设它们在 `local/bundles`。Tollarch 以用户和组 `65532` 运行。这样设置后，该组可以读取，其他账号无法访问，新文件会沿用这个组。

   ```sh
   sudo install -d -m 2750 -o "$(id -u)" -g 65532 /srv/tollarch-extensions /srv/tollarch-extensions/reports
   install -m 0640 local/bundles/*.tollarch.json /srv/tollarch-extensions/
   ```

3. 在 `.env` 中加入三行。公钥须与签名私钥配对，填 DER 格式的 base64 编码。签名私钥不要放在这台主机上。已经在用 `compose.override.yaml` 的，把它也写进 `COMPOSE_FILE`，放在另外两个文件之间：设置了 `COMPOSE_FILE` 之后，Compose 不再自动加载它。

   ```env
   COMPOSE_FILE=compose.yaml:compose.extensions.yaml
   TOLLARCH_EXTENSION_HOST_DIR=/srv/tollarch-extensions
   TOLLARCH_EXTENSION_PUBLIC_KEY=<base64 公钥>
   ```

4. 用原来的 `docker compose up -d` 命令启动 Tollarch，然后打开**插件**页。Compose 以只读方式挂载该目录，目录或公钥没有设置时会拒绝启动。有了 `COMPOSE_FILE`，以后的命令（包括升级）都会继续加载插件包，前提是不带 `-f`：带 `-f` 的命令只用它列出的文件。shell 里导出的值优先于 `.env`，所以运行 `docker compose` 的 shell 里不要把 `TOLLARCH_EXTENSION_PUBLIC_KEY` 和 `TOLLARCH_EXTENSION_HOST_DIR` 设成别的值。新增或替换文件后无需重启。

用量报告放在 `reports/` 中，权限为 `0640`。tollarch-plugins 的工具默认写成 `0600`，Tollarch 读不到。工具支持 `--group-readable` 时请加上，否则每次写入后对报告执行 `chmod 0640`。采集程序使用单独账号时，须以组 `65532` 运行，并拥有 `reports/` 目录。这样它能写报告，但不能改动插件包。

```sh
sudo install -d -m 2750 -o <采集账号> -g 65532 /srv/tollarch-extensions/reports
```

日志不会说明插件包为什么没有出现，请看控制台上的提示。

| 提示 | 检查什么 |
| --- | --- |
| 插件目录或签名公钥不可用。 | 公钥是 DER 的 base64 编码，不是 PEM。目录的组为 `65532`，权限为 `2750`。 |
| 已忽略校验失败的插件 | 公钥与签名所用的私钥配对。文件的组为 `65532`，权限为 `0640`。 |
| 只显示「没有匹配的插件」 | 目录中有 `*.tollarch.json` 文件。 |
| 点击**接入报告**后显示「请求未完成，请重试。」 | 来源名称是去掉 `.usage.json` 的文件名。报告的组为 `65532`，权限为 `0640`。 |

## 升级与恢复

修改 `TOLLARCH_IMAGE` 并重建容器前，记下原镜像标签，保管好凭证封存密钥。Tollarch 用不同程序版本打开已有数据库，或准备迁移数据时，会先在数据卷的 `/var/lib/tollarch/backups/pre-<旧版本>-<UTC 时间>.db` 保存快照。文件名里的 `unknown` 表示旧库还未记录程序版本，恢复时用你记下的原镜像标签。快照写不出来，或数据版本超出当前程序支持范围，Tollarch 会拒绝启动。

Tollarch 启动成功后，默认保留最近五份快照。启动失败后重试会沿用本次升级的原始快照，也不会删除旧快照。在 `.env` 中设置 `TOLLARCH_BACKUP_RETENTION` 可调整份数，值须为正整数；设置 `TOLLARCH_BACKUP_DIR` 可修改数据卷内的备份目录名。Compose 会将这两个设置传给 Tollarch，未填写或留空时使用默认值。手动创建的目录须允许 Tollarch 写入，权限须为 `0700`。

自动快照和数据库保存在同一个卷里。请把备份另存到主机之外，避免数据卷损坏后同时丢失。

按以下步骤恢复：

1. 运行 `docker compose stop tollarch`，确保没有其他进程使用数据卷。替换文件前，先另存当前数据库和仍存在的旁路文件。
2. 在能访问数据卷的 shell 中，把选中的快照复制到卷根目录的 `tollarch.db.restore`，保留属主和权限（`0600`）。移除存在的 `tollarch.db-wal`、`tollarch.db-shm` 和 `tollarch.db-journal`，再将 `tollarch.db.restore` 重命名为 `tollarch.db`，覆盖旧文件。如果配置了其他数据库路径，使用实际路径及其对应的旁路文件名。
3. 在 `.env` 中将 `TOLLARCH_IMAGE` 改回生成这份快照时的程序版本，运行 `docker compose up -d --pull never tollarch`，继续使用原封存密钥。验证已有个人密钥能用、历史用量可查，且上游连接仍可使用已保存的凭证。
