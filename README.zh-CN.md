# Portico

**给组织自己部署的 AI 网关：谁能用哪些模型、最多花多少钱、一条请求发生了什么，都在一个地方管。**

如果同事总来找你要 API 密钥，你只需把每家供应商接入一次，密钥留在网关里。每个人领自己的 Portico 密钥，原来用什么工具，现在还用什么。

- **权限**：按分组开放模型。停掉一个人的密钥，不影响其他人。
- **花费**：给个人或整个分组设上限。会超出上限的请求，在发给供应商之前就被拒绝。
- **记录**：搜请求 ID，就能查到试过哪家供应商、为什么失败、花了多少钱。
- **工具和供应商**：`portico setup` 可以配置 Claude Code、Codex CLI、Gemini CLI、OpenCode 等客户端。支持 OpenAI、Anthropic、Gemini、DeepSeek、通义千问、豆包，也能接你自己的 OpenAI 兼容接口。[完整清单](docs/providers-and-clients.zh-CN.md)

[English](README.md) · [打开演示](https://portico-demo-1jbz.onrender.com) · [本地体验](#体验-portico)

![示例：同一笔取消的请求，成员看到费用待确认，管理员能看到备用线路没有返回用量。](docs/media/request-zh.png)

## 体验 Portico

[在线演示](https://portico-demo-1jbz.onrender.com)免注册。服务休眠后，首次打开可能要等一分钟。

想在自己电脑上试，需要先装好 Git 和 Docker。首次构建要联网下载依赖。演示用的是模拟供应商，不需要 API 密钥。

```sh
git clone https://github.com/caoergou/portico.git
cd portico
docker build -t portico:local .
docker run --rm -p 127.0.0.1:8080:8080 portico:local --demo
```

1. 打开[本地演示](http://localhost:8080/auth/login)，以成员 **Bob** 登录。在「我的用量」里点开一条请求，复制请求 ID。
2. 用隐私窗口打开同一链接，以管理员 **Alice** 登录。在「请求记录」里搜索刚才的 ID，看看管理员能多查到哪些信息。
3. 打开「成员与预算」，查看一个分组能用哪些模型、全组共用多少额度。

演示仅限本机访问，请只用示例数据。停止容器后，所做的修改会清空。

## 发出第一次真实请求

你可以先自己当管理员，跑通后再邀请同事。

1. 停止演示，按[单机安装指南](docs/guide/install.zh-CN.md)用新数据卷部署。首次启动前选好本地账号或 OIDC 登录。记得备份凭证封存密钥。
2. [接入供应商](docs/guide/connect-provider.zh-CN.md)，核对模型价格。测试和调用都可能收费。
3. 在「客户端接入」里选用 Claude Code、Codex CLI 等客户端。配好后发一条短消息，到「我的用量」核对请求和费用。

邀请同事远程访问前，先配好 HTTPS。同事用个人密钥。定时任务或 Agent 用单独的[服务账号](docs/guide/member-setup.zh-CN.md)，并指定负责人。

## 支持范围与限制

**目前是早期版本。** 还没有安装包，需要从源码构建，不同提交之间可能有变化。首个正式版本 v0.1.0 会覆盖模型调用和联网搜索。[通过网关搜索](docs/guide/member-setup.zh-CN.md#通过网关搜索)需要先配置搜索供应商，再给分组授权。花费上限生效时，Portico 会拦截它能识别的供应商内置搜索。远程 MCP 服务器和图像生成仍在实验阶段，默认关闭。

Portico 只能看到经过网关的请求，无法运行、调度或监控 Agent。请使用自己的客户端。Portico 没有聊天界面，也不提供转售或收款功能。

## 文档

- [供应商与客户端](docs/providers-and-clients.zh-CN.md) · [接口参考（英文）](docs/api.md)
- [上限与账单](docs/guide/limits-and-billing.zh-CN.md) · [排查一笔请求](docs/guide/inspect-request.zh-CN.md)
- [已知限制](docs/known-limitations.zh-CN.md) · [路线图](docs/roadmap.zh-CN.md) · [网关选型](docs/comparison.zh-CN.md)

所有功能都在同一个开源版本里，采用 [Apache-2.0 许可](LICENSE)。

[贡献指南](CONTRIBUTING.md) · [报告安全问题](SECURITY.md)
