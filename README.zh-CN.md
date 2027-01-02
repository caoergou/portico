# <img src="web/public/tollarch.svg" width="32" height="32" alt=""> Tollarch

**团队共用的自托管 AI 网关。** 供应商密钥留在网关，成员和服务账号各用自己的密钥。按组开放模型、控制预算，用请求 ID 核对费用。

**[在线体验](https://tollarch-demo.onrender.com)** · [控制台预览](https://tollarch.itseric.dev/zh/#why-tollarch) · [官网](https://tollarch.itseric.dev/zh/) · [文档](#文档) · [English](README.md)

演示免注册。所有访客共享数据，定期重置，请勿输入真实密钥或个人信息。首次打开可能需要一分钟。

## 一行命令在本机启动

[候选版 v0.1.0-rc.1](https://github.com/caoergou/tollarch/releases/tag/v0.1.0-rc.1) 适用于全新安装。在装有 Docker Engine 28+ 的电脑上打开终端，避免共享屏幕（Windows 用 cmd 或 PowerShell 7+）。已有 Tollarch 容器、数据卷或需要公司单点登录时，请先看[安装指南](docs/guide/install.zh-CN.md)。

```sh
docker run -d --name tollarch --restart unless-stopped -p 127.0.0.1:8080:8080 -v tollarch-data:/var/lib/tollarch -v tollarch-keys:/keys ghcr.io/caoergou/tollarch:v0.1.0-rc.1 && docker exec tollarch tollarch-server setup-token
```

Docker 会自动拉取镜像并创建两个持久卷。只允许本机访问。最后一行是初始化口令，请勿分享。以后用 `docker stop tollarch` 停止，`docker start tollarch` 再启动。

## 发出第一次真实请求

1. **创建管理员并备份密钥。** 打开[初始化页面](http://localhost:8080/setup)，输入终端里的口令。下载仅提供一次的凭证封存密钥备份，安全保存在另一台设备上。
2. **接入一个供应商。** 在「供应商 → 添加供应商 → API 接入」填入 API Key，核对目标地址，点「读取模型」自动获取列表。不支持时可手填模型 ID。选一个模型，核对价格和授权范围，再点「保存并测试」。测试和调用都可能收费。
3. **发出第一条请求。** 在「模型与额度」打开模型，点「试用模型 → 发送」。收到回复后，去「我的用量」核对请求 ID 和费用。供应商测试不算个人请求，费用未知也不等于免费。

[接入供应商的详细步骤](docs/guide/connect-provider.zh-CN.md#手动录入与模型授权) · [排查启动问题和高级安装](docs/guide/install.zh-CN.md)

<details>
<summary>在 Claude Code、Codex CLI 等客户端使用</summary>

1. 在「客户端接入」里选择已安装的 Claude Code、Codex CLI 等客户端，再选「命令行工具」。
   - **第一台电脑**。复制并运行「安装命令」。打开终端给出的一次性链接，核对电脑和验证码。只有本人发起的登录才点「允许登录」。回到终端，看到要配置的客户端时输入 `y`。
   - **本机已登录**。复制并运行「配置命令」。要在另一台电脑上安装或手动配置，请看[客户端接入指南](docs/guide/member-setup.zh-CN.md#命令行工具)。
2. 按「验证接入」的提示从客户端发一条短消息。回到「我的用量」，按时间和模型核对新增请求的费用。一条消息可能产生多次请求。

</details>

邀请同事远程访问前，先配好 HTTPS。同事用个人密钥。定时任务或 Agent 用单独的[服务账号](docs/guide/member-setup.zh-CN.md)，并指定负责人。

[通过网关搜索](docs/guide/member-setup.zh-CN.md#通过网关搜索)需要先配置搜索供应商，再给分组授权。花费上限生效时，Tollarch 会拦截它能识别的供应商内置搜索。

## 能做什么

截图来自演示环境，人员是虚构的，供应商是模拟的。

<details>
<summary>谁可以用哪些模型？</summary>

按分组开放模型。停掉一个人的密钥，不影响其他人。

![分组列表：每个分组能用的模型、每人上限和全组共用额度](docs/media/console-groups-zh.png)

</details>

<details>
<summary>下一笔请求会超出预算吗？</summary>

给个人或整个分组设上限。会超出上限的请求，在发给供应商之前就被拒绝。

![一个月的概览：已确认花费、请求数、失败数和按模型的每日花费](docs/media/console-overview-zh.png)

</details>

<details>
<summary>如何核对一笔请求？</summary>

搜请求 ID，就能查到是谁发的、试过哪家供应商、为什么失败、花了多少钱。

![一条被拒绝的请求：当时的上限、已花金额和这条请求需要的金额](docs/media/console-request-zh.png)

</details>

**工具和供应商**：`tollarch setup` 可以配置 Claude Code、Codex CLI、Gemini CLI、OpenCode 等客户端。支持 OpenAI、Anthropic、Gemini、DeepSeek、阿里云百炼、火山方舟，也能接你自己的 OpenAI 兼容接口。[完整清单](docs/providers-and-clients.zh-CN.md)

## 不做什么

- **不做聊天界面。** Tollarch 没有对话页面，大家用自己的客户端。
- **不做充值和转售。** 没有充值、预付额度、兑换码，也不处理收款。如果你要向用户卖额度，New API、One API 这类网关就是为此设计的，见[网关选型](docs/comparison.zh-CN.md)。
- **不运行 Agent。** Tollarch 只能看到经过网关的请求，不运行、不调度、也不监控 Agent。
- **还没做完。** 远程 MCP 服务器和图像生成仍在实验阶段，默认关闭。见[已知限制](docs/known-limitations.zh-CN.md)。

## 设计取舍

- **部署要小。** 单机只要一个程序加一个 SQLite 文件。需要多副本时再换 PostgreSQL 和 Helm。
- **设置要少。** 一家供应商、一个人、没有平台团队，就能用起来。路由、代理和重试都是可选项。
- **先拒绝，再发送。** 额度不足时，Tollarch 会在发送前拦下本次尝试。这次尝试不收费，先前的尝试仍可能产生费用。
- **未知不当作零。** 确认不了的费用显示为「未知」，不显示成免费。
- **不留对话内容。** Tollarch 不保存成员的对话历史，日志里也不记录对话内容。管理员可查看自己的测试请求，以及脱敏后最多 64 KiB 的供应商报错回复。若无法与请求原文比对，Tollarch 就不保存报错正文。脱敏可能漏掉报错中夹带的文字。
- **只有一个版本。** 登录、审计和上限都在同一份 [Apache-2.0](LICENSE) 源码里。

## 体验 Tollarch

[用成员和管理员账号核对同一笔请求](docs/demo.zh-CN.md)。

<details>
<summary>在电脑上运行临时演示，停止后清空数据</summary>

如果只想在本机体验演示，请先停止占用 8080 端口的实例。用 Docker Engine 28 或更高版本在本机体验。演示使用模拟供应商，只允许本机访问，只用虚构数据。启动后[打开本地演示](http://localhost:8080/auth/login)。

```sh
docker run --rm --pull=always -p 127.0.0.1:8080:8080 ghcr.io/caoergou/tollarch:edge --demo
```

1. 打开[本地演示](http://localhost:8080/auth/login)，以成员 **Bob** 登录。在「我的用量」里点开一条请求，复制请求 ID。
2. 用隐私窗口打开同一链接，以管理员 **Alice** 登录。在「请求记录」里搜索刚才的 ID，看看管理员能多查到哪些信息。
3. 打开「成员与预算」→「分组与上限」，查看一个分组能用哪些模型、全组共用多少额度。

演示仅限本机访问，请只用示例数据。停止容器后，所做的修改会清空。

</details>

## 文档

- [供应商与客户端](docs/providers-and-clients.zh-CN.md) · [接口参考（英文）](docs/api.md)
- [上限与账单](docs/guide/limits-and-billing.zh-CN.md) · [排查一笔请求](docs/guide/inspect-request.zh-CN.md)
- [已知限制](docs/known-limitations.zh-CN.md) · [路线图](docs/roadmap.zh-CN.md) · [网关选型](docs/comparison.zh-CN.md)

[贡献指南](CONTRIBUTING.md) · [报告安全问题](SECURITY.md) · [Apache-2.0 许可](LICENSE)
