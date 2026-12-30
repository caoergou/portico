# Providers and clients

[简体中文](providers-and-clients.zh-CN.md)

The [roadmap](roadmap.md) distinguishes current source behavior and planned changes. For scheduled jobs, start with [a separate service account](guide/member-setup.md).

## Match the client to the model

Claude Code uses Anthropic Messages, Codex uses OpenAI Responses, and Gemini CLI uses native Gemini. Tollarch also supports Chat Completions. Translation depends on model capabilities and request parameters. Start with text, then test tools, streaming, and history. If translation fails, check the formats the model accepts and the suggested alternatives.

To ask about a screen recording or another clip, see [Send a video](#send-a-video).

**Clients set up by `tollarch setup`:** Claude Code, Codex CLI, OpenCode, Pi, Gemini CLI and DeepSeek Harness (`dsh`). Codex needs version 0.118 or later, `dsh` 0.3.0 or later.

**Clients with a configuration to copy:** Cherry Studio, Open WebUI, Dify, Cline, Roo Code, and the OpenAI, Anthropic and Gemini SDKs. Cursor sends requests from its own servers, so it needs a Tollarch address that is reachable from the internet over HTTPS.

## Send a video

A model that understands video answers a question about a clip with text. Video generation is a separate task.

1. In the console, open **Models & limits**. You can send a clip to a model that reads video.
2. Select a model. **Video input** shows an example for each API format that works, and the result of the last video test.
3. Put the clip into the request as base64 data, as in the example, or give its web address.

| API format | A clip in the request | A clip at a web address |
|---|---|---|
| Chat Completions | `video_url` with a `data:video/mp4;base64,…` address | `video_url` with the address |
| Anthropic Messages | a `video` block with a `base64` source | a `video` block with a `url` source |
| Gemini | `inlineData` with a video type | `fileData` with a video type and the address |

- **Size.** A clip in the request can have up to 8 MiB. For a larger one, use a web address; the provider sets the limit.
- **Web address.** The provider opens it, not Tollarch. It has to be an `http` or `https` address that is open to everyone and holds no user name. A signed link, such as one from S3 or OSS, is open to everyone who has it, and Tollarch sends every link as you wrote it. Tollarch refuses addresses in private networks and names that lead there, such as `storage.internal`, `minio.default.svc` or `10.0.0.1.nip.io`. It does not ask DNS, so it cannot tell when a public name leads to a private address. Not every provider opens links: Moonshot takes only data and its own files, and Gemini documents YouTube addresses.
- **Uploaded files.** Tollarch refuses the ID of a file that was uploaded to a provider, because all members share the account there.
- **Length and file type.** Tollarch sets no limit on the length and accepts every video type. The provider decides what it can read. A longer clip costs more.
- **Format.** Tollarch does not translate a clip to another API format. Use one that the page of the model shows. A clip in a Responses request is refused.
- **Video in the field of a picture.** Some providers take a video there. It needs the permission for video and follows the same limits, however its address is written. Data that says neither its type nor shows the bytes of a picture counts as video, and is refused where video is off. A link in the field of a picture counts as a picture, because Tollarch does not open it.
- **Options.** Tollarch sends options of the provider beside the clip unchanged, such as `fps` or Gemini's `videoMetadata`.
- **Spending limits.** Providers bill a clip by its length, so its cost is not known before the request. For a member with a spending limit, Tollarch sets aside the price of the longest input of the model until the answer is complete, and then counts the real cost. A clip can therefore be refused while a small part of the limit is left. On the page of the model, such a member sees only the API formats for which Tollarch knows the price and the longest input; without one, it refuses the clip, and the filter says so. When one clip needs more than the whole limit, waiting does not help: the page says so, and the error names the amount. Tollarch counts with the price of text. Where a model charges more for sound, a clip with sound can cost more than the amount set aside. The real cost counts in any case.
- **Privacy.** Guardrails check the text of the request, not the pictures or the sound. A link with a key or a match of your own patterns in it is refused, because a changed link does not open. The key ID that a signed link of S3, Google Cloud Storage or OSS names is no secret. Personal data in a link is sent as it is. Tollarch does not store the clip.

For administrators:

- **Turn video on or off.** Open a model under **Models**, then **Settings** of a provider, and tick **Video** under **Allowed inputs**. Pictures and video are separate.
- **New models.** A model that you add accepts text, and pictures and video when the model list of the provider or the catalog names them. When neither names any input, Tollarch sets no restriction.
- **Test it.** The **Video input** test sends a clip of six seconds with three colors and compares the answer with them. The provider may charge for it.
- **A model without a known longest input.** Tollarch reads it from the model list of the provider or from the catalog. To let members with a spending limit send video to a model without one, exclude that model from all limits with `PUT /admin/api/limits/models/{model}` ([API reference](api.md)). Its cost then has no limit.
- **Memory.** Video needs more memory than text: see [Memory for video](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/README.md#memory-for-video).

## Connect a provider

**Providers with a preset:** OpenAI, Anthropic, Google Gemini, DeepSeek, Alibaba Cloud Model Studio (pay-as-you-go, Coding Plan and MaaS), Volcengine Ark and its Coding Plan, Zhipu, Moonshot (Kimi), MiniMax, Baidu Qianfan, Tencent TokenHub, SiliconFlow, ModelScope, Infini-AI, StepFun, NVIDIA NIM, Fireworks AI, Cerebras, Cohere, OpenRouter, Mistral, Groq, SambaNova, Nebius, Together, xAI, Azure OpenAI, AWS Bedrock and Google Vertex AI.

**Your own endpoints:** you can configure an endpoint that speaks the OpenAI API by entering its address, for example vLLM. When Tollarch recognizes LiteLLM, New-API, Ollama, SGLang or GPUStack behind it, it tries to read their own model information as well.

Also included: `POST /v1/decisions` for yes/no, multiple-choice and rubric answers, a separate outbound proxy per provider, and roles (`--role=all|proxy|admin`) for running the gateway and the console apart. See the [API reference](api.md).
