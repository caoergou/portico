开始 · 1 / 3 · [English](install.md)

# 安装

> 本文对应当前源码。首次公开版的验收条件见[路线图](../roadmap.zh-CN.md)。

部署需要一台装有 Docker 的主机。一个人使用时步骤相同，你自己就是管理员。默认只允许从部署主机访问。**首次启动前先选定登录方式。** 默认使用本地账号。需要公司单点登录时，请在首次启动前配置 [OIDC](#可选-oidc-登录)。用本地账号初始化后，无法原地切换到 OIDC。

## 新建实例

候选版 **v0.1.0-rc.1** 支持 Linux amd64 和 arm64。启动本机 Docker Engine 28+，腾出 8080 端口。Docker 会自动拉取镜像并创建两个持久卷。若有旧数据，请先看[备份和升级](upgrade-and-backup.zh-CN.md)。

在本机终端运行这一行（Windows 用 cmd 或 PowerShell 7+）。仅用于全新安装，若已有名为 `tollarch` 的容器、`tollarch-data` 或 `tollarch-keys` 卷，请先停下。

```sh
docker run -d --name tollarch --restart unless-stopped -p 127.0.0.1:8080:8080 -v tollarch-data:/var/lib/tollarch -v tollarch-keys:/keys ghcr.io/caoergou/tollarch:v0.1.0-rc.1 && docker exec tollarch tollarch-server setup-token
```

此命令只允许本机访问，随 Docker 重启。用 `docker stop tollarch` 停止，`docker start tollarch` 再启动。保留两个卷。若服务启动超过 10 秒，请稍后单独执行 `docker exec tollarch tollarch-server setup-token`。

### 发出第一次真实请求

1. **创建管理员并备份密钥。** 打开[初始化页面](http://localhost:8080/setup)，输入终端里的口令。下载仅提供一次的凭证封存密钥备份，安全保存在另一台设备上。
2. **接入一个供应商。** 在「供应商 → 添加供应商 → API 接入」填入 API Key，核对目标地址，点「读取模型」自动获取列表。不支持时可手填模型 ID。选一个模型，核对价格和授权范围，再点「保存并测试」。测试和调用都可能收费。
3. **发出第一条请求。** 在「模型与额度」打开模型，点「试用模型 → 发送」。收到回复后，去「我的用量」核对请求 ID 和费用。供应商测试不算个人请求，费用未知也不等于免费。

终端最后一行的初始化口令一小时后过期。若初始化前过期，执行 `docker restart tollarch && docker exec tollarch tollarch-server setup-token` 重新获取。请勿分享口令。错过密钥备份时，按[高级安装](#高级安装)第 6 步取回。之后可继续[配置客户端](#先自己用)。

### 可选的 AI 部署提示词

仅当你想让能操作本机终端的助手代为启动新实例时使用。

```text
请在这台电脑上新部署一个使用本地账号的 Tollarch 实例。
先确认 Docker Engine 28 或更高版本在本机运行。若不可用、连接的是远程引擎、
8080 端口被占用，或下列容器名、任一卷名已存在，就停下说明原因。
不要改动已有资源、对外开放端口或配置隧道。

使用镜像 ghcr.io/caoergou/tollarch:v0.1.0-rc.1。
用这个镜像后台启动名为 tollarch 的容器，加 --restart unless-stopped，不加 --demo。
只映射 127.0.0.1:8080:8080，
挂载两个新卷 tollarch-data:/var/lib/tollarch 和 tollarch-keys:/keys。

最多等 90 秒，确认 http://localhost:8080/readyz 返回 200 和 ready，
且 /setup 返回 200。失败时说明原因。成功后给我 http://localhost:8080/setup
和这条命令 docker exec tollarch tollarch-server setup-token，只展示，不执行。
我会自行创建管理员并备份凭证封存密钥。不要读取或输出任何密钥、初始化口令，
也不要调用供应商。告诉我如何保留两个卷并停止、重新启动容器。
```

## 高级安装

本节用于自行准备本地镜像、源码构建、Compose 或 OIDC。公开预览镜像 `edge` 随 `main` 更新，每次拉取的版本可能不同。要选择特定版本，请查看[发布页](https://github.com/caoergou/tollarch/releases)。

新实例要用全新的卷。已有的数据库和密钥卷请另行保留。若有旧数据，先阅读[备份与兼容性说明](upgrade-and-backup.zh-CN.md)再操作。

1. 准备本地镜像 `tollarch`。下面两条命令**只选一条**。如果已有 `tollarch:latest`，请先核对来源和版本，确认可以复用时跳过两条命令，避免覆盖。

   拉取候选版镜像，设置本指南后续命令使用的本地名称。

   ```sh
   docker pull ghcr.io/caoergou/tollarch:v0.1.0-rc.1 && docker tag ghcr.io/caoergou/tollarch:v0.1.0-rc.1 tollarch
   ```

   或者从源码构建。

   ```sh
   docker build -t tollarch https://github.com/caoergou/tollarch.git
   ```

2. 如果本地演示还在运行，先停止演示，它占用 8080 端口。然后确认本文使用的两个卷名在本机上还没有被占用。

   ```sh
   docker volume ls -q --filter 'name=^tollarch-(data|keys)$'
   ```

   没有输出，说明两个卷名都可用。如果有输出，说明以前安装时已用过列出的卷名。请先停在这里，阅读[备份与兼容性说明](upgrade-and-backup.zh-CN.md)。本文只适用于新建实例。

3. **使用 OIDC 时，不要运行下面这条命令。** 请改用[可选 OIDC 登录](#可选-oidc-登录)一节的启动命令。使用本地账号时，运行下面的命令启动 Tollarch。

   ```sh
   docker run -d --pull=never --name tollarch -p 127.0.0.1:8080:8080 -v tollarch-data:/var/lib/tollarch -v tollarch-keys:/keys tollarch
   ```

   这条命令采用 Docker 默认的安全、重启和停止设置。主机要给其他人使用时，请改用 [Compose](#给其他人使用的主机用-compose)。

   `tollarch-data` 存放数据库，`tollarch-keys` 存放自动生成的密钥。请保留这两个卷。不挂载卷时，删除容器会一并删掉数据。

   如果 Docker 提示端口已被占用（`port is already allocated`），运行 `docker rm tollarch`。把上面启动命令中的第一个 `8080` 换成其他端口号，再运行一次启动命令。第 5 步的地址也要改用这个端口号。

4. 读取一次性初始化口令。命令会等待服务器写入口令，最多等 10 秒。Tollarch 不会把口令打印到日志中。

   ```sh
   docker exec tollarch tollarch-server setup-token
   ```

   若未显示口令，用 `docker logs tollarch` 查看启动报错后重试。若已完成初始化，请直接登录。口令一小时后过期。若还没完成初始化口令就已过期，运行 `docker restart tollarch` 再重做这一步。

5. 在宿主机上打开 [http://localhost:8080/setup](http://localhost:8080/setup)。输入初始化口令、确认公开地址，并创建首位管理员账号（密码至少 10 个字符）。完成之前，`/v1/models` 这类模型接口返回 `503 setup_required`。
6. 在初始化完成页面下载凭证封存密钥的备份（`tollarch-credential-key.txt`），并将其保存在宿主机与数据卷之外、受访问控制的密钥库中。下载只有一次：第二次请求 `POST /setup/backup` 会返回 `404`，下载前重启 Tollarch 也会返回 `404`。关闭页面只会隐藏下载按钮，该备份仍可由已登录的管理员会话获取，直到完成下载或重启 Tollarch。如果错过了下载，可以从 `tollarch-keys` 数据卷直接复制出同一把密钥：

   ```sh
   docker cp tollarch:/keys/credential-key tollarch-credential-key.txt
   ```

   使用 Compose 时，执行 `docker compose cp tollarch:/keys/credential-key tollarch-credential-key.txt`。将该文件存入受访问控制的密钥库后删除本地副本。缺少该密钥时，数据卷丢失后将无法解密已保存的供应商密钥与出站代理凭证。

### 以后修改设置

若用单行 Docker 命令启动，请先按[高级安装](#高级安装)第 1 步为原版本镜像设置本地名称。修改设置后，需要重新创建容器。除了这次修改的选项，其他启动选项都要保持不变。数据保留在卷里。请把启动选项保存在下面两个文件里，避免遗漏。这样还会启用与 Compose 相同的保护措施。

1. 在一个单独的目录里，把设置存为 `tollarch.env`。如果启动时用了 OIDC，直接在已有文件中添加下面这行即可。**不要给变量值加引号**，否则 Docker 会把引号一起传给 Tollarch。文件里可能有密钥，请运行 `chmod 600 tollarch.env`。

   ```env
   TOLLARCH_CATALOG_URL=https://models.dev/api.json
   ```

   这项设置会定期更新模型目录和价格。

2. 在同一目录里，把完整命令存为 `tollarch-run.sh`。如果启动 Tollarch 时用的端口与示例不同，请在命令中换成实际的端口。原来用过的额外选项也要保留。

   ```sh
   docker run -d --pull=never --name tollarch \
     --read-only --cap-drop ALL --security-opt no-new-privileges \
     --restart unless-stopped --stop-timeout 20 \
     --env-file tollarch.env \
     -p 127.0.0.1:8080:8080 \
     -v tollarch-data:/var/lib/tollarch -v tollarch-keys:/keys \
     tollarch
   ```

3. 替换容器。以后每次改动这两个文件中的任何一个，都要重做这一步。

   ```sh
   docker stop tollarch
   docker rm tollarch
   sh tollarch-run.sh
   ```

   用 `docker ps --filter name=tollarch` 确认状态变为 `healthy`。若启动失败，运行 `docker logs tollarch` 查看原因，改正文件后重做这一步。

**下文各节以 Compose 为例。** 提到 `.env` 时，改用 `tollarch.env`。提到 `docker compose up -d` 时，重做第 3 步。`TOLLARCH_PORT` 只在 Compose 中有效。

升级或回滚请按[升级单个容器](upgrade-and-backup.zh-CN.md#升级单个容器)操作。

### 给其他人使用的主机用 Compose

**已经在用 `docker run` 运行 Tollarch？** 请[把已有实例迁到 Compose](#把已有实例迁到-compose)。下面的步骤会另外创建一个空实例。

Compose v2 和 `tollarch-run.sh` 示例使用同一个本地镜像。两者都将容器的根文件系统设为只读，移除全部 Linux capability，并禁止进程在执行程序时获得额外权限（`no-new-privileges`）。停止容器时，Docker 最多等待 20 秒。除非你手动停止容器，否则 Docker 会自动重启它。两个示例都启用了模型目录和价格的定期更新。

1. 按[高级安装](#高级安装)的第 1 步准备镜像，把 [compose.yaml](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/compose.yaml) 复制到新的空目录。
2. 在新目录创建 `.env`，写入以下两行。选择本机未使用的项目名来隔离数据卷。若终端已设置同名环境变量，先清除或确认值一致。需要 OIDC 时，现在就把[可选 OIDC 登录](#可选-oidc-登录)一节的配置一并写入。源码仓库的 Compose 文件默认使用本地的 `tollarch` 镜像，并关闭自动拉取。下面明确写出本地镜像名。

   ```env
   COMPOSE_PROJECT_NAME=tollarch-pilot
   TOLLARCH_IMAGE=tollarch
   ```

3. 运行 `docker compose config --images`，确认输出为 `tollarch`，再启动。命令会等到 Tollarch 就绪才返回。如果失败，用 `docker compose logs tollarch` 查看原因。

   ```sh
   docker compose up -d --wait --pull never
   ```

4. 使用本地账号时，读取初始化口令，再做[高级安装](#高级安装)的第 5、6 步。使用 OIDC 时，直接打开公开地址。

   ```sh
   docker compose exec tollarch tollarch-server setup-token
   ```

### 把已有实例迁到 Compose

以下步骤适用于按本指南创建的 `tollarch` 容器，使用两个命名卷和本机回环端口。请保留原启动命令和设置。如果用了 `--rm`、自定义网络或其他启动命令，请停在这里。安排停机时间，验证完成前暂停对外服务。

**准备新目录。** 把 [compose.yaml](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/compose.yaml) 复制到该目录，在这里打开新的 Bash 终端。确认项目名 `tollarch-move` 和本地镜像标签 `tollarch:move` 尚未使用。终端变量优先于 `.env`，所以先清除它们。列出挂载、变量名和端口，再给当前运行的镜像打标签。即便回滚到了 `tollarch:previous`，也会用对镜像。

```sh
unset "${!TOLLARCH_@}" "${!COMPOSE_@}" DATABASE_URL
docker inspect --format '{{range .Mounts}}{{println .Type .Name .Destination}}{{end}}' tollarch
docker inspect --format '{{range .Config.Env}}{{println (index (split . "=") 0)}}{{end}}' tollarch
docker port tollarch
docker tag "$(docker inspect --format '{{.Image}}' tollarch)" tollarch:move
```

**新建仅自己可读写的 `.env`**（权限 `600`）。按本指南首次启动的实例可用以下设置。若改过模型目录设置，请沿用原值。若主机端口不是 8080，请把 `TOLLARCH_PORT` 设为原端口。

```env
COMPOSE_PROJECT_NAME=tollarch-move
TOLLARCH_IMAGE=tollarch:move
TOLLARCH_CATALOG_URL=off
```

把原 `tollarch.env` 中的设置和所有 `-e` 选项都写进去，包括对外地址和密钥。每个变量只保留实际生效的值。密钥值用单引号括起来。对照上面的变量名逐一核对。找不到原值就停下。`docker inspect` 和 `docker compose config` 的原始输出可能含有密钥。

**在 `compose.yaml` 旁保存 `compose.override.yaml`。** 对照上面 `/var/lib/tollarch` 和 `/keys` 对应的卷名，**只改两处 `name:` 后面的值**。服务引用的是上一行的键名。改了键名，服务可能挂载空卷。

```yaml
volumes:
  tollarch-data:
    name: tollarch-data
    external: true
  tollarch-keys:
    name: tollarch-keys
    external: true
```

Compose 只传递列出的变量。每个额外变量都要在覆盖文件的 `services.tollarch.environment` 下加一行，例如 `TOLLARCH_OPERATOR_SOCKET: ${TOLLARCH_OPERATOR_SOCKET:?required}`。用过 `TOLLARCH_DATABASE_URL` 或 `TOLLARCH_CREDENTIAL_SEAL_KEYS` 也要照此添加。在 `services.tollarch.volumes` 下补齐原来的文件挂载，保留主机绝对路径、容器内路径和读写权限。参见[配置文件示例](#用配置文件设置-oidc)。

**切换前核对。** 只创建新容器，暂不启动。下面的 Python 3 脚本会比较镜像、挂载、端口和所有原环境变量的值，不输出变量值。任一命令失败或没看到 `OK`，都请保持原容器运行，改正文件后重新核对。

```sh
docker compose create --pull never &&
python3 - <<'PY'
import json, subprocess

def docker(*args):
    return subprocess.check_output(["docker", *args]).decode().strip()

def mounts(c):
    return {m["Destination"]: (m["Type"], m.get("Name"), m["Source"], m["RW"])
            for m in c["Mounts"]}

def env(c):
    return dict(v.split("=", 1) for v in c["Config"]["Env"])

new_id = docker("compose", "ps", "--all", "-q", "tollarch")
old, new = json.loads(docker("inspect", "tollarch", new_id))
if old["Image"] != new["Image"] or mounts(old) != mounts(new):
    raise SystemExit("Check image and mounts")
if old["HostConfig"]["PortBindings"] != new["HostConfig"]["PortBindings"]:
    raise SystemExit("Check ports")
before, after = env(old), env(new)
for key, value in before.items():
    if after.get(key) != value:
        raise SystemExit("Check " + key)
defaults = {"TOLLARCH_CATALOG_URL": "off", "TOLLARCH_ALLOW_LOOPBACK_EGRESS": "0",
            "TOLLARCH_DATA_DIR": "/var/lib/tollarch", "TOLLARCH_KEYS_DIR": "/keys"}
for key in after.keys() - before.keys():
    if after[key] and after[key] != defaults.get(key):
        raise SystemExit("Unexpected " + key)
print("OK")
PY
```

**切换容器。** 运行 `docker stop -t 30 tollarch` 释放端口。趁停机把[数据库和密钥备份](upgrade-and-backup.zh-CN.md#需要备份的内容)到主机外。让原容器保持停止状态，只启动刚核对过的新容器。

```sh
docker compose start tollarch
docker compose ps --all
```

等状态变为 `healthy` 后，用原管理员账号登录，核对成员和设置。如果出现初始化页面，**不要继续初始化**。要恢复原容器，执行 `docker compose down && docker start tollarch`。确认迁移成功后，用 `docker rm tollarch` 移除已停止的原容器。保留两个卷和覆盖文件。

## 先自己用

用刚创建的管理员账号即可。无需另建分组、服务账号，也不用设置共用额度或 OIDC。以下测试和调用都可能产生费用。

1. 在「供应商」里[添加一个供应商](connect-provider.zh-CN.md#手动录入与模型授权)，选一个模型，核对价格，点击「保存并测试」。除非实例配置了其他默认分组，新自建实例会在「对谁开放」里预选「默认分组」；保留它，成员就能使用这个模型，也可以以后再分享。显示「未计价」时，点它填写价格，否则费用未知。这一步检查供应商，成功后还要用自己的账号发一次请求。
2. 打开「模型与额度」，点击模型名，在「试用模型」里点「发送」。收到回复后，打开「我的用量」，在「最近请求」里按时间和模型找到这条记录，点开核对请求 ID 和费用。
3. **客户端接入** → 选择已安装的客户端 → **更改**，核对模型和操作系统。Cursor 需要公网 HTTPS，本地地址请选择其他客户端。
    - **创建密钥并复制配置** → 粘贴到页面指定的文件。
    - **创建密钥并复制命令** → 在本机运行，保存密钥后再把配置复制到指定文件。
    - 已有密钥？使用模板前，在本机把 `YOUR_TOLLARCH_API_KEY` 换成已保存的密钥。
    - 如果有**命令行工具**，可点**复制**，在终端运行命令。没有已登录的电脑时，先复制安装命令。[安装说明](member-setup.zh-CN.md#命令行工具)
4. **验证接入** → 如有提示，先选择密钥 → 按页面提示发一条短消息。在**我的用量**里按时间和模型核对费用。一条消息可能产生多次计费请求。

以后可以在同一实例邀请同事，无需重装或迁移。远程访问先按下文配置 HTTPS。如果添加供应商时保留了「对谁开放」里的「默认分组」，成员已经可以使用这些模型。否则要先分享：打开「成员与预算」的「分组与上限」，点「默认分组」的「可用模型」一栏，勾选模型并保存。关闭面板，切回「成员」标签页，点「邀请成员」。填写同事的邮箱，确认选择了「默认分组」（面板会显示该组可用的模型数和每人上限；点 **设置每人上限** 可直接修改上限），点「生成邀请链接」。生成链接后会自动复制；如果浏览器不允许复制，再点「复制链接」，私发给同事。

## 公开地址、HTTPS 反向代理与可信代理

在邀请远程成员前，请在 Tollarch 前方配置 HTTPS 反向代理：

- 保持 Tollarch 仅绑定在 `127.0.0.1:8080`，由反向代理终结 TLS。
- 保留公开的 `Host` 请求头，并关闭响应缓冲，确保 Server-Sent Events（SSE）流式输出不产生延迟。
- 在 `.env` 中显式设置公开的 HTTPS 源地址（或在 `tollarch.yaml` 中设置 `public_url`）——Tollarch 使用该配置项而非读取 `X-Forwarded-Proto`：

  ```env
  TOLLARCH_PUBLIC_URL=https://ai.example.com
  ```

- 配置可信反向代理的 IP 或 CIDR（在 `tollarch.yaml` 中设置 `trusted_proxies`，或在 `.env` 中以逗号分隔设置 `TOLLARCH_TRUSTED_PROXIES`，例如 `127.0.0.1/32,10.0.0.0/8`），并让反向代理转发 `X-Forwarded-For` 或 `X-Real-IP`。这样登录、首次设置与接入码的速率限制会按各真实客户端分别计数，避免全部流量共享反向代理地址；密钥的 IP 白名单与最近使用 IP 也会指向真实客户端，不配置时两者看到的都是反向代理。请求记录里的来源地址遵循同一规则。来自未列入列表对端的转发头会被直接忽略。
- 如需经由反向代理或从非回环地址抓取 `/metrics`，请在 `.env` 中设置 `TOLLARCH_METRICS_TOKEN`，并在请求时携带 `Authorization: Bearer <token>`。

修改 `.env` 后执行 `docker compose up -d` 使其生效。其他可选设置（如默认值为 `8080` 的 `TOLLARCH_PORT`、用于放行私网供应商的 `TOLLARCH_EGRESS_ALLOW_CIDRS`）详见[自托管指南](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/README.zh-CN.md)。如果修改了 `TOLLARCH_PORT` 且前方没有反向代理，请在该宿主机端口打开 `/setup`，或将 `TOLLARCH_PUBLIC_URL` 设为匹配的地址（例如 `http://localhost:<端口>`），因为容器内的 Tollarch 无法获知宿主机映射端口。加载签名插件包需要另一个 Compose 文件和一个 Tollarch 能读取的目录，见[加载签名插件包](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/README.zh-CN.md#加载签名插件包)。

**“当前地址与 Tollarch 的对外地址不一致。”** 登录前或保存更改被拒绝时（[`403 origin_mismatch`](../api.md#portal-sign-in-methods)），你可能会看到这条提示。请核对浏览器地址和提示地址的协议、主机名和端口。确认是团队使用的地址后再打开。不确定时，先联系管理员核实。

如果提示的地址已过期，管理员可以更正 `.env` 中的 `TOLLARCH_PUBLIC_URL`，然后执行 `docker compose up -d --pull never`。使用配置文件时，请更正 `tollarch.yaml` 中的 `public_url` 并重启 Tollarch。使用 OIDC 时，还要更新已登记的回调地址。请确认反向代理原样转发 `Host` 和 `Origin` 请求头。重新从对外地址登录，再试一次刚才的操作。

## 可选的出站连接上限

如果所用镜像和 Compose 文件支持以下设置，可以调整两批请求之间保留的空闲 HTTP 连接数。每个出站连接池的空闲连接总上限由 `TOLLARCH_EGRESS_MAX_IDLE_CONNS` 设置，默认 `512`。单个主机的空闲连接上限由 `TOLLARCH_EGRESS_MAX_IDLE_CONNS_PER_HOST` 设置，默认 `128`。这两项设置不限制在途请求数。

如果经常向同一供应商同时发出 200 个 HTTP/1.1 请求，可尝试在 `.env` 中设置 `TOLLARCH_EGRESS_MAX_IDLE_CONNS_PER_HOST=256`。调高上限可减少重复握手，但各代理的独立连接池也可能占用更多内存和文件描述符。Tollarch 在启动时读取正整数，缺失或无效的设置使用各自的默认值，单主机上限不会超过连接池总上限。修改后执行 `docker compose up -d` 使其生效。

## 登录方式：本地账号与可选 OIDC

### 本地账号（默认）

完成 `/setup` 后即可使用本地邮箱与密码登录。密码采用 Argon2id 哈希存储（至少 10 个字符）。管理员可在**成员与预算**页面生成一次性邀请链接（有效期 7 天）以及 1 小时有效的密码重置链接。

### 可选 OIDC 登录

> 请在完成首次 `/setup` **之前**选定 OIDC。已经使用本地账号完成初始化的实例无法原地切换为 OIDC。

要通过组织的 OpenID Connect 身份提供商登录，请先完成[高级安装](#高级安装)的第 1、2 步。如果使用 Compose，请改为执行[改用 Compose](#给其他人使用的主机用-compose) 的第 1、2 步。然后按以下步骤配置 OIDC。

1. 在身份提供商处将 `<public_url>/auth/callback`（例如 `https://ai.example.com/auth/callback`）登记为回调地址（redirect URI）。
2. 生成会话密钥（至少 32 字节，例如 `openssl rand -hex 32`）与凭证封存密钥（例如 `openssl rand -base64 32`）。在首次启动前配置 OIDC 时，Tollarch 会跳过 `/setup`，且不会自动生成这两把密钥，因此必须显式提供。
3. 启动 Tollarch 前，先把以下设置写入文件。使用 `docker run` 时，把设置写入 `tollarch.env`。**不要给变量值加引号**，否则 Docker 会把引号一起传给 Tollarch。使用 Compose 时，把设置写入 `.env`，用单引号括起密钥值。文件中含有密钥，请对该文件执行 `chmod 600`。

   ```env
   TOLLARCH_PUBLIC_URL=https://ai.example.com
   TOLLARCH_OIDC_ISSUER=https://idp.example.com
   TOLLARCH_OIDC_CLIENT_ID=tollarch
   TOLLARCH_OIDC_CLIENT_SECRET=your-client-secret
   TOLLARCH_SESSION_SECRET=replace-with-at-least-32-random-bytes
   TOLLARCH_CREDENTIAL_SEAL_KEY=replace-with-32-byte-base64-key
   TOLLARCH_ADMIN_SUB=exact-admin-sub-claim
   ```

4. 首次启动 Tollarch。在 `tollarch.env` 所在的目录运行：

   ```sh
   docker run -d --pull=never --name tollarch --env-file tollarch.env -p 127.0.0.1:8080:8080 -v tollarch-data:/var/lib/tollarch -v tollarch-keys:/keys tollarch
   ```

   使用 Compose 时，改为运行 `docker compose up -d --wait --pull never`。

5. 等 `docker ps --filter name=tollarch` 显示 `healthy` 后，运行 `docker logs tollarch`（Compose 用 `docker compose logs tollarch`），确认日志里有 `OIDC sign-in enabled`。如果出现的是 `setup required`，说明 Tollarch 没有读到这些设置。这时不要打开初始化页面。改正文件，运行 `docker rm -f tollarch`，再重做第 4 步。使用 Compose 时只需重做第 4 步。
6. 确认能通过公开地址访问 Tollarch。登录时，身份提供商会将浏览器重定向到这个地址。远程地址需要先配好 [HTTPS 反向代理](#公开地址https-反向代理与可信代理)。然后打开这个地址，通过身份提供商登录。这时没有初始化口令，也没有初始化页面。
7. 将 `TOLLARCH_CREDENTIAL_SEAL_KEY` 备份到有访问控制的密钥库。密钥库必须位于宿主机和数据卷之外。没有这把密钥，将无法解密已保存的供应商密钥与出站代理凭证。

#### 用配置文件设置 OIDC

第 3 步也可以用 `tollarch.yaml` 配置 OIDC。下面以指定分组为例。

```yaml
profile: selfhost
public_url: https://ai.example.com
database: /var/lib/tollarch/tollarch.db
optional_plugin_dirs:
  - path: /etc/tollarch/selfhost/plugins
    when_any_env: [TOLLARCH_UPSTREAM_MODEL]
oidc:
  issuer: https://idp.example.com
  client_id: tollarch
  client_secret: !env TOLLARCH_OIDC_CLIENT_SECRET
  session_secret: !env TOLLARCH_SESSION_SECRET
  user_claim: sub
  admin_subject: exact-admin-sub-claim
  default_groups: [members]
groups:
  members:
    allow: ["model:*"]
```

这时，第 3 步的环境变量文件只需写入三把密钥和配置文件在容器内的路径。

```env
TOLLARCH_CONFIG=/etc/tollarch/tollarch.yaml
TOLLARCH_OIDC_CLIENT_SECRET=your-client-secret
TOLLARCH_SESSION_SECRET=replace-with-at-least-32-random-bytes
TOLLARCH_CREDENTIAL_SEAL_KEY=replace-with-32-byte-base64-key
```

第 4 步还要挂载 `tollarch.yaml`。Tollarch 以用户 `65532` 运行，必须能读取这个文件。

```sh
docker run -d --pull=never --name tollarch --env-file tollarch.env -v "$PWD/tollarch.yaml:/etc/tollarch/tollarch.yaml:ro" -p 127.0.0.1:8080:8080 -v tollarch-data:/var/lib/tollarch -v tollarch-keys:/keys tollarch
```

使用 Compose 时，在 `compose.yaml` 所在目录的 `compose.override.yaml` 中添加这项挂载。

```yaml
services:
  tollarch:
    volumes:
      - ./tollarch.yaml:/etc/tollarch/tollarch.yaml:ro
```

#### 按身份源分配组

要在每次登录时同步组，在 `tollarch.yaml` 的 `oidc` 下添加以下配置：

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
- Tollarch 按当前配置解释上次有效声明。修改 `group_map` 或 `admin_groups` 后，新配置一加载就生效，成员无需重新登录。
- 建议保留 `user_claim: sub`。需要使用其他标识时，先确认身份源能保证该标识唯一且稳定，并用 `admin_groups` 授予管理权限。`admin_subject` 只适用于 `sub`。

即使邮箱地址相同，本地账号与 OIDC 账号在 Tollarch 中仍视为彼此独立的身份。

---

下一篇：[接入第一个供应商 →](connect-provider.zh-CN.md) · [English](install.md)

参考：[自托管指南](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/README.zh-CN.md) · [接口参考](../api.md)

## 用命令行管理密钥

打不开网页控制台时，能进入容器的运维人员可以给成员创建、列出和吊销个人密钥。命令通过一个只有服务进程用户能打开的 Unix socket 调用正在运行的服务（默认是 SQLite 数据库旁边的 `operator.sock`；用 `TOLLARCH_OPERATOR_SOCKET` 改路径，设为 `off` 关闭）。

在本机的 POSIX shell 中，把 `member_id` 设为目标成员的 Tollarch 用户 ID，例如 `member_id='alice@example.com'`。核对成员后，只复制需要的操作。

**列出该成员的密钥**

```sh
kubectl -n tollarch exec deploy/tollarch -- tollarch-server keys list -user "${member_id:?}"
```

**创建一把两小时后过期的密钥**　命令会显示密钥明文，请在只有你能看到的终端运行。

```sh
kubectl -n tollarch exec deploy/tollarch -- tollarch-server keys create -user "${member_id:?}" -expires 2h -models deepseek-v4.1-flash -budget 1
```

`create` 只把密钥打印到标准输出，详情打印到标准错误。不带 `-expires` 时 24 小时后过期，最长 720h。每次创建和吊销都写入审计日志，操作人记为 `operator-cli`。

**吊销一把密钥**　先核对上面 `keys list` 返回的密钥 ID，在同一个 shell 中将 `key_id` 设为该 ID。不要填入密钥明文。

```sh
kubectl -n tollarch exec deploy/tollarch -- tollarch-server keys revoke -user "${member_id:?}" -id "${key_id:?}"
```

## 用命令行查请求记录

`tollarch-server requests` 通过同一个 socket 列出请求记录，用来查请求为什么慢、为什么失败。

**成员最近两小时的请求**　在本机的 POSIX shell 中把 `member_id` 设为该成员的 Tollarch 用户 ID。

```sh
kubectl -n tollarch exec deploy/tollarch -- tollarch-server requests -user "${member_id:?}" -since 2h
```

**查询密钥 `laptop` 的失败请求，最多 200 条**

```sh
kubectl -n tollarch exec deploy/tollarch -- tollarch-server requests -key laptop -status error -limit 200
```

**用 JSON 查看一条请求**　把 `request_id` 设为响应头 `X-Tollarch-Request-Id` 的完整值。

```sh
kubectl -n tollarch exec deploy/tollarch -- tollarch-server requests -id "${request_id:?}" -json
```

- 默认显示最近 24 小时的 50 条，可以用 `-since`、`-until`、`-limit`（最多 500）调整。
- **UPLOAD MS** 是客户端上传请求用的时间，**REPLY MS** 从上传结束后开始算。上传长、回复短，说明慢在客户端到 Tollarch 的网络。
- **FIRST MS** 是收到供应商第一个字节的时间。
- `-json` 输出全部字段，其中的会话标识可以用在 `-session` 里。
- 这个命令只读，不显示成员发送和收到的内容。
