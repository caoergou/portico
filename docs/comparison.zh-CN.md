# 怎样为团队选择 AI 网关

[English](comparison.md)

先选一件你每周都要处理的事。给同事开通权限或排查一笔费用时，往往最容易看出不同网关的操作差异。

## 按任务选择试用对象

我们于 **2026 年 12 月 29 日** 核对了下方链接中的项目资料。表中列出建议试用的场景。我们还没有在相同条件下逐一实测这些网关。

| 主要需求 | 先看哪些资料 | 建议验证 |
| --- | --- | --- |
| 同事和定时任务各用自己的密钥，共用一项支出上限 | [Portico 组共用额度](guide/limits-and-billing.zh-CN.md)、[LiteLLM 团队预算](https://docs.litellm.ai/docs/proxy/team_budgets) | 哪些请求会计入额度？网关何时会拦下下一次请求？ |
| 在自己的应用里调用多家模型 | [LiteLLM SDK 与代理](https://github.com/BerriAI/litellm)、[Portkey Gateway](https://github.com/Portkey-AI/gateway) | 当前 SDK 要改哪些调用？流式输出、工具和历史消息是否兼容？ |
| 管理供应商渠道，分发带额度的令牌 | [New API](https://www.newapi.ai/zh/ai-gateway)、[One API](https://github.com/songquanpeng/one-api) | 额度按令牌、账号还是分组计算？需要充值或兑换码吗？ |
| 同时管理模型和 MCP 服务 | [Higress](https://higress.cn/ai-gateway/)、[Bifrost](https://www.getmaxim.ai/bifrost) | 所需功能在哪个版本提供？团队能否承担部署和维护工作？ |

## 用同一个场景试一遍

在 [Portico 的周报案例](guide/shared-budget.zh-CN.md)中，任务在第九步被拦下，前八次请求仍计入共用额度。试用其他网关时，也可以用这个场景核对费用。

1. 为同事和定时任务[分别开通同一模型](guide/member-setup.zh-CN.md)。记录配置时间、必选项和需要协助的步骤。
2. 设置一项组共用额度。核对谁能查看余额、预留如何影响可用额度，再导出账单，凭请求 ID 核对一笔支出。
3. 找一笔失败的调用。请同事只发请求 ID，检查管理员能否区分网关拒绝和供应商失败，费用未知时又如何显示。
4. 在试点组替换模型，记录需要重新配置的客户端数量。先验证一次工具调用，再决定是否扩大范围。

每次试用都要记录具体版本、部署方式和许可范围，标出未能验证的步骤。例如，计划接入单点登录时，可以先查阅 [LiteLLM 管理界面的 OIDC 说明](https://docs.litellm.ai/docs/proxy/admin_ui_sso)，核对用户人数和版本对应的许可条件。

Portico 适合想自己部署网关、由一位管理员统一开通模型访问并保管供应商凭据的组织，一个人自己用也可以。单机可以用 SQLite，你自己负责 HTTPS、备份和升级。聊天界面和收款需另行选择服务，Agent 的运行和调度也不在 Portico 里。
