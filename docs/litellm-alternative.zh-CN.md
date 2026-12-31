# 评估 LiteLLM 替代方案时，如何试用 Tollarch？

[English](litellm-alternative.md)

团队已经使用 LiteLLM 虚拟密钥，可以先问一个问题。组里明明还有余额，同事下一次请求为什么被拒绝？迁移客户端之前，试着用一个请求 ID 和一份导出账单向同事解释。

## 先选要验证的工作方式

- **在应用中直接调用库。** [LiteLLM 提供 Python SDK 和代理服务](https://github.com/BerriAI/litellm)。如果应用依赖 SDK 的特定功能，试用期间保留原有调用方式。Tollarch 作为[独立网关服务](guide/install.zh-CN.md)运行。
- **集中保管供应商密钥。** LiteLLM 记录了[虚拟密钥的配置](https://docs.litellm.ai/docs/proxy/virtual_keys)。Tollarch 提供[个人和服务账号密钥](guide/member-setup.zh-CN.md)，支持单机使用 SQLite。先确定每个无人值守任务的密钥由谁负责。
- **共用额度。** 对照 [LiteLLM 团队预算](https://docs.litellm.ai/docs/proxy/team_budgets)和 [Tollarch 组共用额度](guide/limits-and-billing.zh-CN.md)，检查正在执行的调用是否影响下一笔、未知费用如何显示、怎样查到某次尝试。

以上依据是 2026 年 12 月 30 日核对的公开文档。我们没有对两款产品做性能测试，也没有验证它们的额度执行方式是否相同。

## 用一个小组试迁移

1. 记下原模型名、请求格式和客户端配置。保留原来的调用方式。先用测试组和模拟请求验证。
2. 在 Tollarch 中给一名成员和一个服务账号开放一个模型。设置组共用额度，确认两个账号都受它限制。供应商密钥保留在网关。
3. [核对周报的九次请求](guide/shared-budget.zh-CN.md)。示例中前八次模拟请求合计 0.898 美元，第九次在转发前被拒。管理员导出的账单应能对应到相同的请求 ID 和金额。
4. 实际调用前先约定小额预算。让两个客户端各发一个全新的无副作用请求，核对调用身份、模型、结果和费用。一次操作可能产生多次请求。不要让两条路径重复执行生产任务。
5. 扩大使用范围前，验证流式输出和无副作用的工具调用。如果结果、费用或权限与预期不符，恢复原客户端设置并撤销试用密钥。

## 何时继续，何时暂停？

如果必需的 SDK 功能、协议或账单导出未通过验证，保留当前方式。如果余额和请求记录可以核对，再让一小组成员试用 [Claude Code 或 Codex](guide/coding-budget.zh-CN.md)。还可以查看[其他网关的选型依据](comparison.zh-CN.md)。
