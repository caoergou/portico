开始 · 1 / 3 · [English](install.md)

# 安装

> 本文对应当前源码。首次公开版的验收条件见[路线图](../roadmap.zh-CN.md)。

部署需要一台装有 Docker 的主机。一个人使用时步骤相同，你自己就是管理员。默认只允许从部署主机访问。**首次启动前先选定登录方式。** 默认使用本地账号。需要公司单点登录时，请在首次启动前配置 [OIDC](#可选-oidc-登录)。用本地账号初始化后，无法原地切换到 OIDC。

## 新建实例

首次公开发布目标是 **v0.1.0**，目前还没有发布，请不要从镜像仓库拉取。镜像发布之前，由第 1 步在本机构建。新实例要用全新的卷，已有的数据库和密钥卷请分开保留。若有旧数据，先阅读[备份与兼容性说明](upgrade-and-backup.zh-CN.md)再操作。

1. 构建镜像，首次构建要几分钟。运行本地演示时已经构建过 `portico` 的，跳过这一步。

   ```sh
   docker build -t portico https://github.com/caoergou/portico.git
   ```

2. 确认本文使用的两个卷名在本机上还没有被占用。

   ```sh
   docker volume ls -q --filter 'name=^portico-(data|keys)$'
   ```

   没有输出，说明两个名字都可用。如果列出了某个名字，它属于以前的安装。这时另选两个名字，例如 `portico2-data` 和 `portico2-keys`，并在本文和[升级指南](upgrade-and-backup.zh-CN.md)的每条命令、每个文件里，用它们代替 `portico-data` 和 `portico-keys`。

3. **使用 OIDC 时，不要运行这条命令。** 请转到[可选 OIDC 登录](#可选-oidc-登录)，那里有单独的启动命令。使用本地账号时，演示若占用 8080 端口，先停止演示，再启动 Portico。

   ```sh
   docker run -d --name portico -p 127.0.0.1:8080:8080 -v portico-data:/var/lib/portico -v portico-keys:/keys portico
   ```

   `portico-data` 存放数据库，`portico-keys` 存放自动生成的密钥。请保留这两个卷。不挂载卷时，删除容器会一并删掉数据。

   如果 Docker 提示端口已被占用（`port is already allocated`），运行 `docker rm portico`。然后把命令里的第一个 `8080` 换成别的数字，重新运行，第 6 步的地址也用这个数字。

4. 重复运行这条命令，直到日志出现 `portico listening`，一般只要几秒。如果容器停止了，日志最后一行会写明原因。

   ```sh
   docker logs portico
   ```

5. 读取一次性初始化口令。Portico 不会把它打印到日志中。

   ```sh
   docker exec portico portico-server setup-token
   ```

   初始化口令在一小时后过期。需要新口令时，运行 `docker restart portico`，等日志里出现第二行 `portico listening`，再重做这一步。

6. 在宿主机上打开 [http://localhost:8080/setup](http://localhost:8080/setup)。输入初始化口令、确认公开地址，并创建首位管理员账号（密码至少 10 个字符）。完成之前，所有 API 都返回 `503 setup_required`。
7. 在完成页面上，下载一次性的凭证封存密钥备份，并将其保存在宿主机与数据卷之外、受访问控制的密钥库中。缺少该密钥时，数据卷丢失后将无法解密已保存的供应商密钥与出站代理凭证。

### 以后修改设置

修改设置时，要用原来的全部选项加上这次的改动，重新创建容器。数据保留在卷里。请把这些选项保存在两个文件里，避免遗漏。这样还会加上 Compose 具备的那些保护。

1. 在一个单独的目录里，把设置存为 `portico.env`。用 OIDC 启动的实例已经有这个文件，把下面这行加进去即可。值**不要加引号**，否则 Docker 会把引号一起传给 Portico。文件里可能有密钥，请运行 `chmod 600 portico.env`。

   ```env
   PORTICO_CATALOG_URL=https://models.dev/api.json
   ```

   这项设置会定期更新模型目录和价格。

2. 在同一目录里，把完整命令存为 `portico-run.sh`。如果启动 Portico 时用了别的卷名、别的端口或更多选项，这里要写你自己的。

   ```sh
   docker run -d --name portico \
     --read-only --cap-drop ALL --security-opt no-new-privileges \
     --restart unless-stopped --stop-timeout 20 \
     --env-file portico.env \
     -p 127.0.0.1:8080:8080 \
     -v portico-data:/var/lib/portico -v portico-keys:/keys \
     portico
   ```

   这样容器的根文件系统只读，没有任何 Linux capability，并会自动重启。

3. 替换容器。以后每次改动这两个文件中的任何一个，都要重做这一步。

   ```sh
   docker stop portico
   docker rm portico
   sh portico-run.sh
   ```

   然后运行 `docker logs portico`，直到出现 `portico listening`。如果 Docker 或日志报错，改正文件后重做这一步。

**修改端口**要改两处。在 `portico-run.sh` 里修改第一个 `8080`。在 `portico.env` 里写上浏览器要打开的地址，例如 `PORTICO_PUBLIC_URL=http://localhost:9090`。Portico 在初始化时保存了原来的地址，不写新地址就会以 `403 origin_mismatch` 拒绝登录。前面有 HTTPS 反向代理时，公开地址不变，改为让代理指向新端口。

**下文各节按 Compose 编写。** 提到 `.env` 时，改用 `portico.env`。提到 `docker compose up -d` 时，重做第 3 步。`PORTICO_PORT` 只在 Compose 中有效。

升级或回滚请按[升级单个容器](upgrade-and-backup.zh-CN.md#升级单个容器)操作。

### 给其他人使用的主机改用 Compose

**已经在用 `docker run` 运行 Portico？请跳过这些步骤**，直接看[把正在运行的实例换到 Compose](#把正在运行的实例换到-compose)。这里的步骤会另外创建一个空实例。

Compose v2 运行同一个镜像，另外启用只读根文件系统、去掉全部 Linux capability、自动重启、定期更新模型目录和价格，并把所有设置放在一个 `.env` 文件里。

1. 按[新建实例](#新建实例)的第 1 步构建镜像，把 [compose.yaml](https://github.com/caoergou/portico/blob/main/deploy/selfhost/compose.yaml) 复制到新的空目录。
2. 在新目录创建 `.env`，写入以下两行。选择本机未使用的项目名来隔离数据卷。若终端已设置同名环境变量，先清除或确认值一致。需要 OIDC 时，现在就把[可选 OIDC 登录](#可选-oidc-登录)一节的配置一并写入。Compose 文件默认写的是将来的发布版本，所以发布之前必须指定镜像。

   ```env
   COMPOSE_PROJECT_NAME=portico-pilot
   PORTICO_IMAGE=portico
   ```

3. 运行 `docker compose config --images`，确认输出为 `portico`，再启动。命令会等到 Portico 就绪才返回。如果失败，用 `docker compose logs portico` 查看原因。

   ```sh
   docker compose up -d --wait --pull never
   ```

4. 使用本地账号时，读取初始化口令，再做[新建实例](#新建实例)的第 6、7 步。使用 OIDC 时，直接打开公开地址。

   ```sh
   docker compose exec portico portico-server setup-token
   ```

### 把正在运行的实例换到 Compose

实例的数据、密钥和账号都会保留。请按顺序操作：Compose 首次启动之前，必须先知道你的卷。

1. 把 [compose.yaml](https://github.com/caoergou/portico/blob/main/deploy/selfhost/compose.yaml) 复制到新的空目录。用这条命令查看你的两个卷名：

   ```sh
   docker inspect --format '{{range .Mounts}}{{println .Name .Destination}}{{end}}' portico
   ```

2. 把以下内容存为 `compose.yaml` 旁边的 `compose.override.yaml`。在两个 `name:` 后面写你的卷名：先写挂载在 `/var/lib/portico` 的，再写挂载在 `/keys` 的。

   ```yaml
   volumes:
     portico-data:
       name: portico-data
       external: true
     portico-keys:
       name: portico-keys
       external: true
   ```

3. 在同一目录创建 `.env`。选择本机未使用的项目名。如果你的 `docker run` 命令里 `-p` 的第一个数字不是 `8080`，用 `PORTICO_PORT` 把它写进来。

   ```env
   COMPOSE_PROJECT_NAME=portico
   PORTICO_IMAGE=portico
   ```

4. 如果有 `portico.env`，把里面的各行复制到 `.env`。密钥类的值加上单引号，让 Compose 原样读取，并运行 `chmod 600 .env`。然后在 `compose.yaml` 的 `environment` 下逐个查找这些名字：

   - **列在里面的：** 复制过来就够了。
   - **没有列出的**，例如 `PORTICO_DATABASE_URL`、`PORTICO_CREDENTIAL_SEAL_KEYS` 或 `PORTICO_OPERATOR_SOCKET`：Compose 不会自动把它传给 Portico。还要在 `compose.override.yaml` 里为它加一行：

   ```yaml
   services:
     portico:
       environment:
         PORTICO_DATABASE_URL: ${PORTICO_DATABASE_URL}
   ```

   如果你的命令挂载了 `portico.yaml` 这样的文件，在同一个文件的 `services.portico.volumes` 下加上这个挂载。

5. 运行 `docker compose config --images`，确认输出为 `portico`，再替换容器：

   ```sh
   docker stop portico
   docker rm portico
   docker compose up -d --wait --pull never
   ```

   Compose 会使用这两个已有的卷，不会新建。如果提示找不到外部卷（`external volume … not found`），改正 `compose.override.yaml` 里的名字，再运行最后一条命令。

6. 用原来的地址打开 Portico，像以前一样，用已有的管理员登录。实例已经初始化过，所以没有初始化口令，也没有初始化页面。不要再运行 `portico-run.sh`：两个容器不能使用同一组卷。

## 先自己用

用刚创建的管理员账号即可。无需另建分组、服务账号，也不用设置共用额度或 OIDC。以下测试和调用都可能产生费用。

1. 在「供应商」里[添加一个供应商](connect-provider.zh-CN.md#手动录入与模型授权)，选一个模型，核对价格，点击「保存并测试」。显示「未计价」时，点它填写价格，否则费用未知。这一步检查供应商，成功后还要用自己的账号发一次请求。
2. 打开「模型与额度」，点击模型名，在「试用模型」里点「发送」。收到回复后，打开「我的用量」，在「最近请求」里按时间和模型找到这条记录，点开核对请求 ID 和费用。
3. **客户端接入** → 选择已安装的客户端 → **更改**，核对模型和操作系统。Cursor 需要公网 HTTPS，本地地址请选择其他客户端。
    - **创建密钥并复制配置** → 粘贴到页面指定的文件。
    - **创建密钥并复制命令** → 在本机运行，保存密钥后再把配置复制到指定文件。
    - 已有密钥？使用模板前，在本机把 `YOUR_PORTICO_API_KEY` 换成已保存的密钥。
    - 如果有**命令行工具**，可点**复制**，在终端运行命令。首次使用请点**先安装**。[安装说明](member-setup.zh-CN.md#命令行工具)
4. **验证接入** → 如有提示，先选择密钥 → 按页面提示发一条短消息。在**我的用量**里按时间和模型核对费用。一条消息可能产生多次计费请求。

以后可以在同一实例邀请同事，无需重装或迁移。远程访问先按下文配置 HTTPS。你添加的模型目前只有管理员能用，要先分享：打开「成员与预算」的「分组与上限」，点「默认分组」的「可用模型」一栏，勾选模型并保存。关闭面板，切回「成员」标签页，点「邀请成员」。填写同事的邮箱，确认选择了「默认分组」，点「生成邀请链接」。

## 公开地址、HTTPS 反向代理与可信代理

在邀请远程成员前，请在 Portico 前方配置 HTTPS 反向代理：

- 保持 Portico 仅绑定在 `127.0.0.1:8080`，由反向代理终结 TLS。
- 保留公开的 `Host` 请求头，并关闭响应缓冲，确保 Server-Sent Events（SSE）流式输出不产生延迟。
- 在 `.env` 中显式设置公开的 HTTPS 源地址（或在 `portico.yaml` 中设置 `public_url`）——Portico 使用该配置项而非读取 `X-Forwarded-Proto`：

  ```env
  PORTICO_PUBLIC_URL=https://ai.example.com
  ```

- 配置可信反向代理的 IP 或 CIDR（在 `portico.yaml` 中设置 `trusted_proxies`，或在 `.env` 中以逗号分隔设置 `PORTICO_TRUSTED_PROXIES`，例如 `127.0.0.1/32,10.0.0.0/8`），并让反向代理转发 `X-Forwarded-For` 或 `X-Real-IP`。这样登录、首次设置与接入码的速率限制会按各真实客户端分别计数，避免全部流量共享反向代理地址；密钥的 IP 白名单与最近使用 IP 也会指向真实客户端，不配置时两者看到的都是反向代理。请求记录里的来源地址遵循同一规则。来自未列入列表对端的转发头会被直接忽略。
- 如需经由反向代理或从非回环地址抓取 `/metrics`，请在 `.env` 中设置 `PORTICO_METRICS_TOKEN`，并在请求时携带 `Authorization: Bearer <token>`。

修改 `.env` 后执行 `docker compose up -d` 使其生效。其他可选设置（如默认值为 `8080` 的 `PORTICO_PORT`、用于放行私网供应商的 `PORTICO_EGRESS_ALLOW_CIDRS`）详见[自托管指南](https://github.com/caoergou/portico/blob/main/deploy/selfhost/README.zh-CN.md)。加载签名插件包需要另一个 Compose 文件和一个 Portico 能读取的目录，见[加载签名插件包](https://github.com/caoergou/portico/blob/main/deploy/selfhost/README.zh-CN.md#加载签名插件包)。

**“当前地址与 Portico 的对外地址不一致。”** 登录前或保存更改被拒绝时（[`403 origin_mismatch`](../api.md#portal-sign-in-methods)），你可能会看到这条提示。请核对浏览器地址和提示地址的协议、主机名和端口。确认是团队使用的地址后再打开。不确定时，先联系管理员核实。

如果提示的地址已过期，管理员可以更正 `.env` 中的 `PORTICO_PUBLIC_URL`，然后执行 `docker compose up -d --pull never`。使用配置文件时，请更正 `portico.yaml` 中的 `public_url` 并重启 Portico。使用 OIDC 时，还要更新已登记的回调地址。请确认反向代理原样转发 `Host` 和 `Origin` 请求头。重新从对外地址登录，再试一次刚才的操作。

## 可选的出站连接上限

如果所用镜像和 Compose 文件支持以下设置，可以调整两批请求之间保留的空闲 HTTP 连接数。每个出站连接池的空闲连接总上限由 `PORTICO_EGRESS_MAX_IDLE_CONNS` 设置，默认 `512`。单个主机的空闲连接上限由 `PORTICO_EGRESS_MAX_IDLE_CONNS_PER_HOST` 设置，默认 `128`。这两项设置不限制在途请求数。

如果经常向同一供应商同时发出 200 个 HTTP/1.1 请求，可尝试在 `.env` 中设置 `PORTICO_EGRESS_MAX_IDLE_CONNS_PER_HOST=256`。调高上限可减少重复握手，但各代理的独立连接池也可能占用更多内存和文件描述符。Portico 在启动时读取正整数，缺失或无效的设置使用各自的默认值，单主机上限不会超过连接池总上限。修改后执行 `docker compose up -d` 使其生效。

## 登录方式：本地账号与可选 OIDC

### 本地账号（默认）

完成 `/setup` 后即可使用本地邮箱与密码登录。密码采用 Argon2id 哈希存储（至少 10 个字符）。管理员可在**成员与预算**页面生成一次性邀请链接（有效期 7 天）以及 1 小时有效的密码重置链接。

### 可选 OIDC 登录

> 请在完成首次 `/setup` **之前**选定 OIDC。已经使用本地账号完成初始化的实例无法原地切换为 OIDC。

要通过组织的 OpenID Connect 身份提供商登录，请先做[新建实例](#新建实例)的第 1、2 步。使用 Compose 时，先做[改用 Compose](#给其他人使用的主机改用-compose) 的第 1、2 步。然后：

1. 在身份提供商处将 `<public_url>/auth/callback`（例如 `https://ai.example.com/auth/callback`）登记为回调地址（redirect URI）。
2. 生成会话密钥（至少 32 字节，例如 `openssl rand -hex 32`）与凭证封存密钥（例如 `openssl rand -base64 32`）。在首次启动前配置 OIDC 时，Portico 会跳过 `/setup`，且不会自动生成这两把密钥，因此必须显式提供。
3. 启动 Portico 前，把设置写进文件。使用 `docker run` 时，文件名为 `portico.env`，值**不要加引号**，否则 Docker 会把引号一起传给 Portico。使用 Compose 时，把它们加到 `.env`，密钥类的值加上单引号。文件里有密钥，请对它运行 `chmod 600`。

   ```env
   PORTICO_PUBLIC_URL=https://ai.example.com
   PORTICO_OIDC_ISSUER=https://idp.example.com
   PORTICO_OIDC_CLIENT_ID=portico
   PORTICO_OIDC_CLIENT_SECRET=your-client-secret
   PORTICO_SESSION_SECRET=replace-with-at-least-32-random-bytes
   PORTICO_CREDENTIAL_SEAL_KEY=replace-with-32-byte-base64-key
   PORTICO_ADMIN_SUB=exact-admin-sub-claim
   ```

4. 首次启动 Portico。在 `portico.env` 所在的目录运行：

   ```sh
   docker run -d --name portico --env-file portico.env -p 127.0.0.1:8080:8080 -v portico-data:/var/lib/portico -v portico-keys:/keys portico
   ```

   使用 Compose 时，改为运行 `docker compose up -d --wait --pull never`。

5. 运行 `docker logs portico`（Compose 用 `docker compose logs portico`），直到出现 `portico listening`。日志里还必须有 `OIDC sign-in enabled`。如果出现的是 `setup required`，说明 Portico 没有读到这些设置。这时不要打开初始化页面。改正文件，运行 `docker rm -f portico`，再重做第 4 步。使用 Compose 时只需重做第 4 步。
6. 确认公开地址能访问到 Portico，因为身份提供商会把浏览器带回这个地址。远程地址需要先配好 [HTTPS 反向代理](#公开地址https-反向代理与可信代理)。然后打开这个地址，通过身份提供商登录。这时没有初始化口令，也没有初始化页面。
7. 把 `PORTICO_CREDENTIAL_SEAL_KEY` 另存一份到宿主机与数据卷之外、受访问控制的密钥库中。缺少它时，将无法解密已保存的供应商密钥与出站代理凭证。

#### 用配置文件设置 OIDC

第 3 步的设置也可以改用 `portico.yaml`，例如需要分配组的时候：

```yaml
profile: selfhost
public_url: https://ai.example.com
database: /var/lib/portico/portico.db
optional_plugin_dirs:
  - path: /etc/portico/selfhost/plugins
    when_any_env: [PORTICO_UPSTREAM_MODEL]
oidc:
  issuer: https://idp.example.com
  client_id: portico
  client_secret: !env PORTICO_OIDC_CLIENT_SECRET
  session_secret: !env PORTICO_SESSION_SECRET
  user_claim: sub
  admin_subject: exact-admin-sub-claim
  default_groups: [members]
groups:
  members:
    allow: ["model:*"]
```

这时第 3 步的文件只写三个密钥，以及配置文件在容器里的路径：

```env
PORTICO_CONFIG=/etc/portico/portico.yaml
PORTICO_OIDC_CLIENT_SECRET=your-client-secret
PORTICO_SESSION_SECRET=replace-with-at-least-32-random-bytes
PORTICO_CREDENTIAL_SEAL_KEY=replace-with-32-byte-base64-key
```

第 4 步还要挂载 `portico.yaml`。Portico 以用户 `65532` 运行，必须能读取这个文件。

```sh
docker run -d --name portico --env-file portico.env -v "$PWD/portico.yaml:/etc/portico/portico.yaml:ro" -p 127.0.0.1:8080:8080 -v portico-data:/var/lib/portico -v portico-keys:/keys portico
```

使用 Compose 时，在 `compose.yaml` 旁边的 `compose.override.yaml` 里加上这个挂载：

```yaml
services:
  portico:
    volumes:
      - ./portico.yaml:/etc/portico/portico.yaml:ro
```

#### 按身份源分配组

要在每次登录时同步组，在 `portico.yaml` 的 `oidc` 下添加以下配置：

```yaml
scopes: [openid, profile, email, groups]
groups_claim: groups
group_map:
  employee: staff
admin_groups: [platform_admin]
```

- 让身份源在 ID Token 中以字符串数组返回 `groups`。身份源无需额外 scope 即可返回该声明时，可以省略 `scopes`，沿用 `openid profile email`。
- 在顶层 `groups` 中定义 `staff`。组名按原有大小写与空白精确匹配。命中 `admin_groups`，或映射到配置中标为 `admin: true` 的组，都会授予浏览器管理权限。
- 空数组会清空已保存的声明。声明缺失或格式错误时，保留上次有效声明。手工加入的组和 `default_groups` 分配的组保持不变。
- **成员与预算**会标明每个分组的来源。登录同步的分组只能在身份源中修改，和手动加入的一样计入组成员名单、每人上限和组共用额度。
- Portico 按当前配置解释上次有效声明。修改 `group_map` 或 `admin_groups` 后，新配置一加载就生效，成员无需重新登录。
- 建议保留 `user_claim: sub`。需要使用其他标识时，先确认身份源能保证该标识唯一且稳定，并用 `admin_groups` 授予管理权限。`admin_subject` 只适用于 `sub`。

即使邮箱地址相同，本地账号与 OIDC 账号在 Portico 中仍视为彼此独立的身份。

---

下一篇：[接入第一个供应商 →](connect-provider.zh-CN.md) · [English](install.md)

参考：[自托管指南](https://github.com/caoergou/portico/blob/main/deploy/selfhost/README.zh-CN.md) · [接口参考](../api.md)

## 用命令行管理密钥

打不开网页控制台时，能进入容器的运维人员可以给成员创建、列出和吊销个人密钥。命令通过一个只有服务进程用户能打开的 Unix socket 调用正在运行的服务（默认是 SQLite 数据库旁边的 `operator.sock`；用 `PORTICO_OPERATOR_SOCKET` 改路径，设为 `off` 关闭）。

```sh
kubectl -n portico exec deploy/portico -- portico-server keys create -user alice@example.com -expires 2h -models deepseek-v4.1-flash -budget 1
kubectl -n portico exec deploy/portico -- portico-server keys list -user alice@example.com
kubectl -n portico exec deploy/portico -- portico-server keys revoke -user alice@example.com -id <密钥 ID>
```

`create` 只把密钥打印到标准输出，详情打印到标准错误。不带 `-expires` 时 24 小时后过期，最长 720h。每次创建和吊销都写入审计日志，操作人记为 `operator-cli`。

## 用命令行查请求记录

`portico-server requests` 通过同一个 socket 列出请求记录，用来查请求为什么慢、为什么失败。

```sh
kubectl -n portico exec deploy/portico -- portico-server requests -user alice@example.com -since 2h
kubectl -n portico exec deploy/portico -- portico-server requests -key laptop -status error -limit 200
kubectl -n portico exec deploy/portico -- portico-server requests -id <请求 ID> -json
```

- 默认显示最近 24 小时的 50 条，可以用 `-since`、`-until`、`-limit`（最多 500）调整。
- **UPLOAD MS** 是客户端上传请求用的时间，**REPLY MS** 从上传结束后开始算。上传长、回复短，说明慢在客户端到 Portico 的网络。
- **FIRST MS** 是收到供应商第一个字节的时间。
- `-json` 输出全部字段，其中的会话标识可以用在 `-session` 里。
- 这个命令只读，不显示成员发送和收到的内容。
