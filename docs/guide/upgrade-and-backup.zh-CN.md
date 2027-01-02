日常管理 · 3 / 3 · [English](upgrade-and-backup.md)

# 升级与备份

> 本文对应当前源码。首次公开版的验收条件见[路线图](../roadmap.zh-CN.md)。

单机使用 SQLite 时，Tollarch 将运行状态存放在一个数据库中，并使用保存在数据卷之外的封存密钥加密供应商凭证。更换镜像前，请先备份数据库和密钥，并核对下文的自动快照条件。

## 从 Portico 升级

可以直接升级到 Tollarch。新装实例才使用空卷。请先在副本上演练，整个切换期间停掉旧进程，避免两个版本同时写入。

使用 Compose 时，请保留旧项目文件。更名后的项目默认会新建数据卷。请在顶层 `volumes` 中为 `tollarch-data` 和 `tollarch-keys` 分别设置 `external: true`，将各自的 `name` 设为实际使用的旧卷名。通过 `services.tollarch.environment` 传入实际数据库路径。启动前核对两个挂载，找不到原数据库或封存密钥就停止升级。若密钥由外部提供，请核对配置的密钥来源。

1. 记录当前镜像摘要、配置和模型名，备份数据库和独立的密钥卷。PostgreSQL 继续使用原库。SQLite 沿用原卷和原文件名，显式把 `TOLLARCH_DATABASE` 设为容器内实际路径，例如 `/var/lib/tollarch/portico.db`。在新目录挂载旧卷时要同步改路径。
2. 把原有设置转为 `TOLLARCH_*`，保留原值和密钥来源。启动命令改为 `tollarch-server`。同步更新挂载、探针和监控。若[已安装插件](https://github.com/caoergou/tollarch-plugins/blob/main/docs/upgrade-and-withdrawal.zh-CN.md)，将签名包复制到新目录，副本后缀由 `*.portico.json` 改为 `*.tollarch.json`。文件内容、公钥和报告挂载保持不变。原有模型名按配置保留，切换示例槽位时同步更新授权和客户端。不要同时更换封存密钥。
3. 先启动一个副本。新版沿用旧的个人密钥，新增密钥以 `tla_` 开头。核对管理员登录、模型、余额、未结算记录、旧请求 ID 和一笔测试请求。配置文件中的静态密钥会得到新编号，跨版本查账请使用请求 ID。响应头改为 `X-Tollarch-Request-Id`。同步更新代理、插件和客户端发出的 `X-Portico-*` 请求头，包括会话与任务 ID。新版只识别 `X-Tollarch-*`。
4. 恢复流量前，检查归档规则和授权插件是否按静态密钥的 `cfg_` 编号匹配。将规则中的旧编号替换为新编号，核对实际留存级别和授权结果。保留旧编号，用于查询历史归档和账本。
5. 成员可继续使用仍有效的个人密钥。换命令行工具时先备份客户端文件，用旧版 `portico reset --all` 还原托管的设置，再用 `tollarch login` 和 `tollarch setup` 重新配置。遇到手改冲突先对比备份，保留用户修改。
6. 验证通过再恢复流量。失败时先停新版，保留故障副本，恢复配套的旧镜像、配置、升级前数据库和密钥。若已恢复流量，先核对新增账目，直接恢复旧快照会丢掉这些记录。

## 需要备份的内容

请将以下两项内容分别保存在宿主机之外：

1. **SQLite 数据卷**（`tollarch-data`，[安装指南](install.zh-CN.md)中的两种方式都将它挂载到 Docker 镜像的 `/var/lib/tollarch`，直接运行二进制文件时默认使用 `/data`）：存放当前 SQLite 文件（默认是 `tollarch.db`，升级后可能仍是 `portico.db`），包含成员、密钥元数据、已封存的供应商账号、花费上限、实时预留、审计记录与用量账本。
2. **凭证封存密钥**：
   - 若通过首次 `/setup` 完成初始化，请同时保留 `tollarch-keys` 数据卷（`/keys`）以及初始化完成时下载的一次性密钥备份。
   - 若通过环境变量提供封存密钥，请备份 `TOLLARCH_CREDENTIAL_SEAL_KEY`（轮转期间同步备份 `TOLLARCH_PREVIOUS_CREDENTIAL_SEAL_KEY`）。默认 `compose.yaml` 已透传这两个变量；如使用 `TOLLARCH_CREDENTIAL_SEAL_KEYS` 进行多密钥环轮转，请在 `compose.yaml` 的 `services.tollarch.environment` 下显式补充映射 `TOLLARCH_CREDENTIAL_SEAL_KEYS`，并同步备份其值。使用新主密钥与旧密钥启动服务后，请运行 `tollarch-server reseal` 重新封存已保存的供应商与代理凭证，再移除 `TOLLARCH_PREVIOUS_CREDENTIAL_SEAL_KEY`（或 `TOLLARCH_CREDENTIAL_SEAL_KEYS` 中的旧密钥项）。
   - 务必将封存密钥存放在**宿主机与数据卷之外**、受访问控制的密钥库中。缺失该密钥时，Tollarch 无法解密已保存的供应商 API Key 或出站代理密码。

## 升级前自动快照与防回退保护

每当 Tollarch 以不同的程序版本启动，或检测到存在待执行的数据库迁移时，都会在执行任何 DDL 变更前自动保护数据：

- **按编号迁移。** 当前源码用 `schema_migrations` 记录迁移版本，在 SQLite 中同步 `PRAGMA user_version`。首次公开发布之前的构建可能缺少该表。程序会拒绝启动未跟踪或版本过新的数据库。请一起保留旧镜像、数据库和密钥卷。请勿手动补表，或仅凭版本号判断可原地升级。
- **数据版本 4**。请使用当前源码或明确支持版本 4 的发行版。该版本可记录一笔费用是否为估算值。升级后，历史金额和待结算状态保持不变。最低程序版本 `v0.1.0` 指计划中的首个公开版。同名的私测版已撤回，早于这些迁移。
- **自动 `VACUUM INTO` 快照**：在应用任何 schema 变更之前，Tollarch 会将一致性 SQLite 快照写入 `<data_dir>/backups/pre-<old-version>-<UTC>.db`（目录权限 `0700`，文件权限 `0600`）。快照中的已封存凭证仍保持密文状态。
- **备份失败即拒绝启动（fail-closed）**：若快照无法写入（例如权限不足或磁盘空间耗尽），Tollarch 会直接退出，不会修改当前数据库。
- **保留份数与目录位置**：成功启动后，Tollarch 默认保留最近 5 份快照。可在 `.env` 中覆盖默认设置：

  ```env
  TOLLARCH_BACKUP_DIR=backups
  TOLLARCH_BACKUP_RETENTION=5
  ```

  在数据卷内手动创建的 `TOLLARCH_BACKUP_DIR` 必须允许 Tollarch 写入，且目录权限须为 `0700`。

> 自动快照默认与数据库位于同一个数据卷中。请定期将快照复制到宿主机之外，避免数据卷或磁盘故障同时导致数据库与备份丢失。

构建时没有传 `--build-arg VERSION=…` 的镜像版本号为 `dev`。在两个这样的镜像间升级，只有待执行的数据库迁移才会触发快照。请保留原镜像，升级前停止实例，将数据库和密钥备份分别存放到主机之外。

## PostgreSQL

设置 `TOLLARCH_DATABASE_URL=postgres://…` 后，状态存入 PostgreSQL。首次启动时 Tollarch 在集群级咨询锁下初始化与 SQLite 一致的 Schema `v1` 基线，并对高版本 `schema_migrations` 执行相同的防回退拒绝保护。

**每次升级前** → 用 `pg_dump` 备份数据库，另存凭证封存密钥。PostgreSQL 模式不自动创建快照。

### 从 SQLite 迁移

1. **保留 SQLite 数据卷**。切换前先备份数据库和密钥。配置了 `persistence.existingClaim` 时，数据卷由 Chart 外部管理。
    - **Chart 创建的卷** → 核对 Pod 的命名空间和挂载的 PVC 名称。以默认配置安装 `demo` 时，PVC 名为 `demo-tollarch`。
    - **执行 `helm upgrade` 前** → 把这两个值代入 `kubectl -n "$NAMESPACE" annotate pvc "$CLAIM" helm.sh/resource-policy=keep`。切换到 PostgreSQL 后 Chart 会移除 PVC 声明，恢复 SQLite 时，用 `persistence.existingClaim` 挂回旧卷。它只包含切换前的数据。
2. **停止 Tollarch** → 先试跑，再复制。请把下面两条命令中的 SQLite 示例路径都改成已备份的实际文件路径。

```sh
tollarch-server migrate-to-postgres --sqlite-path /var/lib/tollarch/tollarch.db --postgres-url "$TOLLARCH_DATABASE_URL" --dry-run
tollarch-server migrate-to-postgres --sqlite-path /var/lib/tollarch/tollarch.db --postgres-url "$TOLLARCH_DATABASE_URL"
```

3. **核对行数和费用合计** → 设置 `TOLLARCH_DATABASE_URL` → 启动 Tollarch。原密钥继续有效。
4. **使用 `tollarch-server keys`** → 指定 `TOLLARCH_OPERATOR_SOCKET=/keys/operator.sock`。PostgreSQL 模式没有本地数据库目录。

### 用 Helm 滚动升级

**等新 Pod 就绪** → 旧 Pod 停止接收流量 → 等在途请求结束 → 退出。

1. **停止新流量**。Kubernetes 1.30+ 可设 `lifecycle.preStop.sleep.seconds: 10`，为负载均衡移除旧 Pod 留出 10 秒。
2. **等在途请求结束**。设 `drainTimeoutSeconds: 45`，让网关在钩子结束后最多等 45 秒。默认等 15 秒，超时会取消剩余请求。
3. **核对总时长**。按上例，`terminationGracePeriodSeconds` 要大于 55 秒，Chart 默认 120 秒。

### 多副本检查

- **部署** → 使用 [`values-postgres-replicas.yaml`](https://github.com/caoergou/tollarch/blob/main/deploy/helm/tollarch/values-postgres-replicas.yaml)。供应商线路、固定模型名、会话暂停和成员可见性仍按 1.5 秒轮询。见[多副本部署](multi-replica.zh-CN.md)和[已知限制](../known-limitations.zh-CN.md)。
- **验收** → 手动运行 `scripts/multi-replica-acceptance.sh`。三个副本共用 PostgreSQL 16，检查下一请求的授权与护栏、并发额度和流式中断恢复。

<details>
<summary>护栏返回 503，先查什么？</summary>

- **检查数据库延迟和连接池**。模型尝试、原生 token 计数、本地估算和管理员测试都会读取已保存策略。每条请求最多等 1 秒，含等连接的时间。并发请求可共用读取，一条请求可能连续等两次读取。
- **先看请求记录**。`503 guardrail_policy_unavailable` 会结束请求，网关不再切换供应商。若已有尝试到达供应商，重试前核对 `X-Should-Retry`。
- **核对策略**。滚动升级时，旧副本可能沿用缓存的旧策略。已保存策略损坏时，管理员须[替换护栏策略](../api.md#8-safety-guardrails)，否则新副本会拒绝所有受保护的模型请求。

</details>

## 安全升级清单

以下步骤适用于 Compose。用 `docker run` 运行的实例请按[升级单个容器](#升级单个容器)操作。

以下拉取镜像的步骤仅适用于已核实的发布版本及受支持的数据库。使用本地构建时，先用副本验证，保留本地镜像设置，跳过远程拉取。

1. 先读[各版本的升级步骤](#各版本的升级步骤)中当前版本之后的部分。修改配置前记下当前的 `TOLLARCH_IMAGE` 镜像标签，并确认已在宿主机之外保存了凭证封存密钥副本与近期数据库备份。
2. 将 `.env` 中的 `TOLLARCH_IMAGE` 设为已核实的发布镜像。也可以换用新版本发布的 `compose.yaml`，并移除已有的镜像覆盖设置。运行 `docker compose config --images`，如果输出的镜像与核实过的不符，请先停止操作。
3. 拉取已核实的镜像并重建容器。源码仓库的 Compose 配置关闭了自动拉取，因此仅为这次拉取指定策略。

   ```sh
   docker compose pull --policy always tollarch
   docker compose up -d tollarch
   ```

4. 确认 Tollarch 健康检查通过，并核对日志中已写入升级前快照：

   ```sh
   curl -fsS http://127.0.0.1:8080/healthz
   docker compose logs --tail=50 tollarch
   ```

5. 使用已有的个人密钥发送一条测试请求，并确认该请求出现在**请求记录**页面中。

### 升级单个容器

以下步骤适用于用 `docker run` 启动、数据保存在默认 SQLite 数据库里的实例。升级时需要 `tollarch-run.sh` 和 `tollarch.env`。还没有这两个文件时，先做[以后修改设置](install.zh-CN.md#以后修改设置)的第 1、2 步。所有命令都在这两个文件所在的目录里运行。

1. 先做上面清单的第 1 步。给当前容器使用的镜像再打一个标签，然后构建新镜像。这期间 Tollarch 继续运行。

   ```sh
   docker tag "$(docker inspect --format '{{.Image}}' tollarch)" tollarch:previous
   docker build -t tollarch https://github.com/caoergou/tollarch.git
   ```

2. 停止 Tollarch，把数据目录从卷里复制出来。如果已有同名的旧副本，先把它移走。

   ```sh
   docker stop tollarch
   (umask 077; docker cp tollarch:/var/lib/tollarch - > tollarch-data-backup.tar)
   ```

   把这个文件备份到宿主机之外。文件中不含封存密钥，请单独保存密钥。

3. 确认 `tollarch-run.sh` 的最后一行是 `tollarch`。即使之前回滚过，也要检查这一行。然后用新镜像启动容器。

   ```sh
   docker rm tollarch
   sh tollarch-run.sh
   ```

   运行 `docker logs tollarch`，直到出现 `tollarch listening`。如果日志报错，请[回滚](#回滚单个容器)。

4. 做上面清单的第 5 步。

## 各版本的升级步骤

升级前，请从新到旧读完当前版本之后每个版本的步骤。不需要你操作的变化见[发布说明](https://github.com/caoergou/tollarch/releases)。`1.0.0` 之前，次版本号更新也可能改变配置或行为。

### v0.1.0（尚未发布）

以下步骤适用于正在运行较早源码构建的实例。全新安装不需要执行。

**升级之前：**

- **组共用额度。** 现在会计入组内的服务账号，包括已停用的，因此有的组升级后可能立刻达到上限。打开 **成员与预算** → **分组与上限**，把每个组的 **组共用额度** 与成员和服务账号的合计花费对比。不够时调高额度，或把服务账号移到单独的组。
- **属于多个组的成员。** 某个周期如果成员还有一个未暂停的组也设了上限，已暂停的组就不再让他在这个周期暂停，按未暂停的组的上限计算。某个周期只有已暂停的组设了上限时，成员仍然暂停。要停下某个人，请暂停这个成员。未暂停的组在同一周期用多种币种设限、并且配置了汇率时，Tollarch 会换算后比较，这个周期只按其中一个组的上限计算。没有汇率时，按这些组里每种币种的最高金额计算。请在这些成员的页面核对上限。
- **搜索。** 装有搜索插件时，凡是有 `tool:web-search` 或 `*` 权限的人，升级后就能搜索。请先核对这些授权。
- **反向代理。** 请设置 [`trusted_proxies`](install.zh-CN.md)，否则请求记录和登录记录里没有调用方的真实地址。设置后，IP 白名单只写了代理地址的密钥会拒绝经过代理的调用方，请改填调用方的地址。
- **保存的地址。** Tollarch 会把每笔请求的来源 IP 保存 90 天。需要其他期限时，设置 `ip_retention_days`（Compose 里是 `TOLLARCH_IP_RETENTION_DAYS`）。
- **发送视频的客户端。** 有些带视频的请求现在会在发往供应商之前被拒绝：上传到供应商的文件 ID、私有网络里的地址或带用户名的地址、不是 base64 或解码后超过 8 MiB 的内联数据，以及 Chat Completions 里放在 system 或 assistant 消息中的视频。请把这些客户端改成在 user 消息里使用公开的网页链接或内联 base64 数据。
- **视频。** 成员会发送视频时，把 Helm Chart 的 `resources.limits.memory` 设为 `1Gi`。见[视频需要的内存](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/README.zh-CN.md#视频需要的内存)和[确定不再回退之前](#确定不再回退之前)。
- **账本较大的 PostgreSQL。** 请选空闲时段升级。首次启动会创建索引，期间模型请求要等待，旧副本上的请求也一样。记录达到数百万条时可能需要几分钟。
- **优先使用 CNY 的账号。** 阿里云（北京）、DeepSeek、MiniMax、月之暗面、阶跃星辰、腾讯、火山引擎和智谱有更多模型带上了 CNY 价格。**优先目录币种** 为 CNY 的账号会改用这个价格，不再用 USD 价格；转售商账号里的模型如果用的是这些目录条目的价格，也一样。请先在 **系统设置** 里填好 CNY 汇率。缺少汇率时，如果一次请求要核对其他币种的花费上限，价格为 CNY 的线路就不会处理它。模型没有其他线路能处理这次请求时，调用会被拒绝。所有线路都是因为缺汇率而不能处理时，返回 `503 missing_exchange_rate`；还有线路因为别的原因被拒绝时，返回的可能是那个原因。有两种情况不受影响：模型设置了 `quota_exempt: true`，不做花费检查；模型还有别的线路，价格不需要换算，这时 Tollarch 会跳过缺汇率的线路，改用那一条。
- **自建目录**（`TOLLARCH_CATALOG_URL`）。`off_peak` 改用新格式，写明高峰时段 `peak`。条目要替换内置价格时，请加上 `prices` 或 `off_peak`。

**滚动升级期间**，请尽快依次替换所有副本。等最后一个副本升级完，再暂停任务会话或接受有变化的 MCP 工具。升级前打开的 **待办** 页面要重新加载后再接受工具。另请留意[安全护栏](#安全护栏的个人信息格式)和[官方价](#带前缀的模型名的价格)的说明。

等所有副本升级完再移除个人权限。旧副本会忽略授权版本，可能误删刚更新的权限。请重新加载**成员与预算**，再次核对要移除的权限。

**升级之后：**

- **组共用额度下出现 `503 ledger_unavailable`。** 请先看网关日志，这个返回有多种原因。只有日志指出某个服务账号所属的组读不到时，才适用下面的做法，这时调高额度没有用。它来自直接改数据库的操作，控制台无法修复：请把 `principals` 表里该账号的 `groups_json` 设为它实际所属的组 ID 列表，例如 `["eng"]`。账号已删除时，恢复它的记录，或者等它有花费或仍有预留的周期结束。
- **供应商账号。** 较早的构建可能清掉计费设置。对使用套餐、合同折扣系数或优先目录币种的账号，逐个打开 **编辑供应商**，补上缺少的设置：套餐在 **结算方式** 里，另外两项在 **更多设置** 里。
- **价格。** 在 **待办** 里查看没有价格的模型，以及价格币种与花费上限不同而又缺少汇率的模型，有这类上限的成员无法调用它们。Messages 格式供应商的自定义价格要补上缓存创建价格。使用目录价格的 DeepSeek 现在按官方价计费，最高为原来的两倍，请核对相关成员的上限。**优先目录币种** 为 CNY 的火山引擎账号，调用 `deepseek-v4-1-flash-261017` 和 `deepseek-v4-1-flash-261214` 时，高峰时段每百万 Token 的价格从输入 1 元、输出 4 元、缓存命中 0.02 元改为 2 元、8 元、0.04 元，其余时段不变。有一类模型不同：供应商不在目录里（例如转售商），账号的优先目录币种为 CNY，模型只因名字以 `volcengine/` 开头才有价格，例如 `volcengine/deepseek-v4-1-flash-261214`。这类模型原来全天是 1 元、4 元、0.02 元，升级后全天是 2 元、8 元、0.04 元。供应商实际收费更低时，请设置自定义价格或合同折扣系数，见[带前缀的模型名的价格](#带前缀的模型名的价格)。你自己设置的价格保持不变。
- **已暂停的消费。** 暂停仍然有效，但暂停前的上限已无法得知。成员点 **核对上限**，分组则直接打开，保存上限后再点 **恢复消费**。只保存上限不再自动恢复。
- **已暂停的任务会话。** 缓存键不再构成会话。原来按缓存键识别的会话（例如 Codex 的）会变成新会话，对旧会话的暂停不再起作用：仍需停止时，请暂停新会话。只发送缓存键的客户端（例如较早的 OpenCode）没有会话，无法按会话暂停。要停下它，请暂停成员或服务账号。
- **登录状态。** 对升级前的登录，退出操作不会在服务端结束会话。滚动升级期间仍在运行较早构建的副本也结束不了新会话，所以升级期间退出过的人同样受影响。要立即结束这些会话，请在所有副本替换完之后，在成员页面点 **全部退出登录**。成员也可以自己在 **账号** 里点 **退出其他登录**。
- **Codex、Pi、Gemini CLI 和 `dsh`。** 请成员运行 `tollarch update`，再重新执行原来的 `tollarch setup` 命令。旧设置无法使用。以前用 `--model` 选过模型的成员要再写一次：不带选项时，setup 现在使用推荐的模型。此后 `tollarch reset` 可能要求加 `--force`，请先确认首次设置之后有没有手动改过这些文件。Codex 需 0.118 或更高版本，`dsh` 需 0.3.0 或更高版本。

**调用管理 API 的脚本**需要相应修改：

| 调用 | 改动 |
| --- | --- |
| `DELETE /admin/api/grants/{user}/{permission}` | 从 `GET /admin/api/entitlements` 读取授权版本并传入 `?revision=<revision>`，或用 `?request=<id>` 撤销一次审批。两者都不传会返回 `400`。若返回 `409`，请重新读取并核对新授权，再决定是否移除。 |
| `PUT /admin/api/connections/{id}` | 没有发送的计费设置会保留。要恢复默认值，请发送 `"billing_mode": "paygo"`、`"cost_factor_bps": 10000` 或 `"preferred_currency": ""`。 |
| `POST /admin/api/connections/{id}/publish` | 从 `GET /admin/api/connections` 读取供应商账号的 `revision`，并在 JSON 请求体中传入。省略该字段或传入 `null` 会返回 `400`。若返回 `409`，请重新读取账号并核对变更，再决定是否发布。 |
| `PUT /admin/api/limits/…` | 设置大于零的金额不再恢复已暂停的消费，还要用 `PUT` 向 `/admin/api/limits/members/{user}/pause` 或 `/admin/api/limits/groups/{group}/pause` 发送 `{"revision":…,"paused":false}`。 |
| `PUT /admin/api/groups/{group}/members` | ID 前后带空白时返回 `400`，不做任何修改。以前会自动去掉空白。 |
| `PUT /admin/api/channels/{id}` | 带新的 `base_url` 时，账号从按量计费开始，不再带原来的套餐、合同折扣系数和优先币种。新地址也有套餐或合同价时，请重新设置。用这个调用把共享账号的一条线路拆成单独账号时，请核对新账号。 |
| `PUT /admin/api/guardrails` | `"enable_secrets": false` 与 `off` 以外的 `action` 一起发送时返回 `400`。请在 `off_kinds` 中列出要关闭的类型。以前这样保存的策略继续有效，也可以再次保存。 |
| `POST /admin/api/models/rename` | 有固定模型名指向该模型时，要在 `fixed_names` 里发送它们，保持不变时也一样。不发送按空列表处理，与实际不符时返回 `409` 和当前的名称。读取固定模型名需要用账号登录，不能用密钥。 |
| `POST /admin/api/drift/{server}/{tool}` | 必须发送 `GET /admin/api/drift` 返回的 `pending`。有另一个版本在等待时返回 `409`。读不到变更时，`GET /admin/api/drift` 返回 `503 ledger_unavailable`，不再是空列表。 |
| `GET /admin/api/channels` | `account_results` 已移除。请读取 `health_verdict`，里面有每个供应商的状态和数字。 |
| `GET /admin/api/audit` 及其 CSV | 要包含管理员测试，请加 `origin=all`。CSV 第一列由 `time` 改名为 `time_utc`。`from` 或 `to` 既不是日期也不是 RFC 3339 时间时返回 `400`。在 `kind=config` 的 JSON 里，新的 `billing_group.update` 事件的 `target_kind` 是 `person` 或 `service_account`，新的 `oidc.sign_in` 事件是 `person`；以前的事件仍是 `principal`。 |
| `GET /admin/api/usage` | `by_user` 的 `cost` 和 `pending_cost_rows` 不含管理员测试。要得到原来的合计，请把 `test_cost` 加到 `cost` 上。 |
| `GET /admin/api/usage`、`GET /admin/api/usage/billing` 和 `GET /admin/api/usage/export.csv` | 计费分组的查询参数和返回字段由 `team_id` 改为 `billing_group_id`，CSV 列由 `x_tollarch_team_id` 改为 `x_tollarch_billing_group_id`。继续传 `team_id` 会返回 `400`；旧的返回字段 `team_id` 和 CSV 列 `x_tollarch_team_id` 不再存在，也不保留别名。升级前请更新读取这些字段的脚本；首次启动会同时重命名 SQLite 和 PostgreSQL 中保存该值的列。 |

## 安全护栏的个人信息格式

在新增国际电话号码（`INTL_PHONE`）、北美电话号码（`US_PHONE`）、美国社会安全号（`US_SSN`）与国际银行账号 IBAN（`IBAN`）之前保存的护栏策略，升级后仍只检查原来开启的格式。原本已开启个人信息检查（`enable_pii: true`）时，这四类会在运行新版本的各副本读取时视为关闭（不触发写库），**系统设置** → **安全护栏** 会把对应分组显示为 **部分开启**。首次保存会把这四类写入 `off_kinds` 并推进策略代际，因此保存其他修改时它们仍保持关闭。通过 API 关闭再开启 `enable_pii`、且不发送 `off_kinds` 时，也保持关闭。在页面上关闭某个分组并保存后再打开，会检查该组的全部格式。升级前已关闭个人信息检查（`enable_pii: false`）的策略，以及全新安装（个人信息检查默认关闭），在之后开启个人信息时会一并启用全部内置格式。

**开启新格式的方法**：打开 **系统设置** → **安全护栏**，对每个标有 **部分开启** 的分组点一次开关，然后保存。已关闭的分组点开后，也会检查组内全部格式。也可以调用 `PUT /admin/api/guardrails`，在 `off_kinds` 中去掉这几类格式。

**滚动升级期间**，请等所有副本都运行新版本后再修改安全护栏设置。旧版本没有 `kinds_version` 字段，也不认识新增的格式：一旦由旧版本保存策略，它会丢掉 `kinds_version`（导致新版本副本把策略重新当成第 1 代并再次关闭这四类新格式），同时还会从 `off_kinds` 中丢弃 `IBAN` 等不认识的类别。

**回滚之前**，或在旧版本构建保存过安全护栏策略之后，切回新版本时请打开 **系统设置** → **安全护栏**，逐一核对个人信息开关并重新开启新增格式。

## 带前缀的模型名的价格

旧版本会把模型名中 `/` 前面的部分当成价目表。供应商不在目录里时，`google/gemini-2.5-pro` 会直接使用 Google 的价格，没有人选过它。从这个版本起，这类模型要由你选定价格，见[转售商的模型选用官方价](limits-and-billing.zh-CN.md#转售商的模型选用官方价)。

**已经这样取得价格的模型会保留原价。** 首次启动时，Tollarch 为它们选定目录里的同一个条目。除非这个版本的目录更新了该条目的价格，否则金额不变。来源显示为**Google 官方价**；如果名字指向转售商的价目表，则显示为该供应商的**目录价**。操作审计里每个供应商账号有一条记录。这一步只做一次，多个副本同时启动也一样。

- 设置了目录地址（`TOLLARCH_CATALOG_URL`）时，要等目录读取成功后才执行，在那之前这些模型沿用旧规则。设为 `off` 时，首次启动就按内置目录执行。
- 目录里没有的名字，升级前没有价格，升级后也没有。目录以后收录了这个名字，也不会自动计价，需要你来选。
- 有自定义价格的模型，以及套餐账号的模型，不受影响。以后移除自定义价格时，模型变为未计价，直到你选定价格。
- **低谷时段的请求可能变贵。** 部分模型（例如 `deepseek/deepseek-v4-pro`）原来在低谷时段按厂商的低价计算，选定的价格始终按高峰价计算。供应商确实收费更低时，请设置自定义价格或合同折扣系数。

**滚动升级期间**，请等所有副本都升级后再为模型选官方价或为账号启用 **按厂商官方价收费**。旧版本不认识这个选择：只要账号还有其他价格来源——例如账号默认价、供应商模型列表，或该供应商自身的目录价（如 OpenRouter）——旧版本就会回退到那个价格，可能把费用算低，让支出限额放行更多请求；没有任何其他价格来源时，模型在旧版本里是未计价，有支出限额的成员在那里无法调用。

**回滚之前**，请为每个使用官方价的模型设置自定义价格，包括账号自动匹配的模型，然后关闭账号的 **按厂商官方价收费**；否则旧版本会改用账号上的其他价格，或让模型变为未计价。已经记录的费用不变，限额照常计入。旧版本的 `migrate-to-postgres` 会拒绝这个版本打开过的 SQLite 数据库，请使用这个版本的命令。

## 确定不再回退之前

数据库里有旧版本不认识的值时，旧版本可能拒绝启动。当前版本会跳过这类值，在日志里写一行说明，并把它留在数据库里给更新的版本用。支持视频输入之前的版本仍会拒绝启动。只要还可能回退到那样的版本：

- 不要对模型运行**视频输入**测试；
- 不要为供应商开启**视频**，无论在模型页面、通过 API，还是粘贴配置；
- 不要添加支持视频的模型：新模型接受哪些输入类型，取自供应商的模型列表或模型目录。

如果已经做了其中一项，旧版本会报 `invalid feature probe history in database` 或 `input_modalities must contain text, optionally with image` 并退出。撤销方法：

1. 停止 Tollarch，并复制一份数据库。
2. 用 `sqlite3` 打开实际使用的 SQLite 文件，或用 `psql` 连接原数据库，再执行这两条语句：

   ```sql
   UPDATE deployments SET input_modalities_json = REPLACE(REPLACE(input_modalities_json, ',"video"', ''), '"video",', '') WHERE input_modalities_json LIKE '%"video"%';
   DELETE FROM channel_feature_probes WHERE probes_json LIKE '%"feature":"video"%';
   ```

3. 启动旧版本。

第一条语句关闭所有模型的视频输入。第二条删除做过视频测试的那些模型的全部能力测试结果，需要时重新测试即可。请求记录、费用、额度和密钥都不受影响。

## 手动离线备份与安全回滚步骤

如需在 schema 或版本变更后回退到先前版本（或从离线备份恢复），使用 Compose 和 SQLite 时按以下步骤操作。使用 PostgreSQL 时请恢复升级前配套的数据库备份与配置，跳过 SQLite 文件替换步骤。使用 `docker run` 和默认的 SQLite 数据库时，请按[回滚单个容器](#回滚单个容器)操作。

1. 正常停止 Tollarch，确保没有其他进程打开该数据卷：

   ```sh
   docker compose stop tollarch
   ```

2. 从停机前记录的配置中确认实际使用的 SQLite 文件路径。将它和同名的 `-wal`、`-shm`、`-journal` 旁路文件（如有）另存一份。例如，`portico.db` 对应的是 `portico.db-wal`、`portico.db-shm` 和 `portico.db-journal`。
3. 将核验过的快照或离线备份复制到原数据库所在目录，文件名在原名后加 `.restore`。保留原属主，权限设为 `0600`。移走对应的旁路文件，再将暂存文件原子重命名到原路径。将 `portico.db.restore` 恢复为 `portico.db`，或将 `tollarch.db.restore` 恢复为 `tollarch.db`。不要另建一个不同名的数据库。
4. 回到 Portico 时，配套恢复原 Compose 项目、服务名、镜像、设置、挂载和封存密钥，用原启动命令启动旧服务。若在 Tollarch 版本之间回退，将 `.env` 中的 `TOLLARCH_IMAGE` 改为保留的旧镜像，沿用原封存密钥，按以下命令启动：

   ```sh
   docker compose up -d --pull never tollarch
   ```

5. 验证已有个人密钥可正常调用、历史用量记录完整可见，且已保存的供应商账号仍能通过测试探测。

### 回滚单个容器

以下步骤只适用于默认的 SQLite 数据库，会回到[升级单个容器](#升级单个容器)时保留的镜像和数据副本。请先阅读上文以**回滚之前**开头的说明，以及[确定不再回退之前](#确定不再回退之前)。

1. 在 `tollarch-run.sh` 里，把最后一行的 `tollarch` 改成 `tollarch:previous`。然后替换容器并查看日志：

   ```sh
   docker stop tollarch
   docker rm tollarch
   sh tollarch-run.sh
   docker logs tollarch
   ```

   重复最后一条命令，直到日志出现 `tollarch listening` 或报错。出现 `tollarch listening` 时，所有数据都还在，直接做第 4 步。如果日志报错，例如数据版本 `is newer than supported version`，说明旧镜像读不了升级后的数据库，请继续第 2 步。

2. 停止 Tollarch，把副本恢复到一个新卷里。现在的卷保持原样。如果以前回滚时已经建过 `tollarch-data-restored`，请换一个新名字。

   ```sh
   docker stop tollarch
   docker create --name tollarch-restore -v tollarch-data-restored:/var/lib/tollarch tollarch:previous
   docker cp - tollarch-restore:/var/lib < tollarch-data-backup.tar
   docker rm -v tollarch-restore
   ```

   副本只包含截至升级时的数据。升级后的请求、花费和修改只保存在旧卷里。

3. 在 `tollarch-run.sh` 里，把 `tollarch-data` 改成 `tollarch-data-restored`，再运行第 1 步的命令。
4. 执行上文「手动离线备份与安全回滚步骤」中的第 5 步。

---

[← 排查一笔请求](inspect-request.zh-CN.md) · [English](upgrade-and-backup.md)

**参考**：[接口参考](../api.md) · [自托管指南](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/README.zh-CN.md) · [不变量清单](../invariants.md)
