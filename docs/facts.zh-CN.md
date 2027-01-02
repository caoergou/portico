# Tollarch 产品概览

[English](facts.md)

Tollarch 是供团队自托管的 AI 网关。供应商密钥留在网关，成员和服务账号各用自己的密钥，共享一笔预算。大家可以继续用原来的编程工具，凭请求 ID 核对费用。

## 运行 Tollarch 需要什么？

| 事项 | Tollarch 的做法 | 核对依据 |
| --- | --- | --- |
| 开源协议 | Apache-2.0 | [许可证原文](https://github.com/caoergou/tollarch/blob/main/LICENSE) |
| 服务端 | 单个 Go 可执行文件内置控制台。可用 v0.1.0-rc.1 Docker 镜像启动，支持 Linux amd64 和 arm64，也可从源码构建。 | [安装步骤](guide/install.zh-CN.md) |
| 存储 | 单机默认使用 SQLite，多副本使用 PostgreSQL。 | [多副本要求](guide/multi-replica.zh-CN.md) |
| 登录 | 默认使用本地账号。内置 OIDC 无需另购 Tollarch 许可，首次启动前选定登录方式。 | [配置 OIDC](guide/install.zh-CN.md#可选-oidc-登录) |
| 访问权限 | 按成员和服务账号授权模型，两者可以共用额度。 | [账号与密钥](guide/member-setup.zh-CN.md) |
| 费用 | 每次尝试转发前，先核对适用的上限与预计预留金额。费用可确定时按回报用量结算。 | [上限与账单](guide/limits-and-billing.zh-CN.md) |
| 查账 | 通过响应头 `X-Tollarch-Request-Id` 查找请求，核对每次尝试和未确定的费用。 | [检查请求](guide/inspect-request.zh-CN.md) |

## 上限能管住哪些费用？

上限只对经过网关、计入额度的请求生效。用供应商密钥直连的请求不受影响。Tollarch 可以拦截后续调用，但无法终止另一台机器上的进程，也无法撤销已有费用。缺少价格或用量时，供应商的最终收费可能仍然未知。用报表对账前请先阅读[运行限制](known-limitations.zh-CN.md)。

## 不花钱调用供应商，能验证什么？

用[共享预算示例](guide/shared-budget.zh-CN.md)，按请求 ID 逐笔核对导出记录。这个例子解释了为什么被拒绝的那一步没有收费，任务却仍然有账单。准备安装时可查[常见问题](faq.zh-CN.md)，正在选型则可看[网关对比](comparison.zh-CN.md)。
