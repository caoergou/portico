# 让同事和服务账号接入

<div class="setup-flow" id="先选对身份">
  <p><a href="#在门户中操作"><strong>同事</strong> 用个人密钥</a></p>
  <p><a href="#agent"><strong>Agent</strong> 用服务账号密钥</a></p>
  <p><a href="#让同事和-agent-共用组额度"><code>tollarch/research</code> <strong>调研组共用额度</strong></a></p>
</div>

## 接入步骤

<details markdown="1">
<summary markdown="block">

### 同事 · 接受邀请，配置 Cursor 或命令行工具

</summary>

<a id="同事-客户端接入-选客户端-复制"></a>

<a id="在门户中操作"></a>

打开邀请链接。看到密码框，填密码 → **设置密码并进入**。公司用统一登录时点 **使用组织账号登录**。

打开 **客户端接入**，选择客户端。还没有密钥，也没有发过请求的成员，登录后会直接进入这一页。需要调整模型、系统或接入方式时，在第 2 步点 **更改**。

- **Cursor** → [手动配置 Cursor](#cursor)。需公网 HTTPS，直接在 Cursor 里填三项。
- **命令行工具**（如有）→ 核对系统 → **复制** → 在终端运行。如果没有已登录的电脑，先复制安装命令。浏览器打开后核对设备和验证码 → **允许登录** → 按那一页的步骤做。
- **SDK 或 curl** → [创建个人密钥](#sdk-key)。

**请求可能收费。** 用所选模型发一条短消息 → **我的用量** → 确认本次请求显示 **成功**。

</details>

<details markdown="1">
<summary markdown="block">

### 负责人 · **我的服务账号** → **申请账号**

</summary>

<a id="agent"></a>

1. **个人密钥** → **我的服务账号** → 填用途「每周调研」→ **申请账号**。
2. 管理员点 **成员与预算** → **服务账号** → **审批** → 选调研组 → **批准并创建**。
3. 请管理员核对共用额度。回到 **我的服务账号** → **签发密钥** → 填名称 → **签发密钥** → **复制密钥**。

**密钥只显示一次。** 存入任务的密钥管理工具。

Agent 由你运行。[服务账号](../api.md#5-service-accounts)不能登录控制台。

</details>

<details markdown="1">
<summary markdown="block">

### 管理员 · **分组与上限** → **设置上限**

</summary>

<a id="让同事和-agent-共用组额度"></a>

<a id="让同事和-agent-共用部门预算"></a>

同事和服务账号都已存在？[直接设置组共用额度](limits-and-billing.zh-CN.md)。

**1. 设置调研组额度**

- **成员与预算** → **分组与上限** → 选只含获批成员和服务账号的普通分组。新建时点 **新建分组** → 填「调研组」→ **创建分组**。
- **设置上限** → **组共用额度** → 勾选 **启用组共用额度**。
- 选周期，按显示币种填获批金额，核对影响 → **保存组共用额度**。

<details markdown="1">
<summary markdown="block">

#### 2. 管理员开放模型

</summary>

<a id="grant-model"></a>

- 已有模型可直接复用。新增时点 **供应商** → [**添加供应商**](connect-provider.zh-CN.md)。先核对源站和代理，再用获准共用的供应商密钥。
- 支持时点 **读取模型**。选已计价、计入上限的 Chat Completions 模型。**对谁开放** 只留调研组等获批组。
- **测试可能收费。** 点 **保存并测试**，确认通过且模型已启用。
- 要运行下方示例，再点 **模型** → **固定模型名** → **添加固定模型名** → 填 `tollarch/research` → 选目标 → **绑定模型**。
- **分组与上限** → 点调研组 **可用模型** 下的 **未开放模型** 或数量 → 勾选目标 → **保存**。

</details>

<details markdown="1">
<summary markdown="block">

#### 3. 管理员邀请同事、审批服务账号

</summary>

<a id="approve-account"></a>

- **已有成员** → **成员与预算** → **成员** → 点姓名 → 分组旁的 **管理** → **添加分组…** → 选调研组，立即生效。组织登录请同事先登录一次。
- **新成员用密码登录** → **邀请成员** → 填邮箱、选组。面板会显示该组可用的模型数和每人上限；要直接改上限，点 **设置每人上限** 并保存（上限有未保存修改时不能切换分组）。然后点 **生成邀请链接**（链接会自动复制；如果浏览器不允许复制，再点 **复制链接**），私发给同事。
- Agent 用 **服务账号** → **审批** → 选组 → **批准并创建**。申请人是负责人，不能自审。
- 管理员自用时，点 **新建服务账号** → 填名称、选组 → **创建服务账号**，自己负责。

**签发前核对**　点同事姓名，再看服务账号的 **管理** → **用量、上限与计费**。两边要有同一[组共用额度](limits-and-billing.zh-CN.md)、周期和金额。

检查余额和每人上限。额度缺失或未知先查分组和已保存的上限。全员默认上限不覆盖服务账号。

</details>

</details>

## 通过网关搜索

模型调用和联网搜索使用相同的 `X-Tollarch-Session-Id` 时，可以在「任务会话」查看合计费用。暂停该会话也会阻止新的搜索。

管理员配置了搜索供应商，且你的组有 `tool:web-search` 权限时，可以用自己的密钥向 `POST /v1/search` 发送 `{"query":"example"}`。搜索可能收费。密钥的模型名单不限制搜索，密钥的花费上限仍然生效。网关先按最高费用预留额度，再按实际用量结算。结果未知时，请先凭请求 ID 核对，再决定是否重试。

请求受花费上限约束时，对于已识别、已定价且同协议的供应商托管搜索，网关按有界悲观预留放行（未指定时自动注入 `max_uses` 或 `max_tool_calls` 上限）。未计价中转、自动搜索模型、混合工具、跨协议请求，以及开启 `hosted_search.strict_zero_overdraft: true` 时的无协议上限工具，仍会返回 `400 request_cost_unbounded`。如需更低成本、跨模型使用或故障切换，请改用 `POST /v1/search`。

内置目录覆盖直连的 Anthropic（`web_search_20250305`、`web_search_20260209`、`web_search_20260318`）、OpenAI Responses（`web_search`）、DeepSeek Responses（`web_search`，显式 `$0`）、Gemini（`google_search`，按查询计价）及阿里云百炼中国站（`enable_search`，CNY）。管理员也可单独配置 `rate_card.search_per_call_microdollars`。`web_search_preview` 等未识别版本没有内置价格。已知 token 费用但缺少搜索费时，`tollarch usage` 会在金额旁显示“Search fee not included”。

管理员可在「成员」的分组列表中点开模型权限，勾选或取消「联网搜索」并保存。配置文件授予的权限只能在配置文件里撤销。演示中，Alice 可在请求记录查看 Weekly report 服务账号的搜索，Bob 的个人用量不包含这笔费用。

## 验证与排障

<details markdown="1">
<summary markdown="block">

### 两笔调用是否都计入了共用额度？

</summary>

<a id="分别验证两个身份"></a>

已有客户端？[在控制台核对授权和两笔费用](limits-and-billing.zh-CN.md#verify-in-console)。以下用 curl 验证。

**用两方的客户端请求验证。** 管理员测试可能收费，费用单列，不计入组共用额度。

1. 在 **分组与上限** 记下调研组用量。同事和 Agent 各用自己的密钥设置 `TOLLARCH_API_KEY`。
2. 换成网关公开地址，各运行一次。**每次请求都可能收费。** 记下两个 `X-Tollarch-Request-Id`。

```sh
printf 'Authorization: Bearer %s\n' "$TOLLARCH_API_KEY" |
  curl -q -sS -i -H @- -H 'Content-Type: application/json' \
    https://ai.example.com/v1/chat/completions \
    -d '{"model":"tollarch/research","max_tokens":32,
         "messages":[{"role":"user","content":"Reply OK"}]}'
```

3. **请求记录** → **单次请求** → 粘贴完整请求 ID → **Enter**。[逐条核对](inspect-request.zh-CN.md)两次成功的 **客户端请求**。调用方分别是同事和「每周调研」，模型都是 `tollarch/research`。
4. 刷新 **分组与上限**。同一周期和币种，成员不变、无其他调用或未结预留时，**新增用量 = 两笔已结算费用之和**。

**一次任务有多笔请求？** 客户端在同一次运行中发送相同的 [`X-Tollarch-Run-Id`](inspect-request.zh-CN.md#追踪一次任务运行)。网关为每笔请求返回单独的 `X-Tollarch-Request-Id`。

**小额变化看不出来？**

- 月度上限可在调用前后查 `GET /admin/api/budget-pools/{group}`。
- 等 `held_monthly_micros` 归零，比较 `spent_monthly_micros`。单位是币种的百万分之一，缺失表示未知。

</details>

<details markdown="1">
<summary markdown="block">

### 找不到模型，或请求被拒绝

</summary>

<a id="从失败的一步继续"></a>

| API 返回 | 下一步 |
|---|---|
| 401 `unauthenticated` | 核对密钥是否有效，服务账号是否停用。 |
| 402 `budget_exhausted` | 请管理员在 **请求记录** 按 ID [核对上限和重试条件](inspect-request.zh-CN.md#402-哪个上限拦住了请求)。 |
| 403 `not_entitled` | 管理员核对分组并[开放模型](#grant-model)。固定模型名本身不授权。 |
| 503 `unpriced_model` | 管理员点 **模型** → **未计价**，核实并补上单价。 |

**只重试失败的一步。** 缺价格或授权时保留原账号和密钥。联网搜索和 MCP 见[工具限制](../known-limitations.zh-CN.md)。

</details>

<details markdown="1">
<summary markdown="block">

### 负责人离职，或需要停用 Agent

</summary>

- **移交**　管理员点 **服务账号** → **管理** → 选在职负责人 → **确认移交**。旧密钥仍有效，前任可能留有副本时请轮换。
- **停用**　**管理** → **停用** → 确认。全部密钥立即停用，负责人仍可撤销。重新启用后，仍有效的密钥恢复可用。
- **只用未投用的测试账号验证停用。** 各重发一次，Agent 应返回 401，同事仍为 200。成功调用可能收费。

</details>

## 客户端配置示例

<details markdown="1">
<summary markdown="block">

### 安装、登录与密钥

</summary>

<details markdown="1">
<summary markdown="block">

#### 命令行工具 · 安装和登录

</summary>

<a id="命令行工具"></a>

没有已登录的电脑时，**客户端接入** 第 2 步先给出安装命令，点 **复制**。再装一台电脑时，点 **先安装**，进入 `/cli` 后点 **复制**。没有对应系统的安装包时，[改用手动配置](#手动配置)。

示例中的 `https://ai.example.com` 换成你的网关地址。

**macOS / Linux**

```sh
curl -fsS https://ai.example.com/install.sh | sh
```

**Windows PowerShell**

```powershell
irm https://ai.example.com/install.ps1 | iex
```

1. 打开终端给出的一次性链接，10 分钟内有效。通过 SSH 登录时可在其他电脑打开。
2. 核对电脑和验证码。本人发起才点 **允许登录**，有疑问点 **拒绝**。
3. 回到终端，看到要配置的客户端时输入 `y`。如果安装时跳过了这个客户端，或想改用所选模型，在 **客户端接入** 展开 **单独配置**，复制对应的 `tollarch setup` 命令，在终端运行。
4. 保持确认页打开。它会检查这台电脑的新密钥是否已成功调用模型。如果还没发过请求，打开配置好的客户端，发一条消息，**可能收费**。要改用其他设置，点 **换一个客户端或模型**。

- 密钥保存在用户配置目录，仅本人可读，终端不显示。
- `tollarch` 先备份，再给各客户端写入同一把密钥。新终端无需设置变量。
- 想自己下载文件，点 **其他安装方式**。

</details>

<details markdown="1">
<summary markdown="block">

#### 让助手配置 · 复制指令

</summary>

<a id="让助手配置"></a>

1. **客户端接入** → 选客户端 → **更改** → **让助手配置** → **复制**，把含模型和档位的指令发给助手。**不要发送密钥和验证码。**
2. 请助手按指令中的网关地址读取 `/connect/agent.md`，用 `--dry-run` 预览。核对设备和验证码，只批准你发起的登录。
3. **测试可能收费。** 确认后，助手用 `tollarch` 备份并配置，发一次简短测试，列出改动和恢复方法。

恢复时复制 **以后如需撤销** 下的指令。选择 Cursor 或没有对应系统的安装包时，向导直接显示 **手动配置**。

</details>

<details markdown="1">
<summary markdown="block">

#### 手动配置 · 创建或更换个人密钥

</summary>

<a id="手动配置"></a>

在 **客户端接入** 选择客户端。如需切换接入方式，点 **更改** → **手动配置**。

**在「个人密钥」新建的密钥** → 点 **复制并配置客户端**，**客户端接入** 会把这把密钥填进命令或配置。

**以前保存的密钥** → 在运行客户端的电脑上替换 `YOUR_TOLLARCH_API_KEY`。

| 客户端 | 没有密钥 | **找不到密钥？** |
| --- | --- | --- |
| Codex、Gemini CLI、DeepSeek Harness | **创建密钥并复制命令** | **新建密钥并复制命令** |
| 其他客户端 | **创建密钥并复制配置** | **新建密钥并复制配置** |

- **命令** → 在终端运行，再把配置保存到页面指定的文件。
- **配置** → 粘贴到客户端。
- **完整密钥只显示一次。** 更换客户端、模型或系统时，密钥仍保存在内存里。切回创建密钥的客户端就能再次复制。隐藏密钥、离开或刷新页面后就看不到了。复制失败时点 **重试复制**，或手动选中保存，再隐藏或离开。

**个人密钥**（`/keys`）→ **创建密钥**。名称取自本机，可选填有效期、模型、花费上限（按显示币种）和来源地址。

列表显示上次使用时间、客户端、地址、本月请求数、花费和限制。点密钥名称查看对应的 **我的用量**。

要更换密钥，打开行末菜单 → **替换** → 选择 **撤销旧密钥** 的时间 → **替换密钥**。选 **立即**，旧密钥马上失效。选了宽限期，请在到期前更新客户端。如果再次替换，前一次的宽限期会立即结束。

</details>

<details markdown="1">
<summary markdown="block">

#### 验证接入 · 没有看到成功请求？

</summary>

<a id="验证接入"></a>

- **Claude Code、Codex、Cursor** 可自动检查。尚未开始时点 **开始检查**，保持页面可见，10 分钟内发送消息。超时后点 **继续检查**。
- 使用 **命令行工具** 或 **让助手配置** 时，打开新请求的详情核对密钥。
- **手动配置** 时新建的密钥会自动选中。有多把时，在 **验证接入** 选择对应密钥。看到历史成功记录时，点 **检查新请求**。
- **我的用量** 里核对时间、客户端和模型。使用备用线路时仍看原请求的固定模型名。**曾用过** 只说明此前调用成功。
- 缺模型请管理员核对分组授权。点 **模型与额度 → 我的模型**（`/connect`）查看状态、能力和上下文窗口。
- 输入输出按每百万 token 标价。横线表示未知，标为零才免费。

</details>

<details markdown="1">
<summary markdown="block">

#### 常用命令 · 切换模型、查额度、恢复配置

</summary>

| 操作 | 命令 |
|---|---|
| 重新登录 | `tollarch login` |
| 配置 Claude Code | `tollarch setup claude` |
| 指定模型 | `tollarch setup claude --model 'claude-sonnet-4-5'` |
| 查看剩余额度和最先触发的上限 | `tollarch status` |
| 查看本月费用和最近请求 | `tollarch usage` |
| 查看可用模型和价格 | `tollarch models` |
| 恢复原配置 | `tollarch reset claude` |
| 更新工具 | `tollarch update` |

- **预览**　在配置命令后加 `--dry-run`，只看模型、地址和文件改动。
- **默认模型**　优先沿用你指定的可用模型。否则与门户推荐一致，优先选 `tollarch/coding` 等固定模型名，其次选非轻量模型。
- **测试**　运行 `Verify:` 后的命令会发一次简短请求，可能收费。

</details>

<details markdown="1">
<summary markdown="block">

#### 安装选项、修复旧版和卸载

</summary>

通过 HTTPS 下载，按 `/connect/bin/SHA256SUMS` 校验，无需管理员权限。没有交互终端时只安装。

| Shell | PowerShell | 效果 |
|---|---|---|
| `--no-login` | `-NoLogin` | 只安装 |
| `--no-modify-path` | `-NoModifyPath` | 保留当前搜索路径 |
| `--allow-http` | `-AllowHttp` | 允许 HTTP，仅限可信网络 |

Shell 选项放在 `sh -s --` 后。仅支持 HTTP 时，页面会加上允许 HTTP 的选项。

PowerShell 可用 `& ([scriptblock]::Create((irm https://ai.example.com/install.ps1))) -NoLogin`。

**修复旧版**

- 仍要求接入码时，重新运行安装命令，保留现有密钥和配置。
- 旧版配的 Codex、Pi、Gemini CLI 或 `dsh` 无法使用时，运行 `tollarch update` 后重跑原配置命令，带上之前的 `--model`。
- 旧版缺少写入记录，或手动改过受管字段时，先核对备份并保存改动。确认可覆盖再加 `--force`。`reset` 恢复首次配置前的文件。

**卸载**

1. 运行 `tollarch reset --all` 恢复所有客户端，删除本机保存的密钥。在 **个人密钥** 中对 `<电脑名>-tollarch` 点 **撤销**。
2. 删除 `~/.local/bin/tollarch` 或 `%LOCALAPPDATA%\Tollarch\bin\tollarch.exe`。
3. 安装程序若补过 `PATH`，从列出的配置文件删除 `# Added by the tollarch installer` 及下一行。Linux 的 Bash 也检查登录配置文件。
4. Windows 从用户 `Path` 移除 `%LOCALAPPDATA%\Tollarch\bin`。

</details>

</details>

<details markdown="1">
<summary markdown="block">

### 编程客户端

</summary>

将 `https://ai.example.com` 换成网关公开地址。使用 **客户端接入** 中兼容的模型 ID，在本机填入个人密钥。

<details markdown="1">
<summary markdown="block">

#### Claude Code · settings.json

</summary>

<a id="claude-code"></a>

运行 `tollarch setup claude`。手动配置时，将 `env` 合并到 `~/.claude/settings.json`，重启 Claude Code。Messages 地址**不加 `/v1`**。

```json
{
  "env": {
    "ANTHROPIC_BASE_URL": "https://ai.example.com",
    "ANTHROPIC_AUTH_TOKEN": "tla_...",
    "ANTHROPIC_MODEL": "claude-sonnet-4-5"
  }
}
```

也可先设置 `TOLLARCH_API_KEY`，再从终端启动。

```sh
ANTHROPIC_BASE_URL='https://ai.example.com' \
ANTHROPIC_API_KEY="$TOLLARCH_API_KEY" \
claude --model claude-sonnet-4-5
```

</details>

<details markdown="1">
<summary markdown="block">

#### Codex · config.toml

</summary>

<a id="codex"></a>

**自动配置**　Codex 0.118 起，运行 `tollarch setup codex` 写入 `config.toml`，再运行 `codex`。

**手动配置**　需 Codex 0.134 或更高版本。Windows 请从 **客户端接入** 复制。macOS 和 Linux 先保存密钥。

```sh
(umask 077; mkdir -p ~/.codex && touch ~/.codex/tollarch.env && chmod 600 ~/.codex/tollarch.env &&
  printf 'export TOLLARCH_API_KEY=%s\n' 'tla_...' > ~/.codex/tollarch.env)
```

新建 `~/.codex/tollarch.config.toml`。Responses 地址**带 `/v1`**。`auth` 自动读取密钥。

```toml
model = "gpt-5.4"
model_provider = "tollarch"
web_search = "disabled"

[model_providers.tollarch]
name = "Tollarch"
base_url = "https://ai.example.com/v1"
wire_api = "responses"

[model_providers.tollarch.auth]
command = "sh"
args = ["-c", ". \"$HOME/.codex/tollarch.env\" && printf %s \"$TOLLARCH_API_KEY\""]
```

若 `config.toml` 有旧的 `[profiles.tollarch]`，先移除该节。运行 `codex --profile tollarch`。

- **模型**　可选已授权的 OpenAI 或 Claude 模型。非 OpenAI 模型用本地上下文压缩。
- **400**　转为 Messages 时，`previous_response_id`、`conversation` 和后台模式在发送前被拒绝。
- **联网搜索**　当所选模型的全部线路都支持有界 Responses 联网搜索（如直连且已计价的 OpenAI/DeepSeek Responses 线路，受花费上限约束时自动限制次数），`tollarch setup codex` 会保留原生联网搜索；Claude、跨协议或未计价线路仍写入 `web_search = "disabled"`。手动配置出于安全默认关闭；直连已计价的 OpenAI/DeepSeek Responses 模型或无花费上限时，可设 `web_search = "live"` 开启。自动配置会保留你手动设置的选项。
- **模型列表**　`codex exec` 可能提示 `failed to refresh available models`，不影响调用。

</details>

<details markdown="1">
<summary markdown="block">

#### Cursor · HTTPS

</summary>

<a id="cursor"></a>

**需公网 HTTPS。** 请求经 Cursor 云端转发。只有内网地址时，先联系管理员。

1. **客户端接入** → **Cursor**。需要换模型时，点 **更改** → **默认模型**。
2. 还没有个人密钥时，点 **创建密钥并复制配置**。已有个人密钥可直接用。**完整密钥只显示一次，请勿分享配置。**
3. 在 Cursor 的 **Settings → Models** 里，按复制的配置逐项填写。

| Cursor | 从配置中取值 |
| --- | --- |
| **Override OpenAI Base URL** | 启用后填完整地址，已含 `/v1` |
| **OpenAI API Key** | 个人密钥 |
| **Model** | 启用同名模型 ID |

**测试可能收费。** 发一条短消息，在 **我的用量** 确认刚才的模型显示 **成功**。[查不到记录？](#验证接入)

</details>

<details markdown="1">
<summary markdown="block">

#### OpenCode · opencode.json

</summary>

<a id="opencode"></a>

运行 `tollarch setup opencode`，或将 **手动配置** 中的内容合并到 `~/.config/opencode/opencode.json`。

</details>

<details markdown="1">
<summary markdown="block">

#### Pi · models.json

</summary>

<a id="pi"></a>

运行 `tollarch setup pi`，或将 **手动配置** 中的供应商合并到 `~/.pi/agent/models.json`。在 Pi 中用 `/model` 选择模型。

</details>

<details markdown="1">
<summary markdown="block">

#### DeepSeek Harness（dsh）

</summary>

<a id="deepseek-harness"></a>

`dsh` 0.3.0 起可运行 `tollarch setup dsh`。选 **手动配置** 时，先用页面命令将密钥存入 `~/.dsh/.env`，再把配置追加到 `~/.dsh/cordis.patch.yml`。

</details>

<details markdown="1">
<summary markdown="block">

#### Gemini CLI

</summary>

<a id="gemini-cli-与-google-genai-sdk"></a>

运行 `tollarch setup gemini-cli`。手动配置时，在 `~/.gemini/.env` 中加入密钥和地址，**不加 `/v1beta`**。

```sh
GEMINI_API_KEY=tla_...
GOOGLE_GEMINI_BASE_URL=https://ai.example.com
```

将下列设置合并到 `~/.gemini/settings.json`。`chat-base` 去掉了无法转给非 Gemini 模型的 `topK` 和思考设置。

```json
{
  "security": { "auth": { "selectedType": "gemini-api-key" } },
  "model": { "name": "gemini-2.5-pro" },
  "modelConfigs": {
    "customAliases": {
      "chat-base": {
        "extends": "base",
        "modelConfig": { "generateContentConfig": { "temperature": 1, "topP": 0.95 } }
      }
    }
  }
}
```

仅在信任的文件夹中生效。目录内若有 `.env`，Gemini CLI 只读这一份环境变量文件。

</details>

</details>

<details markdown="1">
<summary markdown="block">

### SDK 与 curl

</summary>

将 `https://ai.example.com` 换成网关公开地址。使用 **客户端接入** 中兼容的模型 ID，在本机填入个人密钥。

<details markdown="1">
<summary markdown="block">

#### SDK 和 curl · 设置个人密钥

</summary>

<a id="sdk-key"></a>

同事直接调 API 时，点 **个人密钥** → **创建密钥** → 填名称 → **创建** → **复制密钥**。

在运行示例的终端中，将 `tla_...` 换成你自己的密钥。**不要把密钥发到聊天里或提交到仓库。**

```sh
export TOLLARCH_API_KEY="tla_..."
```

</details>

<details markdown="1">
<summary markdown="block">

#### OpenAI SDK

</summary>

<a id="openai-sdk-与-cursor"></a>

Chat Completions 和 Responses 的地址**带 `/v1`**。请求头用 `Authorization: Bearer tla_...`。

```sh
export OPENAI_BASE_URL="https://ai.example.com/v1"
export OPENAI_API_KEY="$TOLLARCH_API_KEY"
```

```python
import os
import httpx
from openai import OpenAI

client = OpenAI(
    base_url="https://ai.example.com/v1",
    api_key=os.environ["TOLLARCH_API_KEY"],
    max_retries=0,
    http_client=httpx.Client(follow_redirects=False),
)
reply = client.chat.completions.create(
    model="gpt-5.4",
    messages=[{"role": "user", "content": "Say hello in one sentence."}],
)
print(reply.choices[0].message.content)
```

</details>

<details markdown="1">
<summary markdown="block">

#### Anthropic SDK · Messages

</summary>

<a id="anthropic-sdk"></a>

Messages 地址**不加 `/v1`**。请求头用 `x-api-key: tla_...` 或 `Authorization: Bearer tla_...`。

```sh
export ANTHROPIC_BASE_URL="https://ai.example.com"
export ANTHROPIC_API_KEY="$TOLLARCH_API_KEY"
```

```python
import os
import httpx
from anthropic import Anthropic

client = Anthropic(
    base_url="https://ai.example.com",
    api_key=os.environ["TOLLARCH_API_KEY"],
    max_retries=0,
    http_client=httpx.Client(follow_redirects=False),
)
msg = client.messages.create(
    model="claude-sonnet-4-5",
    max_tokens=256,
    messages=[{"role": "user", "content": "Say hello in one sentence."}],
)
print(msg.content[0].text)
```

</details>

<details markdown="1">
<summary markdown="block">

#### Google GenAI SDK · Python

</summary>

<a id="google-genai-sdk"></a>

`google-genai` 中的 `base_url` **不加 `/v1beta`**，单独设 `api_version="v1beta"`。自定义模型缺少输出上限时，设 `max_output_tokens` 便于估算月度上限下的最高费用。

```python
import os
from google import genai
from google.genai import types

client = genai.Client(
    api_key=os.environ["TOLLARCH_API_KEY"],
    http_options=types.HttpOptions(
        base_url="https://ai.example.com",
        api_version="v1beta",
        client_args={"follow_redirects": False},
        retry_options=types.HttpRetryOptions(attempts=1),
    ),
)
resp = client.models.generate_content(
    model="gemini-2.5-pro",
    contents="Say hello in one sentence.",
    config=types.GenerateContentConfig(max_output_tokens=256),
)
print(resp.text)
```

</details>

<details markdown="1">
<summary markdown="block">

#### Gemini API · curl

</summary>

<a id="gemini-api"></a>

用 `x-goog-api-key: tla_...` 或 `Authorization: Bearer tla_...`。**密钥只放请求头。** 即使已有请求头，`?key=`（含空值和大小写变体）也会在认证前返回 400。

```sh
curl -q --max-redirs 0 --retry 0 -fsSL 'https://ai.example.com/v1beta/models/gemini-2.5-pro:generateContent' \
  -H "x-goog-api-key: $TOLLARCH_API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"contents":[{"role":"user","parts":[{"text":"Say hello in one sentence."}]}],"generationConfig":{"maxOutputTokens":256}}'
```

模型可用 `gemini-2.5-pro` 或指定供应商 `gemini/gemini-2.5-pro`。

- `GET /v1beta/models`
- `POST /v1beta/models/{model}:generateContent`
- `POST /v1beta/models/{model}:streamGenerateContent?alt=sse`
- `POST /v1beta/models/{model}:countTokens`

</details>

</details>

[接入供应商](connect-provider.zh-CN.md) · [上限与账单](limits-and-billing.zh-CN.md) · [路线图](../roadmap.zh-CN.md) · [English](member-setup.md)
