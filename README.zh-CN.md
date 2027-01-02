# Tollarch

**团队共用的自托管 AI 网关。同事和定时任务各用自己的密钥，共享一笔预算。凭请求 ID 就能查清费用。**

> **预览版。** `edge` 镜像随 `main` 更新。要选择特定版本，请查看[发布页](https://github.com/caoergou/tollarch/releases)。首个正式版本目标为 v0.1.0。

[English](README.md) · [官网](https://tollarch.itseric.dev/zh/) · [打开演示](https://tollarch-demo.onrender.com) · [用 AI 部署](#用-ai-部署) · [本地体验](#体验-tollarch) · [文档](#文档)

共享演示休眠后，首次打开可能要等一分钟。其他人能看到你的修改。数据定期重置。请勿输入真实密钥或个人信息。

用 Docker Engine 28 或更高版本在本机体验。演示使用模拟供应商，只允许本机访问，只用虚构数据。启动后[打开本地演示](http://localhost:8080/auth/login)。

```sh
docker run --rm --pull=always -p 127.0.0.1:8080:8080 ghcr.io/caoergou/tollarch:edge --demo
```

每家供应商只需接入一次，密钥留在网关里。同事在 Claude Code、Codex CLI 等工具里使用自己的 Tollarch 密钥。定时任务使用有负责人的服务账号。

[![团队 AI 预算花在哪儿？跟着一笔请求查清费用。](docs/media/tollarch-cinetic-poster-zh.png)](https://tollarch.itseric.dev/media/tollarch-cinetic-intro-zh.mp4)

[看 31 秒无声演示，了解周报为何停在第九笔请求](https://tollarch.itseric.dev/media/tollarch-cinetic-intro-zh.mp4) · [核对九笔模拟请求](docs/guide/shared-budget.zh-CN.md)

## 能做什么

**权限**：按分组开放模型。停掉一个人的密钥，不影响其他人。

![分组列表：每个分组能用的模型、每人上限和全组共用额度](docs/media/console-groups-zh.png)

**花费**：给个人或整个分组设上限。会超出上限的请求，在发给供应商之前就被拒绝。

![一个月的概览：已确认花费、请求数、失败数和按模型的每日花费](docs/media/console-overview-zh.png)

**记录**：搜请求 ID，就能查到是谁发的、试过哪家供应商、为什么失败、花了多少钱。

![一条被拒绝的请求：当时的上限、已花金额和这条请求需要的金额](docs/media/console-request-zh.png)

**工具和供应商**：`tollarch setup` 可以配置 Claude Code、Codex CLI、Gemini CLI、OpenCode 等客户端。支持 OpenAI、Anthropic、Gemini、DeepSeek、阿里云百炼、火山方舟，也能接你自己的 OpenAI 兼容接口。[完整清单](docs/providers-and-clients.zh-CN.md)

截图来自演示环境，人员是虚构的，供应商是模拟的。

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

[在线演示](https://tollarch-demo.onrender.com)免注册。服务休眠后，首次打开可能要等一分钟。等待时可以先看[如何核对一份周报的费用](docs/demo.zh-CN.md)。

用[本页开头的 Docker 命令](#tollarch)启动本地预览。

1. 打开[本地演示](http://localhost:8080/auth/login)，以成员 **Bob** 登录。在「我的用量」里点开一条请求，复制请求 ID。
2. 用隐私窗口打开同一链接，以管理员 **Alice** 登录。在「请求记录」里搜索刚才的 ID，看看管理员能多查到哪些信息。
3. 打开「成员与预算」→「分组与上限」，查看一个分组能用哪些模型、全组共用多少额度。

演示仅限本机访问，请只用示例数据。停止容器后，所做的修改会清空。

## 用 AI 部署

如需从源码构建，请把下面的提示词交给能在这台电脑上执行终端命令的 AI 编程助手。它会启动一个使用本地账号、保留数据的实例。如果已有本地 `tollarch` 镜像、需要公司单点登录（OIDC）或准备让多人共用服务器，请按[安装指南](docs/guide/install.zh-CN.md#新建实例)操作。

```text
请在这台电脑上新部署一个使用本地账号的 Tollarch 实例。
先确认 Docker 引擎在本机运行。若不可用、连接的是远程引擎、
8080 端口被占用，或下列镜像标签、容器名、任一卷名已存在，就停下说明原因。
不要改动已有资源、对外开放端口或配置隧道。

从 https://github.com/caoergou/tollarch.git 构建镜像 tollarch:latest。
用这个镜像后台启动名为 tollarch 的容器，加 --pull=never，不加 --demo。
只映射 127.0.0.1:8080:8080，
挂载两个新卷 tollarch-data:/var/lib/tollarch 和 tollarch-keys:/keys。

最多等 90 秒，确认 http://localhost:8080/readyz 返回 200 和 ready，
且 /setup 返回 200。失败时说明原因。成功后给我 http://localhost:8080/setup
和这条命令 docker exec tollarch tollarch-server setup-token，只展示，不执行。
我会自行创建管理员并备份凭证封存密钥。不要读取或输出任何密钥、初始化口令，
也不要调用供应商。告诉我如何保留两个卷并停止、重新启动容器。
```

请在自己的终端里获取初始化口令，别把口令发到对话里。创建管理员并备份凭证封存密钥后，就可以[接入供应商](docs/guide/connect-provider.zh-CN.md)。

## 发出第一次真实请求

如果已用 AI 提示词部署并完成初始化，请从第 3 步继续。

你可以先自己当管理员，跑通后再邀请同事。**需要 OIDC 登录时，不要按下面的步骤操作。** 请在首次启动前按[安装指南](docs/guide/install.zh-CN.md#新建实例)配置 OIDC。用本地账号初始化后，就无法切换到 OIDC。

1. 停止演示。在新主机上，先为下面的命令准备名为 `tollarch` 的本地镜像。如果已有 `tollarch:latest`，请核对来源后复用，跳过下面这条拉取并打标签的命令。每次拉取的预览版可能不同。首次安装只用新卷，若已有 `tollarch-data` 或 `tollarch-keys`，请停下并阅读[安装指南](docs/guide/install.zh-CN.md#新建实例)。

   ```sh
   docker pull ghcr.io/caoergou/tollarch:edge && docker tag ghcr.io/caoergou/tollarch:edge tollarch
   ```

   启动保留数据的实例，不加演示参数。

   ```sh
   docker run -d --pull=never --name tollarch -p 127.0.0.1:8080:8080 -v tollarch-data:/var/lib/tollarch -v tollarch-keys:/keys tollarch
   ```

2. 运行 `docker exec tollarch tollarch-server setup-token` 读取初始化口令。该命令最多等 10 秒，让服务器写入口令。打开[初始化页面](http://localhost:8080/setup)，创建管理员账号并下载凭证封存密钥。请将密钥保存在这台主机之外。
3. [接入供应商](docs/guide/connect-provider.zh-CN.md)，核对模型价格。测试和调用都可能收费。
4. 打开「模型与额度」，点击模型名，在「试用模型」里点「发送」。收到回复后，到「我的用量」核对请求 ID 和费用。只测试供应商不会产生这条个人请求记录。
5. 在「客户端接入」里选择已安装的 Claude Code、Codex CLI 等客户端，再选「命令行工具」。
   - **第一台电脑**。复制并运行「安装命令」。打开终端给出的一次性链接，核对电脑和验证码。只有本人发起的登录才点「允许登录」。回到终端，看到要配置的客户端时输入 `y`。
   - **本机已登录**。复制并运行「配置命令」。要在另一台电脑上安装或手动配置，请看[客户端接入指南](docs/guide/member-setup.zh-CN.md#命令行工具)。
6. 按「验证接入」的提示从客户端发一条短消息。回到「我的用量」，按时间和模型核对新增请求的费用。一条消息可能产生多次请求。

以后修改设置或升级，请看[安装指南](docs/guide/install.zh-CN.md#以后修改设置)。如果这台主机要为其他人提供 Tollarch 服务，请用 [Compose](docs/guide/install.zh-CN.md#给其他人使用的主机用-compose) 部署。Compose 会将容器的根文件系统设为只读，移除 Linux capability，并启用自动重启。

邀请同事远程访问前，先配好 HTTPS。同事用个人密钥。定时任务或 Agent 用单独的[服务账号](docs/guide/member-setup.zh-CN.md)，并指定负责人。

[通过网关搜索](docs/guide/member-setup.zh-CN.md#通过网关搜索)需要先配置搜索供应商，再给分组授权。花费上限生效时，Tollarch 会拦截它能识别的供应商内置搜索。

## 文档

- [供应商与客户端](docs/providers-and-clients.zh-CN.md) · [接口参考（英文）](docs/api.md)
- [上限与账单](docs/guide/limits-and-billing.zh-CN.md) · [排查一笔请求](docs/guide/inspect-request.zh-CN.md)
- [已知限制](docs/known-limitations.zh-CN.md) · [路线图](docs/roadmap.zh-CN.md) · [网关选型](docs/comparison.zh-CN.md)

[贡献指南](CONTRIBUTING.md) · [报告安全问题](SECURITY.md) · [Apache-2.0 许可](LICENSE)
