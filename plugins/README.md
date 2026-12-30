# Plugin manifests

Manifests that ship with Tollarch, one file per vendor or server, grouped by kind. Each one describes a vendor in the [manifest format](../docs/plugin-manifest.md).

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

## Check a manifest

The gateway reads `*.yaml` and `*.yml` files under `plugin_dirs` at startup. The demo configuration includes this folder. The default self-hosted configuration leaves it out. Check the bundled manifests from the repository root with the same command as `make check-go`.

```sh
TOLLARCH_MOCK_MCP_URL=http://127.0.0.1:9100/mcp go run ./cmd/tollarch-server validate -config examples/demo/tollarch.yaml
```

Look for `search-mock` marked `ready`. An entry marked `needs` lists the settings it still requires. Validation checks configuration. It does not confirm that a real provider accepts a request or charges the expected amount.

**Web search** works with the experimental switch off. To call `POST /v1/search`, configure a [search provider](../docs/plugin-manifest.md) and grant the caller `tool:web-search` or `*`. The image generation and MCP routes still require `TOLLARCH_EXPERIMENTAL_CAPABILITY_HUB=true`, including calls to search through MCP.

## Check a signed package

Use the [signed package instructions](../docs/api.md#plugins-and-subscription-reports) for a subscription report reader or a provider preset. The operator stages these packages under `TOLLARCH_EXTENSION_DIR` and configures the trusted public key. The Plugins page in a demo without a staged catalog offers a sample that stays in the browser tab.

- **Report reader** (`usage.read`). Install one entry. Confirm that no report is connected yet. Connect a synthetic report with 4 of 10 credits used and check that 6 remain. Disable the entry and check that the reading pauses. Disconnect the report before removing the entry.
- **[Provider preset](../docs/api.md#author-a-provider-preset)** (`inference`). Check the destination and terms. Installing the entry grants no model access. Verify the deployment reference and obtain the separate approval for the subscription. After disabling the entry, check that it cannot serve new calls.
