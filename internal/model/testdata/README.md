# Recorded Provider Fixtures

Recorded OpenAI-compatible Chat Completions responses (`.json`) and Server-Sent Events streams (`.sse`) for Moonshot (Kimi), Alibaba Cloud Model Studio (Qwen / DashScope) and DeepSeek, plus deterministic translated golden outputs under `golden/`.

## Provenance and Licence (`INV-20`)

Fixtures adapted from the [Vercel AI SDK (`vercel/ai`) at commit `79d95b1053bb2bead60a96c13a6d04ad849f217d`](https://github.com/vercel/ai/tree/79d95b1053bb2bead60a96c13a6d04ad849f217d/packages), Copyright 2023 Vercel, Inc., licensed under the [Apache License, Version 2.0](https://www.apache.org/licenses/LICENSE-2.0):

- `moonshot/text.json` — `packages/moonshotai/src/__fixtures__/moonshotai-text.json`
- `moonshot/reasoning_cached.json` — `packages/moonshotai/src/__fixtures__/moonshotai-reasoning.json` (top-level `usage.cached_tokens` + `message.reasoning_content`)
- `moonshot/stream_reasoning.sse` — `packages/moonshotai/src/__fixtures__/moonshotai-stream.chunks.txt`
- `moonshot/stream_choice_usage.sse` — `packages/moonshotai/src/__fixtures__/moonshotai-stream-choice-usage.chunks.txt` (`choices[0].usage` without top-level `usage`)
- `moonshot/stream_usage_precedence.sse` — `packages/moonshotai/src/__fixtures__/moonshotai-stream-usage-precedence.chunks.txt` (`choices[0].usage` followed by top-level `usage`)
- `moonshot/stream_tool_call.sse` — `packages/moonshotai/src/__fixtures__/moonshotai-tool-call.chunks.txt`
- `moonshot/stream_no_usage.sse` — `moonshotai-stream-choice-usage.chunks.txt` with `usage` omitted on the terminal chunk to guard `INV-03` unknown settlement
- `alibaba/stream_reasoning.sse` — `packages/alibaba/src/__fixtures__/alibaba-reasoning.chunks.txt` (middle token deltas elided)
- `alibaba/stream_tool_call.sse` — `packages/alibaba/src/__fixtures__/alibaba-tool-call.chunks.txt`
- `deepseek/reasoning.json` — `packages/deepseek/src/chat/__fixtures__/deepseek-reasoning.json`
- `deepseek/reasoning_tool_cached.json` — `packages/deepseek/src/chat/__fixtures__/deepseek-tool-call.json` (`prompt_cache_hit_tokens` + `prompt_tokens_details.cached_tokens` + `reasoning_content` + `tool_calls`)
- `deepseek/stream_reasoning_tool_cached.sse` — `packages/deepseek/src/chat/__fixtures__/deepseek-tool-call.chunks.txt`

Fixtures grounded in official Alibaba Cloud Model Studio documentation (read 2026-12-18) and `packages/alibaba/src/alibaba-chat-language-model.test.ts` (`vercel/ai`, Apache-2.0):

- `alibaba/explicit_cache_write.json` — explicit context-cache creation response (`prompt_tokens_details.cache_creation_input_tokens`, `cache_type: "ephemeral"`, `cache_creation.ephemeral_5m_input_tokens`) from [Explicit cache](https://www.alibabacloud.com/help/en/model-studio/explicit-cache-qwen4) and [Context Cache](https://help.aliyun.com/en/model-studio/context-cache)
- `alibaba/stream_explicit_cache_qwen4.sse` — Qwen4 explicit context-cache SSE stream where `prompt_tokens_details` carries both `cache_write_tokens` and `cache_creation_input_tokens` alongside `cache_type: "ephemeral"` and `cache_creation`, from [Explicit cache](https://www.alibabacloud.com/help/en/model-studio/explicit-cache-qwen4) and [OpenAI-compatible Chat](https://www.alibabacloud.com/help/en/model-studio/qwen-api-via-openai-chat-completions)
- `alibaba/implicit_cache_hit.json` — implicit context-cache hit response (`prompt_tokens_details.cached_tokens` without `cache_type` or `cache_creation_input_tokens`) from [Context Cache](https://help.aliyun.com/en/model-studio/context-cache)

## Updating Golden Snapshots

Regenerate `golden/*.golden.json` only in a behavior change through the test switch documented in `internal/model/provider_golden_test.go`:

```sh
go test ./internal/model -run TestProviderRecordedGoldenFixtures -update-golden
```
