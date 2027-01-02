# Acknowledgments

Tollarch is a design built on other people's work. None of the projects below are affiliated with Tollarch or endorse it. We list them because we studied their code, docs or discussions and changed our design because of what we found. Thank you to their authors and communities.

## Provider, model and client icons

The portal bundles vendor, model family and client marks from [Lobe Icons](https://github.com/lobehub/lobe-icons), also used by Magpie. The [MIT license](web/public/provider-icons/LICENSE.txt) ships with the assets.

Additional supplier marks come from [models.dev’s provider catalog at the bundled revision](https://github.com/anomalyco/models.dev/tree/ab07b625f13090b0f9c77d846d073b86796082d9/providers). The [generator](scripts/generate_catalog_marks.py) rebuilds local SVG sprites from supported vector shapes. The [upstream MIT license](web/public/provider-icons/catalog/LICENSE.txt) accompanies the assets. Brand names and trademarks belong to their respective owners.

## Model catalog

The bundled catalog of providers, models and list prices is a trimmed copy of the data of [models.dev](https://github.com/anomalyco/models.dev), under the [MIT license](internal/catalog/LICENSE-models.dev.txt). [The snapshot](internal/catalog/models_dev_snapshot.json) names the date and the digest of its source, and `scripts/gen_catalog_snapshot.py` rebuilds it.

## IP locations

The approximate location of a command-line sign-in comes from the IPv4 data of [ip2region](https://github.com/lionsoul2014/ip2region) by Lion and contributors, bundled under the [Apache License 2.0 or MIT License](internal/iplocation/LICENSE-ip2region.txt). [`SOURCE`](internal/iplocation/SOURCE) names the revision, and `scripts/update_ip_locations.sh` replaces it.

## Recorded provider responses

Recorded Chat Completions and SSE stream fixtures for Moonshot, Alibaba Cloud Model Studio and DeepSeek under [`internal/model/testdata/`](internal/model/testdata/README.md) are adapted from the [Vercel AI SDK at revision `79d95b10`](https://github.com/vercel/ai/tree/79d95b1053bb2bead60a96c13a6d04ad849f217d/packages) (`packages/moonshotai`, `packages/alibaba`, `packages/deepseek`), Copyright 2023 Vercel, Inc., under the [Apache License 2.0](https://www.apache.org/licenses/LICENSE-2.0).

## Ideas we adopted directly

| Project | What we learned from it |
|---|---|
| [magpie](https://github.com/yetone/magpie) by yetone and contributors | Search vendors as plugins with ordered fallback, a single MCP router with tools on demand, a skill router, and one key limit shared by every capability. Magpie serves one person's agents. Tollarch asks what the same shape looks like for a whole company |
| [DeepSeek Harness](https://github.com/deepseek-ai/deepseek-harness) and [Cordis](https://github.com/cordiverse/cordis) by Shigma and contributors | "Everything is a plugin" with no privileged kernel. Services with declared dependencies, typed events whose dispatch mode is part of the contract, registrations that undo themselves, and configuration as layered patches |
| [Model Context Protocol](https://modelcontextprotocol.io) and the [MCP Registry](https://github.com/modelcontextprotocol/registry) | The tool protocol at our edge, and the rule that tool annotations are untrusted hints |
| [Agent Skills](https://agentskills.io) | The skill format our catalog distributes |
| [ToolHive](https://github.com/stacklok/toolhive) by Stacklok | Custody of per-user OAuth tokens, keyed by user and server and bound to their destination |
| [models.dev](https://models.dev) ([repo](https://github.com/anomalyco/models.dev)), used by opencode | An open catalog of models, providers and prices. Tollarch uses it as the source of model metadata and list prices, adopts its `provider/model` IDs and its split between model facts and provider serving, and follows its community model of one validated file per entry for plugin manifests |
| [OpenMeter](https://github.com/openmeterio/openmeter) | Features, entitlements and grants as a way to meter tokens, calls and images in one model |

## Projects that shaped our thinking

| Project | What we learned from it |
|---|---|
| [new-api](https://github.com/QuantumNous/new-api) | How much an LLM relay has to handle in production, and where a token-centric data model stops fitting |
| [LiteLLM](https://github.com/BerriAI/litellm) | The breadth of provider coverage and a shared price list for models and search |
| [Bifrost](https://github.com/maximhq/bifrost) | Plugin interfaces at several layers, per-user MCP auth, and a skills repository inside a gateway |
| [GoModel](https://github.com/ENTERPILOT/GoModel) | A compact Go gateway with a plugin API, showing how small the core can stay |
| [AxonHub](https://github.com/looplj/axonhub) | Enterprise sign-in and quota around a model gateway |
| [agentgateway](https://github.com/agentgateway/agentgateway) | Token exchange and MCP routing in a proxy |
| [mcp-gateway-registry](https://github.com/agentic-community/mcp-gateway-registry) | One registry for MCP servers, A2A agents and skills, with per-user outbound auth |
| [Archestra](https://github.com/archestra-ai/archestra) | Choosing an upstream account per caller and per tool, and accounting seat traffic apart from pay-as-you-go |
| [MetaMCP](https://github.com/metatool-ai/metamcp), [Obot](https://github.com/obot-platform/obot), [ContextForge](https://github.com/IBM/mcp-context-forge) | Virtual servers, curated tool sets, and admin-owned overrides of what a tool does |
| [Higress](https://github.com/alibaba/higress) and [HiMarket](https://github.com/higress-group/himarket) | WASM plugins inside a gateway, and an API marketplace around it |
| [E2B](https://github.com/e2b-dev/E2B), [OpenSandbox](https://github.com/alibaba/OpenSandbox), [agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox) | Sandboxes whose credentials are injected by an egress proxy outside the sandbox |

Vendor documentation from Tavily, Volcano Engine and Feishu Open Platform let us test the plugin manifest against real APIs.

If we described your project inaccurately, or you would like it removed, please [open an issue](https://github.com/caoergou/tollarch/issues/new).

## Contributors

Everyone who opens an issue, joins a discussion or sends a pull request is listed on the [contributors page](https://github.com/caoergou/tollarch/graphs/contributors). Design feedback counts as much as code.
