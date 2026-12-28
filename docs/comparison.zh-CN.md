# 怎样为团队选择 AI 网关

[English](comparison.md)

先选一件你每周都要处理的事。几款网关都能接入多个模型、管理密钥和查看用量，差别往往要到给同事开通权限或排查费用时才看得出来。

## 按任务选择试用对象

| 主要需求 | 可以先看 | 建议验证 |
| --- | --- | --- |
| 同事和定时任务各用各的工具，共用一项组额度，由一位管理员统一管权限 | [Portico 成员指南](guide/member-setup.zh-CN.md)、[New API](https://www.newapi.ai/zh/ai-gateway)、[LiteLLM](https://www.litellm.ai/) | 成员能否独立接入？需要把什么凭据发给他们？ |
| 在自己的应用里调用多家模型 | [LiteLLM SDK 与代理](https://github.com/BerriAI/litellm)、[Portkey Gateway](https://github.com/Portkey-AI/gateway) | 当前 SDK 要改哪些调用？流式输出、工具和历史消息是否兼容？ |
| 管理渠道、令牌、分组和额度分发 | [New API](https://github.com/QuantumNous/new-api/blob/main/README.zh_CN.md)、[One API](https://github.com/songquanpeng/one-api) | 计价方式和分组是否匹配？需要充值或兑换码吗？ |
| 同时管理模型和 MCP 服务 | [Higress](https://higress.cn/ai-gateway/)、[Bifrost](https://www.getmaxim.ai/bifrost) | 所需功能在哪个版本提供？团队能否承担部署和维护工作？ |

## 用同一个场景试一遍

1. 给同事和一个定时任务分别开通同一模型。记录配置时间、必选项和需要协助的步骤。
2. 设置一项组共用额度。核对谁能查看余额、预留如何影响可用额度，再导出账单，凭请求 ID 核对一笔支出。
3. 找一笔失败的调用。请同事只发请求 ID，检查管理员能否区分网关拒绝和供应商失败，费用未知时又如何显示。
4. 在试点组替换模型，记录需要重新配置的客户端数量。先验证一次工具调用，再决定是否扩大范围。

Portico 适合想自己部署网关、由一位管理员统一开通模型访问并保管供应商凭据的组织，一个人自己用也可以。单机可以用 SQLite，你自己负责 HTTPS、备份和升级。聊天界面和收款需另行选择服务，Agent 的运行和调度也不在 Portico 里。

以上链接介绍各项目的用途。评估时请记录具体版本、部署方式和许可范围。例如 [LiteLLM 的 OIDC 说明](https://docs.litellm.ai/docs/proxy/admin_ui_sso)按用户数区分许可。请以实际部署版本为准。
