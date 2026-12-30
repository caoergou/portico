日常管理 · [English](multi-replica.md)

# PostgreSQL 多副本部署与验收

> 本文对应当前源码。“已验证的边界”一节除特别说明外均由仓库验收套件断言；其他章节描述代码与 Chart 的现状。

Tollarch 默认在 SQLite 上运行单个副本。需要运行多个网关副本时，让所有副本连接同一个 PostgreSQL 数据库。本页记录多副本验收环境、测试断言的各项边界，以及使用 Helm 部署三个副本的方法。

## 验收套件配置

仓库提供了一套三副本共连同一个 PostgreSQL 数据库的验收套件：

- **脚本：** [`scripts/multi-replica-acceptance.sh`](https://github.com/caoergou/tollarch/blob/main/scripts/multi-replica-acceptance.sh)
- **测试文件：** [`internal/gateway/multi_replica_postgres_test.go`](https://github.com/caoergou/tollarch/blob/main/internal/gateway/multi_replica_postgres_test.go) 与 [`internal/gateway/multi_replica_crash_postgres_test.go`](https://github.com/caoergou/tollarch/blob/main/internal/gateway/multi_replica_crash_postgres_test.go)
- **副本数：** `TestPostgresReplicaAcceptance` 启动 3 个共连同一数据库的网关实例（运行在同一个 Go 测试进程内）；`TestPostgresReplicaCrashAcceptance` 另起一个独立的操作系统子进程，在流式响应途中用 `SIGKILL` 终止并启动替代进程，同时保留一个同库副本观察结果。套件不在 Kubernetes 集群中部署。
- **PostgreSQL 版本：** `postgres:16-alpine`（PostgreSQL 16）。脚本在运行 Go 测试前会通过 `SHOW server_version` 打印精确版本号。
- **负载均衡方式：** 测试内置的 HTTP 反向代理（`httputil.NewSingleHostReverseProxy`）按严格轮询（round-robin）把请求分发到 3 个副本，并在响应头写入 `X-Acceptance-Replica`。
  - **这能说明什么：** 权限、安全护栏与花费上限的一致性不依赖负载均衡器的会话粘性，任意副本都能处理下一条请求。
  - **这不能说明什么：** 套件不测试 TLS 终结、反向代理对 SSE 流式响应的缓冲、健康检查摘除延迟、Pod 停机期间的连接排空或网络分区。
- **模拟供应商：** 本地 `httptest.Server` 模拟 OpenAI Chat Completions（token 计数测试同时模拟 Anthropic Messages 与 Google Gemini 计数接口），统计供应商收到的请求次数，并返回固定用量、模拟的 `cached_tokens` 或半截 SSE 流。测试不调用真实供应商，也不使用 API 密钥。

### 运行验收

CI 会在 `.github/workflows/ci.yml`（`multi-replica` 任务）中自动运行此脚本。在本地运行时，宿主机需要安装 Docker 和 Go：

```sh
bash scripts/multi-replica-acceptance.sh
```

脚本会在 `127.0.0.1` 的随机端口启动一个一次性 `postgres:16-alpine` 容器，然后执行：

```sh
go test -count=1 -timeout=2m -v ./internal/gateway \
  -run '^TestPostgres(Replica((Crash)?Acceptance|Guardrail.*|CountTokensOffKindsTightening)|AdminProbesConfirmStoredPolicy)$'
```

- **耗时：** 脚本最多轮询 `pg_isready` 60 次（每次间隔 0.25 秒），随后查询 PostgreSQL 版本号，查询失败则脚本到此退出。在共享机器上随后最多等待 20 分钟排队轮次。测试本身 2 分钟超时，包含编译在内的整条命令 10 分钟超时。
- **清理情况：** 脚本通过 `EXIT` trap 删除临时 PostgreSQL 容器及其匿名卷（`docker rm -f -v`）；崩溃测试把子进程临时目录建在 Go 的 `t.TempDir()` 下。在 Linux 上，`Ctrl-C` 只有在整条 `go test` 命令结束后才会生效，脚本随后删除容器。

## 已验证的边界

除非特别说明，下列每一项边界均由验收套件直接断言。

### 权限变更

在一个副本完成一次模型授权收回、服务账号停用或个人密钥吊销后，**所有副本都在下一条请求拒绝该调用方**，供应商调用次数为 0（收回授权返回 `403`，停用服务账号与吊销密钥返回 `401`）。测试在写入后立即依次请求 3 个副本，并断言全部 3 次拒绝在 2 秒内完成。

**依据：** 在 PostgreSQL 上，每条请求直接从数据库读取密钥、服务账号状态与模型授权，不等待 1.5 秒的配置轮询。

### 安全护栏变更与读取失败

收紧安全护栏策略（或在 token 计数中重新开启某类密钥检测）后，**所有副本都在下一条请求生效**（并在 token 计数的每次重试前重新确认），命中规则的请求返回 `400`（密钥拦截返回 `400 secret_detected`），供应商调用次数为 0。

**依据：** 在 PostgreSQL 上，每次受护栏约束的模型尝试、原生 token 计数（`/v1/messages/count_tokens` 与 Gemini `:countTokens`）、本地 token 估算以及管理员测试，都会先向 PostgreSQL 确认已保存的安全护栏策略。同时等待的请求共用一次读取，任何请求都不会拿到在它提出之前就已开始的读取结果。每条请求最多等 **1 秒**，包含等待数据库连接和等待正在进行的读取：

- 若读取失败或 1 秒用完、已保存的策略损坏、该副本曾读过的策略消失，或连续 3 次读取与策略激活重叠，副本以 `503 guardrail_policy_unavailable` 拒绝请求，不向供应商发请求。若 PostgreSQL 完全不可达，密钥检查会先失败并返回 `503 ledger_unavailable`（由仓库里另一个测试 `TestPostgresAwayDoesNotEndKeysOrSessions` 覆盖，不在本套件内）。数据库里没有已保存的策略、且该副本此前也没读到过时，使用默认策略（依据代码，本套件未断言）。
- 单个副本读取策略失败（`503`）时，其他健康副本仍正常服务（`200`）。
- 客户端在读取策略期间主动断开连接，不会记为策略失败，也不会触发告警。这次读取会为其他请求继续进行，只有它自己的结果才会记为失败或触发告警。
- 在并发变更测试中（模拟单次策略读取耗时 50 ms，保存策略后连续发起两轮各 40 个并发请求），80 条请求全部成功，0 次 `503`，无告警；随后收紧为 `block`，20 条命中请求全部返回 `400 secret_detected`，供应商调用次数为 0。

- 在负载测试中（`TestPostgresReplicaGuardrailReadsUnderLoad`，2 个副本各 16 个并发调用方，同时在其中一个副本上接连保存修改），没有调用方拿到比它提出之前最后一次已保存修改更旧的策略，数据库读取次数少于尝试次数。无人修改策略时，没有尝试因修改重叠而被拒绝。
- 在慢读取测试中（`TestPostgresReplicaGuardrailAlertOfSlowReads`），每次读取策略耗时 0.6 秒，同时另一个进程也在拒绝请求。只要副本自己的请求还在超时，它就会显示安全护栏告警；自己的拒绝结束后，告警会指出另一个进程。

策略正在同一时刻被修改时，请求可能在 3 次读取都与同一副本上的修改重叠后，以 `503 guardrail_policy_unavailable` 被拒绝。负载测试会记录这种情况出现的次数，但不设上限。这类拒绝带 `X-Should-Retry: true`，遵循该响应头的客户端会重新发送请求，除非同一请求更早的供应商尝试排除了重试。

数据库变慢或过载时也可能返回 `503 guardrail_policy_unavailable`。此改动之前的构建会继续用内存里上次读到的有效策略检查请求，而那份策略可能已经过时。详见[升级与备份](upgrade-and-backup.zh-CN.md#postgresql)与[接口参考](../api.md#8-safety-guardrails)。

### 并发场景下的花费上限

当余额只够 1 条请求、12 条并发请求按轮询分散到 3 个副本时，**只有 1 条请求放行并结算**（`200`，供应商收到 1 次调用，账本写入 1 条已结算记录，剩余预留为 0），其余 **11 条被拒绝**（`402 budget_exhausted`）。在途预留金额与最终结算金额与同库单副本运行结果完全一致。

### 流式请求中途重启副本

在客户端收到首个 SSE 分片后，用 `SIGKILL` 杀掉处理请求的副本，账本留下 **1 条记录**：状态为 `pending`、费用未知（`microdollars: NULL`、`cost_pending: true`），同时 `quota_reservations` 保留一条 **24 小时**的预留记录。

- 立即启动替代副本时，这条预留继续生效，其他副本会据此限制花费（余额不足时返回 `402 budget_exhausted`）。
- 超过 24 小时预留期且有副本启动后（测试通过把 `created_at` 回拨超过 24 小时、把 `expires_at` 设为已过期来触发真实启动路径），启动恢复会把同一条记录更新为 `status: unknown`、`error_code: settlement_interrupted`。费用保持未知，其他副本恢复可花额度（`200`），供应商全程只收到 **1** 次流式请求。

### 按进程维护的提示词缓存亲和

提示词缓存粘性亲和状态保存在各副本进程内存中（`internal/affinity`）。验收套件在一个模型名下配置 2 条模拟线路，运行 12 个会话 × 6 轮（共 72 条请求）：

- **1 个副本：** 进程内亲和复用为 **60 / 72（83.3%）**，提示词缓存命中为 **60 / 72（83.3%）**（12 次冷启动未命中）。
- **3 个副本（轮询）：** 进程内亲和复用降至 **36 / 72（50.0%，每个副本 12 / 24）**，因为每个进程只记得自己处理过的会话。两条线路均有命中与未命中，返回的 `cached_tokens` 与模拟线路统计一致，冷未命中不少于 12 次（3 副本下的具体缓存命中数由测试打印在日志中，未固定为单一阈值）。

**没有任何正确性结论依赖缓存亲和。** 权限检查、安全护栏、花费上限与账本记账都不依赖它。

## 本次验收未覆盖的限制

- **每 1.5 秒轮询。** `RevisionPoller` 同步供应商线路、固定模型名、会话暂停状态和成员可见性。轮询失败时沿用上次配置。新名称可能要等下一次轮询成功才出现。
- **已有固定模型名。** 使用 PostgreSQL 时，请求还会核对缓存的绑定版本。版本不符，先刷新再选线路。发出前绑定若再次变化，请求会停止。只在 Tollarch 提示可重试时重试。
- **安全护栏读取需要足够快的数据库。** 一条请求可能在它的 1 秒内连续等两次策略读取。数据库单次读取策略超过半秒时，请求可能被拒绝；同一副本正在保存策略修改时，超过三分之一秒就可能被拒绝，因为与修改重叠的读取会再读一次。运行高并发多副本负载前请确认 PostgreSQL 延迟与连接容量。
- **两个副本同时被阻断时的安全护栏告警。** 它们不会在 `other_process` 中互相上报，因为请求记录里没有写明是哪个进程拒绝的。因读取太慢而至少每三秒拒绝一条请求的副本也是如此，但它仍会显示自己的告警。
- **不在范围内：** 跨地域部署、PostgreSQL 自身的自动故障切换、跨副本共享缓存亲和，以及真实 Kubernetes 集群的长期压测。

完整限制清单见[已知限制](../known-limitations.zh-CN.md#部署与备份)。

## 用 Helm 部署三个副本

Chart 默认是 SQLite 单副本（`values.yaml`）。部署三个共连同一个 PostgreSQL 数据库的副本时，先创建发布命名空间，并确保 PostgreSQL Secret（`database.existingSecret`）和站点 Secret（`existingSecret`）都在同一个命名空间内，然后传入 [`deploy/helm/tollarch/values-postgres-replicas.yaml`](https://github.com/caoergou/tollarch/blob/main/deploy/helm/tollarch/values-postgres-replicas.yaml) 以及站点配置文件（包含 `publicURL`、`existingSecret`、`image.tag` 和 `ingress` 或 `httpRoute`）：

```sh
kubectl create namespace tollarch --dry-run=client -o yaml | kubectl apply -f -
kubectl -n tollarch create secret generic tollarch-postgres \
  --from-literal=TOLLARCH_DATABASE_URL="postgres://tollarch:<password>@db.internal:5432/tollarch?sslmode=require"

helm upgrade --install tollarch deploy/helm/tollarch \
  -n tollarch --create-namespace \
  -f deploy/helm/tollarch/values-postgres-replicas.yaml \
  -f values-site.yaml
```

`values-postgres-replicas.yaml` 仅将副本数和共享数据库设为与验收套件一致，下面的 Kubernetes 配置只通过渲染 Chart 检查：

- `replicaCount: 3`，滚动更新策略 `RollingUpdate`
- `database.type: postgresql`，通过 `database.existingSecret: tollarch-postgres` 注入 `TOLLARCH_DATABASE_URL`
- `persistence.enabled: false`（不创建也不挂载 SQLite 的 `PersistentVolumeClaim`）
- `podDisruptionBudget`：`enabled: true`，`maxUnavailable: 1`
- `extraEnv.TOLLARCH_OPERATOR_SOCKET: /keys/operator.sock`，供 `tollarch-server keys` 与 `tollarch-server requests` 使用
- `templates/deployment.yaml` 内置就绪探针 `GET /readyz`（每 5 秒）与存活探针 `GET /healthz`（每 15 秒）

在 Kubernetes 1.30+ 上，`values-postgres-replicas.yaml` 也保留了注释掉的 `lifecycle.preStop.sleep.seconds: 10` 可选项，用于在停机前让负载均衡停止发送新请求。之后默认 `all` 角色下的网关最多等待 `drainTimeoutSeconds`（默认 15 秒）让在途请求结束，并取消其余请求。

不要把这份配置文件与 `database.type=sqlite` 或单写者数据卷混用：SQLite 最多支持 1 个网关副本，Chart 在 SQLite 模式下会拒绝 `replicaCount > 1` 和 `autoscaling.enabled=true`。详见 [Helm Chart 说明](https://github.com/caoergou/tollarch/blob/main/deploy/helm/tollarch/README.md)。

---

[← 升级与备份](upgrade-and-backup.zh-CN.md) · [English](multi-replica.md)

**参考：** [已知限制](../known-limitations.zh-CN.md) · [接口参考](../api.md) · [Helm Chart](https://github.com/caoergou/tollarch/blob/main/deploy/helm/tollarch/README.md)
