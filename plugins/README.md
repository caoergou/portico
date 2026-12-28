# Plugin manifests

Manifests that ship with Portico, one file per vendor or server, grouped by kind. Each one describes a vendor in the [manifest format](../docs/plugin-manifest.md).

**Status.** Model and web search manifests are part of the first release. Image generation and MCP server manifests are experimental and off by default.

| Kind | Folder | Examples |
|---|---|---|
| Model | [`model/`](model/) | [DeepSeek](model/deepseek.yaml), using the [models.dev](https://models.dev) catalog for models and list prices |
| Capability API | [`tool/`](tool/) | [Tavily search](tool/tavily.yaml), [Seedream image generation](tool/seedream.yaml) |
| MCP server | [`mcp/`](mcp/) | [Feishu docs](mcp/feishu-docs.yaml), with per-user OAuth |
| Skill | `skill/` | wanted |

## Rules

- Start the file with a comment that links the vendor's public endpoint and pricing pages, plus the date you read them.
- Public information only: no keys, tokens or internal URLs.
- For models, point at the models.dev catalog instead of copying model lists and prices by hand. If a model or price is missing, fix it upstream in [models.dev](https://github.com/anomalyco/models.dev) so everyone benefits.
- If the format cannot express something, say so in your pull request. That feedback is worth more than the file.

At startup the gateway loads every `*.yaml` and `*.yml` file under the directories listed in `plugin_dirs`. The demo configuration lists this folder. The self-host default does not, so add it to your own configuration to try a manifest there. Search, image generation and MCP routes also need `PORTICO_EXPERIMENTAL_CAPABILITY_HUB=true`. `make check-go` validates every manifest in this folder through the demo configuration.
