# 供应商与客户端

[English](providers-and-clients.md)

[路线图](roadmap.zh-CN.md)区分当前源码和待验收的能力。接入定时任务时，先准备[独立的服务账号](guide/member-setup.zh-CN.md)。

## 先看客户端，再选模型

Claude Code 使用 Anthropic Messages，Codex 使用 OpenAI Responses，Gemini CLI 使用原生 Gemini 接口。网关也支持 Chat Completions。协议之间可以转换的内容取决于目标模型和请求参数。先试一条文本请求，再验证工具调用、流式输出和历史消息。若请求无法转换，查看该模型接受的格式和替代方案。

需要分析录屏或其他视频时，见下文“发送视频”。

**`tollarch setup` 直接配好的客户端**：Claude Code、Codex CLI、OpenCode、Pi、Gemini CLI、DeepSeek Harness（`dsh`）。Codex 需要 0.118 或更高版本，`dsh` 需要 0.3.0 或更高版本。

**提供可复制配置的客户端**：Cherry Studio、Open WebUI、Dify、Cline、Roo Code，以及 OpenAI、Anthropic、Gemini 的 SDK。Cursor 的请求从它自己的服务器发出，所以 Tollarch 需要一个公网可达的 HTTPS 地址。

## 发送视频

能理解视频的模型会用文字回答关于视频的问题。视频生成是另一类任务。

1. 在控制台打开**模型与额度**。标着「能读……视频」的模型可以接收视频。
2. 选择一个模型。**视频输入**一栏按可用的 API 格式给出示例，并显示最近一次视频测试的结果。
3. 按示例把视频以 base64 数据放进请求，或填写视频的公网地址。

| API 格式 | 视频放在请求里 | 视频在公网地址 |
|---|---|---|
| Chat Completions | `video_url`，地址写成 `data:video/mp4;base64,…` | `video_url`，直接写地址 |
| Anthropic Messages | `video` 内容块，`source` 为 `base64` | `video` 内容块，`source` 为 `url` |
| Gemini | `inlineData`，类型为视频 | `fileData`，写明视频类型和地址 |

- **大小**：放在请求里的视频最大 8 MiB。更大的视频请用公网地址，上限由供应商决定。
- **公网地址**：由供应商打开，Tollarch 不下载。地址必须是公网可以打开、不含用户名的 `http` 或 `https` 链接。带签名的链接（例如 S3 或 OSS 的）也算公网链接，Tollarch 会原样转发所有链接。内网地址和指向内网的名称会被拒绝，例如 `storage.internal`、`minio.default.svc` 或 `10.0.0.1.nip.io`。Tollarch 不查询 DNS，因此无法发现指向内网地址的公网域名。并非每个供应商都能打开链接：Moonshot 只接受数据和它自己的文件，Gemini 的文档写的是 YouTube 地址。
- **已上传的文件**：Tollarch 不接受供应商文件的 ID，因为所有成员共用同一个供应商账号。
- **时长与文件类型**：Tollarch 不限制时长，接受所有视频类型。能否读取由供应商决定，视频越长费用越高。
- **格式**：Tollarch 不会把视频转换到另一种 API 格式，请使用模型页面列出的格式。Responses 请求里的视频会被拒绝。
- **放在图片字段里的视频**：有些供应商接受这种写法。无论地址怎么写，它都需要视频权限，并遵守同样的限制。既没有写明类型、内容也不是图片的数据按视频处理，未开启视频时会被拒绝。图片字段里的链接按图片处理，因为 Tollarch 不打开链接。
- **选项**：供应商自己的选项会原样发送，例如 `fps` 或 Gemini 的 `videoMetadata`。
- **花费上限**：供应商按时长收费，费用在请求前无法算出。成员有花费上限时，Tollarch 先按模型最大输入的费用预留额度，回答完成后按实际费用计入，所以额度所剩不多时视频可能被拒绝。这些成员在模型页面只看到 Tollarch 知道价格和最大输入长度的 API 格式；一个都没有时会拒绝视频，筛选时页面会说明。如果一段视频所需的额度超过整个上限，等待重置没有用：页面会说明，报错会写出所需金额。Tollarch 按文本价格计算预留额度；如果模型的音频单价更高，带声音的视频最终费用可能超过预留额度，但始终按实际费用计入。
- **隐私**：护栏只检查请求里的文字，不检查画面和声音。链接里含有密钥或命中自定义规则时，请求会被拒绝，因为改动过的链接无法打开。S3、Google Cloud Storage 或 OSS 签名链接里的密钥 ID 不算密钥。链接里的个人信息会原样发送。Tollarch 不保存视频。

管理员需要知道：

- **开启或关闭视频**：在**模型**中打开一个模型，进入某个供应商的**设置**，在**允许的输入**中勾选**视频**。图片和视频分别设置。
- **新添加的模型**：默认接受文本；供应商的模型列表或模型目录写明支持图片或视频时，也接受对应的输入。两处都没有写明输入类型时，Tollarch 不设限制。
- **测试**：**视频输入**测试会发送一段 6 秒、依次出现三种颜色的视频，并核对回答。供应商可能收费。
- **不知道最大输入长度的模型**：Tollarch 从供应商的模型列表或模型目录读取这个长度。读不到时，如需让有花费上限的成员向它发送视频，用 `PUT /admin/api/limits/models/{model}` 把这个模型设为不计入额度（[API 参考](api.md)）。此后它的花费不受任何额度限制。
- **内存**：视频比文本占用更多内存，见[视频需要的内存](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/README.zh-CN.md#视频需要的内存)。

## 接入供应商

**有预设的供应商**：OpenAI、Anthropic、Google Gemini、DeepSeek、阿里云百炼（按量、Coding 套餐、专属空间）、火山方舟及其 Coding 套餐、智谱、月之暗面 Kimi、MiniMax、百度千帆、腾讯云 TokenHub、硅基流动、魔搭 ModelScope、无问芯穹、阶跃星辰、NVIDIA NIM、Fireworks AI、Cerebras、Cohere、OpenRouter、Mistral、Groq、SambaNova、Nebius、Together、xAI、Azure OpenAI、AWS Bedrock、Google Vertex AI。

**自建端点**：可以填入地址来配置兼容 OpenAI 接口的端点，例如 vLLM。认出是 LiteLLM、New-API、Ollama、SGLang 或 GPUStack 时，会尝试补充读取它们各自的模型信息。

另外还有：`POST /v1/decisions`（是非、多选、量表三种结构化判定）、每家供应商独立的出站代理，以及把网关与控制台分开部署的角色（`--role=all|proxy|admin`）。详见[接口参考](api.md)。
