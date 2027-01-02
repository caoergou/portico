# 路线图

[English](roadmap.md)

Tollarch 帮一个组织管理模型访问：谁能调用，能花多少，发生了什么。优先做两类事：减少管理员要反复处理的工作，缩短一个人从安装到发出第一条请求的时间。

## 当前源码可体验

用模拟供应商[运行本地演示](https://github.com/caoergou/tollarch/blob/main/README.zh-CN.md#体验-tollarch)，或[新建自托管实例](guide/install.zh-CN.md)。从两个角色查看同一次调用。试用个人密钥、有负责人的服务账号、组共用额度、任务会话、按计费分组对账、费用 CSV 和固定模型名。接入真实用户前，请先了解[当前限制](known-limitations.zh-CN.md)。

- 在待办中[核对供应商变更](guide/connect-provider.zh-CN.md#供应商调整模型或价格时)，收到调价或停用提醒后先看谁用过该模型。
- [保留固定模型名，更换模型](guide/connect-provider.zh-CN.md#保留固定模型名更换模型)。确认前核对客户端需求、权限和备选顺序。
- 按模型或标注的步骤[比较同一调用方的两次运行](guide/inspect-request.zh-CN.md#任务-id-从哪来如何比较两次费用)。

**首次公开发布目标为 v0.1.0，目前没有日期。** 可试用 [v0.1.0-rc.1 Docker 命令](guide/install.zh-CN.md)。代码合并或议题关闭后，仍需核对安装的版本是否包含这项能力。

## 首次公开发布前要通过的验收

发布前须通过全部 **8 项**。展开一项查看操作和验收标准。

<details markdown="1">
<summary markdown="block">

### 从空白主机发出第一条请求

</summary>

- **首次使用者独立完成**，目标是 **5 分钟内**从选择本机安装方式到收到真实回复并核对费用。起点为已装 Docker、备好供应商密钥的空白主机。计入首次下载镜像和备份密钥的时间，记录用时和求助步骤。模拟调用不计入验收。
- 装有 Docker 的空白主机 → 接入**真实供应商** → 发请求。
- 运行 `tollarch setup` → 从客户端再发一次 → 在**我的用量**核对两笔费用。
- 六个一键配置客户端逐一走完配置和请求流程。

</details>

<details markdown="1">
<summary markdown="block">

### 给同事和服务账号开通

</summary>

- 同事和服务账号各调用一次，共用**同一组额度**。
- 找到服务账号的负责人，移交管理权。
- 分别停用，互不影响。没有适用额度的服务账号应有醒目提示。

</details>

<details markdown="1">
<summary markdown="block">

### 核对计费组账单

</summary>

- 更改调用方的主计费组，只影响**之后的请求**。
- 核对同一时段的控制台和**账单 CSV**。每笔费用按请求时的归属只算一次。

</details>

<details markdown="1">
<summary markdown="block">

### 核对搜索费用

</summary>

- **网关托管搜索** → 在控制台授权给组。关闭实验开关后仍能调用，出站前已预留费用。
- **供应商托管搜索** → 验证费用按供应商上报的用量计算，至少覆盖最常用的两种 API 格式。已知费用须与账本和 CSV 一致。
- 未知工具费须标明**未计价**，并提示该请求的**费用未算全**。
- 在演示中找到使用搜索的服务账号任务。

</details>

<details markdown="1">
<summary markdown="block">

### 试用共享演示

</summary>

- **其他访客能看到修改，只用虚构数据。**
- **成员** → 创建密钥 → 调用模拟供应商。
- **管理员** → 按请求 ID 找到记录 → 修改成员额度。
- 核对下一次调用按新额度执行。自动重置后，核对原额度已还原。

</details>

<details markdown="1">
<summary markdown="block">

### 说明订阅分发风险

</summary>

- 开通前说明**谁能使用**、适用条款和封号风险。
- 指出**可能收费的备用线路**，演示如何撤销权限。

</details>

<details markdown="1">
<summary markdown="block">

### 核对发布页面

</summary>

- 用演示逐条验证 **README** 和首页首屏的说法。
- 按[产品范围里的四条规则](https://github.com/caoergou/tollarch/blob/main/PRODUCT.md#how-we-describe-tollarch)核查对比内容。

</details>

<details markdown="1">
<summary markdown="block">

### 核对发布镜像标签

</summary>

- 发布 **v0.1.0** 前，确认带同名标签的旧镜像包已删除。提交号不匹配会中止发布。

</details>

**已通过的检查**

- 共用的提示词缓存键不再被当作会话标记。没有任何标记的请求仍可能按时间窗显示为估算分组，估算分组不能暂停。
- 3 个副本共连同一个 PostgreSQL 16 数据库已通过验收，覆盖权限与安全护栏在下一条请求生效、安全护栏读取失败即拒绝、并发花费上限一致与流式中断恢复，并提供用于 PostgreSQL 三副本的 Helm 配置文件（[PostgreSQL 多副本部署](guide/multi-replica.zh-CN.md)）。
- 各副本每 1.5 秒轮询供应商线路、固定模型名、会话暂停状态和成员可见性。使用 PostgreSQL 时，若固定模型名已缓存，请求在选择线路前还会核对绑定版本。新增名称可能要到下次轮询成功后才出现。按进程维护的缓存亲和、跨地域部署和 PostgreSQL 故障切换仍见[已知限制](known-limitations.zh-CN.md)。

## 发布之后按节拍做的事

首次发布后，每隔几周完成其中一件。

1. **更多客户端一条命令配好。** Cursor、Cline、Roo Code 等现在只提供可复制的配置。
2. **新模型发布当天可用。** 模型目录和供应商预设跟上供应商的发布。
3. **国内供应商与 Coding 套餐。** 补齐预设和价格。按同一汇率核对阿里云百炼一天的 DeepSeek 账单，覆盖高峰和闲时，目标误差不超过 2%。
4. **从其他网关迁入。** 导入已有的供应商、成员和密钥配置。
5. **贡献一份供应商预设。** 写一份清单就能提交，说明见[贡献指南](https://github.com/caoergou/tollarch/blob/main/CONTRIBUTING.md)。

## 下一个版本

- **远程工具服务与生图。** 现在由默认关闭的 `TOLLARCH_EXPERIMENTAL_CAPABILITY_HUB` 控制。
- **只看本计费分组的角色。** 让对预算负责的人不必成为网关管理员也能查看本计费分组的花费。

## 不做的事

Tollarch 不运行、不调度、也不观察 Agent。沙盒、本地工具、循环检测，以及需要每个人自己登录的工具服务，由运行 Agent 的那一层负责。聊天界面、充值、收款和额度转售也不在范围内。

## 何时调整顺序

如果一位首次使用者发出第一条请求仍需协助，优先简化这一步。如果团队还不能核对真实账单，优先解决归属问题，再做节省建议。目录同步和实验性工具能力，等多个团队反复遇到明确的需求再加大投入。

欢迎[描述使用场景](https://github.com/caoergou/tollarch/issues/new?template=use-case.yml)，说明角色、反复执行的任务、卡住的步骤和预期结果。请勿提供密钥和对话内容。
