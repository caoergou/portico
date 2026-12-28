import { LOCALES, localizedRecord, pickLocale, translate } from "@/i18n"
import type { MessageKey } from "@/i18n/en"
import { catalogRate, suggestedRate, validModel } from "./account"
import type { Model, Preset, PresetRegion } from "./contract"

export type CatalogModel = Model & {
  family?: string; release_date?: string; last_updated?: string; catalog_status?: string; ubiquity?: number
}

export const MODEL_TYPES = ["chat", "decision", "embedding", "rerank", "image", "audio"] as const
export type CatalogModelType = (typeof MODEL_TYPES)[number]

const QWEN_ALIASES = ["阿里云百炼", "百炼", "通义", "通义千问", "千问", "阿里", "阿里云", "dashscope", "bailian", "aliyun", "alibaba", "tongyi", "qwq"] as const

// Fallback maps strictly for catalog sprite IDs (e.g. "alibaba", "alibaba-cn")
// and bare-ID callers without a Preset object. Live presets export display_names,
// aliases, and first_party_stems directly from internal/provider SSOT.
const FALLBACK_NAME_KEYS: Record<string, MessageKey> = {
  qwen: "vendors.presetName.qwen", alibaba: "vendors.presetName.qwen", "alibaba-cn": "vendors.presetName.qwen",
  volcengine: "vendors.presetName.volcengine", zhipuai: "vendors.presetName.zhipuai",
  "siliconflow-cn": "vendors.presetName.siliconflow-cn", siliconflow: "vendors.presetName.siliconflow",
  qianfan: "vendors.presetName.qianfan", "tencent-tokenhub": "vendors.presetName.tencent-tokenhub",
  "moonshotai-cn": "vendors.presetName.moonshotai-cn", moonshotai: "vendors.presetName.moonshotai",
  "minimax-cn": "vendors.presetName.minimax-cn", minimax: "vendors.presetName.minimax",
}
const FALLBACK_REGION_KEYS: Record<string, MessageKey> = {
  "cn-beijing.maas.aliyuncs.com": "vendors.regionLabel.beijing", "ap-southeast-1.maas.aliyuncs.com": "vendors.regionLabel.apSoutheast1",
  "Bailian China": "vendors.regionLabel.bailianChina", "Bailian Global": "vendors.regionLabel.bailianGlobal",
  "Coding Plan China": "vendors.regionLabel.codingPlanChina", "Coding Plan Global": "vendors.regionLabel.codingPlanGlobal",
  "MaAS Workspace Beijing": "vendors.regionLabel.maasBeijing", "MaAS Workspace Singapore": "vendors.regionLabel.maasSingapore",
  China: "vendors.regionLabel.china", Global: "vendors.regionLabel.global", global: "vendors.regionLabel.globalLower",
  Standard: "vendors.regionLabel.standard", "Coding Plan": "vendors.regionLabel.codingPlan",
  Guangzhou: "vendors.regionLabel.guangzhou", Singapore: "vendors.regionLabel.singapore",
  "Guangzhou Token Plan": "vendors.regionLabel.guangzhouToken", "Singapore Token Plan": "vendors.regionLabel.singaporeToken",
}
const FALLBACK_ALIASES: Record<string, readonly string[]> = {
  qwen: QWEN_ALIASES, alibaba: QWEN_ALIASES, "alibaba-cn": QWEN_ALIASES,
  volcengine: ["火山方舟", "火山", "火山引擎", "豆包", "字节", "字节跳动", "doubao", "ark", "bytedance", "volces", "seed"],
  zhipuai: ["智谱", "智谱 AI", "智谱清言", "清言", "glm", "chatglm", "bigmodel", "zhipu", "zai"],
  "siliconflow-cn": ["硅基流动", "硅基", "siliconflow", "siliconcloud"], siliconflow: ["硅基流动", "硅基", "siliconflow", "siliconcloud"],
  qianfan: ["百度智能云千帆", "百度", "千帆", "文心", "文心一言", "ernie", "baidu", "baidubce"],
  "tencent-tokenhub": ["腾讯云", "腾讯", "混元", "hunyuan", "tencent", "tokenhub"],
  "moonshotai-cn": ["月之暗面", "暗面", "moonshot", "kimi"], moonshotai: ["月之暗面", "暗面", "moonshot", "kimi"],
  "minimax-cn": ["稀宇", "稀宇科技", "海螺", "minimax", "hailuo", "abab"], minimax: ["稀宇", "稀宇科技", "海螺", "minimax", "hailuo", "abab"],
  deepseek: ["深度求索", "deepseek"], openai: ["openai", "chatgpt", "gpt"], anthropic: ["anthropic", "claude"],
  gemini: ["谷歌", "google", "gemini", "aistudio"], "google-vertex": ["谷歌云", "vertex", "gcp", "google cloud"],
  "amazon-bedrock": ["亚马逊", "aws", "bedrock", "amazon"], azure: ["微软", "azure", "microsoft", "foundry"],
  openrouter: ["openrouter"], xai: ["xai", "grok"], mistral: ["mistral", "codestral"], groq: ["groq"], togetherai: ["together"],
}
const FALLBACK_FIRST_PARTY_STEMS: Record<string, readonly string[]> = {
  qwen: ["qwen", "qwq"], openai: ["gpt", "o1", "o3", "o4", "codex"], azure: ["gpt", "o1", "o3", "o4", "codex"],
  anthropic: ["claude"], deepseek: ["deepseek"], gemini: ["gemini"], "google-vertex": ["gemini"],
  zhipuai: ["glm", "chatglm"], volcengine: ["doubao", "seed"], "moonshotai-cn": ["kimi", "moonshot"],
  moonshotai: ["kimi", "moonshot"], "minimax-cn": ["minimax"], minimax: ["minimax"],
  "tencent-tokenhub": ["hy", "hunyuan"], mistral: ["mistral", "codestral", "ministral", "magistral"], xai: ["grok"],
}
export const FLAGSHIP_ECOSYSTEMS = ["claude", "gpt", "gemini", "deepseek", "qwen", "glm", "kimi", "minimax", "grok", "mistral", "llama", "step", "command"]
const NON_CHAT_SLUG_RE = /(?:^|[-_/.\s])(?:embed|embedding|embeddings|rerank|reranker|text2vec|bge|gte|jina-embeddings|voyage|tts|asr|whisper|paraformer|cosyvoice|sensevoice|sambert|wanx\d*|wan2\.\d+|z-image|flux|dall-e|imagen|cogview\d*|cogvideo\d*|stable-diffusion|sdxl|kolors|kling|seedream|seedance|sora|vl-ocr|paddleocr|omni-moderation|text-moderation|llama-guard)(?:$|[-_/.\s\d])/i
const NON_CHAT_CJK_RE = /向量|重排|语音合成|语音识别|文生图|文生视频|图像生成/
const DECISION_SLUG_RE = /(?:^|[-_/.\s])(?:decision|rubric|judge)(?:$|[-_/.\s\d])/i
const RERANK_SLUG_RE = /(?:^|[-_/.\s])(?:rerank|reranker|bge-reranker)(?:$|[-_/.\s\d])/i
const EMBED_SLUG_RE = /(?:^|[-_/.\s])(?:embed|embedding|embeddings|text2vec|bge|gte|jina-embeddings|voyage)(?:$|[-_/.\s\d])/i
const AUDIO_SLUG_RE = /(?:^|[-_/.\s])(?:tts|asr|whisper|paraformer|cosyvoice|sensevoice|sambert)(?:$|[-_/.\s\d])/i
const IMAGE_SLUG_RE = /(?:^|[-_/.\s])(?:gpt-image|wanx\d*|wan2\.\d+|z-image|flux|dall-e|imagen|cogview\d*|cogvideo\d*|stable-diffusion|sdxl|kolors|kling|seedream|seedance|sora)(?:$|[-_/.\s\d])/i
const PARAM_SIZE_RE = /(?:^|[-_/.])(?:r?\d+(?:\.\d+)?b|a\d+b|\d+x\d+b|\d+k)(?=$|[-_/.])/i
const PARAM_SIZE_GLOBAL_RE = /(?:^|[-_/.])(?:r?\d+(?:\.\d+)?b|a\d+b|\d+x\d+b|\d+k)(?=$|[-_/.])/gi
const NICHE_VARIANT_RE = /(?:character|roleplay|-rp-|-mt(?:-|$)|translate|deep-research|doc-turbo|:tee$|-highspeed$|-ultraspeed$|-prime$|-economy$|-vl(?:-|$)|-omni(?:-|$)|healthcare)/i

export function presetDisplayName(preset: Preset, preference?: string): string {
  if (preset.display_names && Object.keys(preset.display_names).length > 0) {
    return localizedRecord(preset.display_names, preset.name, preference)
  }
  return providerDisplayName(preset.id, preset.name, preference)
}

export const providerDisplayName = (id: string, fallbackName: string, preference?: string, displayNames?: Record<string, string>): string =>
  displayNames && Object.keys(displayNames).length > 0
    ? localizedRecord(displayNames, fallbackName, preference)
    : FALLBACK_NAME_KEYS[id]
      ? translate(pickLocale([preference]), FALLBACK_NAME_KEYS[id])
      : fallbackName

export function regionDisplayName(region: PresetRegion, preference?: string): string {
  if (region.display_names && Object.keys(region.display_names).length > 0) {
    return localizedRecord(region.display_names, region.name, preference)
  }
  return localizeRegionLabel(region.name, preference)
}

export const localizeRegionLabel = (label: string, preference?: string): string =>
  FALLBACK_REGION_KEYS[label] ? translate(pickLocale([preference]), FALLBACK_REGION_KEYS[label]) : label

export function matchesProviderIdOrName(
  id: string,
  fallbackName: string,
  query: string,
  preference?: string,
  ssot?: Pick<Preset, "display_names" | "aliases">,
): boolean {
  const q = query.trim().toLowerCase()
  if (!q) return true
  const key = FALLBACK_NAME_KEYS[id]
  const dictLabels = key ? Object.values(LOCALES).map((dict) => dict[key] ?? "") : []
  const ssotNames = ssot?.display_names ? Object.values(ssot.display_names) : []
  const ssotAliases = ssot?.aliases ?? FALLBACK_ALIASES[id] ?? []
  const corpus = [
    id,
    fallbackName,
    providerDisplayName(id, fallbackName, preference, ssot?.display_names),
    ...ssotNames,
    ...dictLabels,
    ...ssotAliases,
  ].join(" ").toLowerCase()
  return q.split(/\s+/).every((token) => corpus.includes(token))
}

export const matchesProviderQuery = (preset: Preset, query: string, preference?: string): boolean =>
  matchesProviderIdOrName(preset.id, preset.name, query, preference, preset)

export function classifyModelType(m: CatalogModel): CatalogModelType {
  const declared = (m.model_type ?? "").trim().toLowerCase()
  if ((MODEL_TYPES as readonly string[]).includes(declared)) return declared as CatalogModelType
  const outputs = (m.modalities?.output ?? []).map((v) => String(v).trim().toLowerCase())
  const text = `${m.id} ${m.name ?? ""} ${m.family ?? ""}`
  if (DECISION_SLUG_RE.test(text)) return "decision"
  if (RERANK_SLUG_RE.test(text) || /重排/.test(text)) return "rerank"
  if (EMBED_SLUG_RE.test(text) || /向量/.test(text)) return "embedding"
  if (AUDIO_SLUG_RE.test(text) || /语音合成|语音识别/.test(text) || (outputs.length > 0 && !outputs.includes("text") && outputs.includes("audio"))) return "audio"
  if (IMAGE_SLUG_RE.test(text) || /文生图|文生视频|图像生成/.test(text) || (outputs.length > 0 && !outputs.includes("text") && (outputs.includes("image") || outputs.includes("video")))) return "image"
  return "chat"
}

export function isChatCapableModel(m: CatalogModel): boolean {
  const declared = (m.model_type ?? "").trim().toLowerCase()
  if (declared && (MODEL_TYPES as readonly string[]).includes(declared)) {
    return declared === "chat" || declared === "decision"
  }
  const inputs = m.modalities?.input, outputs = m.modalities?.output
  if (Array.isArray(inputs) && inputs.length > 0 && !inputs.includes("text")) return false
  if (Array.isArray(outputs) && outputs.length > 0 && !outputs.some((v) => typeof v === "string" && v.trim().toLowerCase() === "text")) return false
  const text = `${m.id} ${m.name ?? ""} ${m.family ?? ""}`
  return !NON_CHAT_SLUG_RE.test(text) && !NON_CHAT_CJK_RE.test(text)
}

// An option or a region can follow the date: "flash-0115:tee".
function parseDateSuffix(rawId: string) {
  const id = rawId.trim().toLowerCase(), option = /(?:[:@][^/@:]+)+$/.exec(id)?.[0] ?? ""
  const found = dateSuffix(id.slice(0, id.length - option.length))
  return found && { ...found, base: found.base + option, latest: found.base + "-latest" + option }
}

function dateSuffix(id: string): { base: string; dateKey: string; fullYear: boolean } | null {
  const iso = /^(.*)-(20\d{2})-(\d{2})-(\d{2})$/.exec(id)
  if (iso?.[1]) return { base: iso[1], dateKey: iso[2] + iso[3] + iso[4], fullYear: true }
  const ymd8 = /^(.*)-(20\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01]))$/.exec(id)
  if (ymd8?.[1]) return { base: ymd8[1], dateKey: ymd8[2], fullYear: true }
  const my = /^(.*)-(0[1-9]|1[0-2])-(20\d{2})$/.exec(id)
  if (my?.[1]) return { base: my[1], dateKey: my[3] + my[2], fullYear: true }
  const ymd6 = /^(.*)-(2[3-9](?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01]))$/.exec(id)
  if (ymd6?.[1]) return { base: ymd6[1], dateKey: "20" + ymd6[2], fullYear: false }
  const md4 = /^(.*)-((?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])|2[3-9](?:0[1-9]|1[0-2]))$/.exec(id)
  return md4?.[1] ? { base: md4[1], dateKey: md4[2], fullYear: false } : null
}

// "-0115" names no year. The release date does; without one it is no evidence.
function snapshotOf(m: CatalogModel) {
  const found = parseDateSuffix(m.id)
  if (!found || !/^[01]/.test(found.dateKey)) return found
  return m.release_date ? { ...found, dateKey: m.release_date.slice(0, 4) + found.dateKey } : null
}

/** `siblings` are the models of `allIds`. Their release dates give a month and day its year. */
export function isDatedSnapshot(m: CatalogModel, allIds?: ReadonlySet<string>, siblings?: ReadonlyMap<string, CatalogModel>): boolean {
  const parsed = parseDateSuffix(m.id)
  if (!parsed) return false
  if (!allIds || allIds.size === 0) return !m.is_latest_snapshot && parsed.fullYear
  if (allIds.has(parsed.base) || allIds.has(parsed.latest)) return true
  if (m.is_latest_snapshot) return false
  const own = m.id.trim().toLowerCase()
  const dated = (id: string, model?: CatalogModel) => siblings ? model && snapshotOf(model) : parseDateSuffix(id)
  const mine = dated(m.id, m)
  if (!mine) return false
  for (const other of allIds) {
    if (other === own) continue
    const sib = dated(other, siblings?.get(other))
    if (sib && sib.base === mine.base && sib.dateKey.length === mine.dateKey.length && sib.dateKey > mine.dateKey) return true
  }
  return false
}

const stripSlugPrefix = (id: string) => {
  const lower = id.trim().toLowerCase().replace(/^~/, ""), idx = lower.lastIndexOf("/")
  return idx >= 0 ? lower.slice(idx + 1) : lower
}

export function parseGenerationVersion(m: CatalogModel): [number, number, number] {
  let slug = stripSlugPrefix(m.id)
  const snap = parseDateSuffix(slug)
  if (snap) slug = snap.base
  slug = slug.replace(PARAM_SIZE_GLOBAL_RE, "")
  const match = /(?:^|[-_/.a-z])(\d{1,2})(?:[.-](\d{1,2}))?(o)?/i.exec(slug)
  if (!match) return [0, 0, slug.includes("latest") ? 1 : 0]
  const major = Number(match[1])
  if (major > 15) return [0, 0, 0]
  const rawMinor = match[2] ? Number(match[2]) : 0
  return [major, rawMinor < 20 ? rawMinor : 0, match[3] ? 5 : 0]
}

export function ecosystemStem(m: CatalogModel): string {
  const slug = stripSlugPrefix(m.id), fam = (m.family ?? "").trim().toLowerCase()
  for (const stem of ["qwq", "qwen", "claude", "gpt", "o1", "o3", "o4", "codex", "gemini", "deepseek", "glm", "doubao", "seed", "kimi", "minimax", "hunyuan", "hy", "grok", "codestral", "magistral", "ministral", "mistral", "llama", "nova", "step", "command"]) {
    if (slug.startsWith(stem) || fam.startsWith(stem)) return ["o1", "o3", "o4", "codex"].includes(stem) ? "gpt" : stem === "seed" ? "doubao" : stem === "hy" ? "hunyuan" : stem
  }
  return fam.split("-")[0] || slug.split(/[-_.0-9]/)[0] || slug
}

export const ROLES = ["flagship", "workhorse", "coding", "fast", "reasoning"] as const
export type Role = (typeof ROLES)[number]
function classifyRole(m: CatalogModel): Role {
  const tag = `${stripSlugPrefix(m.id)} ${(m.family ?? "").toLowerCase()}`
  if (/(?:^|[-_.\s])(?:qwq|r1|reasoner|thinking|o1|o3|o4|magistral)(?:$|[-_.\s\d])/.test(tag)) return "reasoning"
  if (/(?:^|[-_.\s])(?:coder|codex|codestral|code)(?:$|[-_.\s])/.test(tag)) return "coding"
  if (/(?:^|[-_.\s])(?:flash|mini|haiku|turbo|lite|nano|air|micro|small)(?:$|[-_.\s\d])/.test(tag)) return "fast"
  if (/(?:^|[-_.\s])(?:max|opus|pro|ultra|premier|large)(?:$|[-_.\s\d])/.test(tag)) return "flagship"
  if (/(?:^|[-_.\s])(?:plus|sonnet|medium|chat)(?:$|[-_.\s\d])/.test(tag)) return "workhorse"
  const output = m.output_per_mtok ?? 0
  return output >= 10 ? "flagship" : output > 0 && output <= 1 ? "fast" : "workhorse"
}

export function compareVersion(a: CatalogModel, b: CatalogModel): number {
  const va = parseGenerationVersion(a), vb = parseGenerationVersion(b)
  for (let i = 0; i < 3; i++) if (va[i] !== vb[i]) return vb[i] - va[i]
  return 0
}

const generationDate = (m: CatalogModel) => m.release_date || m.last_updated || ""

function compareGeneration(a: CatalogModel, b: CatalogModel) {
  const version = compareVersion(a, b)
  if (version) return version
  if (Boolean(a.is_latest_snapshot) !== Boolean(b.is_latest_snapshot)) return (b.is_latest_snapshot ? 1 : 0) - (a.is_latest_snapshot ? 1 : 0)
  return generationDate(b).localeCompare(generationDate(a))
}

// Price and recommendation rank do not identify a product line. Keep the
// words of the ID, including unfamiliar names, and remove release markers.
// Words of a purpose or a size name no product: "rerank" of two makers is two lines.
const NO_PRODUCT_RE = /^(?:(?:text|tts|asr|embed|embeddings?|rerank(?:er)?|image|video|audio|speech|chat|model|multilingual|english|small|large|lite|mini|pro|fast|light)(?:-|$))*$/
function generationLine(m: CatalogModel) {
  const path = m.id.trim().toLowerCase().replace(/^~/, "").split("/")
  const slug = path.at(-1)!.replace(/@default$/, "").replace("@", "-")
  const base = parseDateSuffix(slug)?.base ?? slug
  const line = base.replace(/(?:^|-)(?:preview|latest)(?=[-_.:]|$)/g, "")
    .replace(/v?\d+(?:[.-]\d+)*(?=[-_.:]|$)/g, "").replace(/[-_.]+/g, "-").replace(/^-|-(?=:|$)/g, "")
  return path.length > 1 && NO_PRODUCT_RE.test(line) ? path.at(-2) + "/" + line : line
}

function generationKind(m: CatalogModel) {
  const type = classifyModelType(m)
  if (type !== "chat") return type
  // Some catalogs describe audio and moderation endpoints as chat.
  return stripSlugPrefix(m.id).match(/(?:^|-)(audio|moderation)(?:-|$)/)?.[1] ?? type
}

export function earlierModels(models: CatalogModel[]) {
  const newest = new Map<string, string>()
  const lines = new Map<string, { kind: string; members: CatalogModel[] }>()
  const earlier = new Set<string>()
  for (const m of models) {
    if (m.retired) continue
    const kind = generationKind(m) + (m.gateway_supported === false ? ":unsupported" : "")
    const date = m.release_date || ""
    if (date > (newest.get(kind) ?? "")) newest.set(kind, date)
    const key = kind + ":" + generationLine(m)
    const line = lines.get(key) ?? { kind, members: [] }
    line.members.push(m)
    lines.set(key, line)
  }
  for (const { kind, members } of lines.values()) {
    const latest = newest.get(kind)
    const cutoff = latest && String(Number(latest.slice(0, 4)) - 1) + latest.slice(4)
    // Compare numbered releases with one another first. An unnumbered name
    // can only be compared by date, never by treating it as version zero.
    // "…-latest" is no release: it leads to the newest one, which stays open.
    const rolling = (m: CatalogModel) => /-latest(?:[:@]|$)/i.test(m.id) && !parseGenerationVersion(m)[0]
    let best: CatalogModel | undefined
    let lineDate = "", aliasDate = "", bestDate = ""
    const snapshots = new Map<string, string>()
    for (const m of members) {
      const date = m.release_date ?? ""
      const snapshot = snapshotOf(m)
      if (snapshot && snapshot.dateKey > (snapshots.get(snapshot.base) ?? "")) snapshots.set(snapshot.base, snapshot.dateKey)
      if (rolling(m)) continue // its date says nothing about the numbered releases
      if (date > lineDate) lineDate = date
      if (!parseGenerationVersion(m)[0]) {
        if (date > aliasDate) aliasDate = date
      } else if (!best || compareVersion(m, best) < 0) {
        best = m
        bestDate = date
      } else if (compareVersion(m, best) === 0 && date > bestDate) bestDate = date
    }
    for (const m of members) {
      const date = m.release_date
      const numbered = !!parseGenerationVersion(m)[0]
      const snapshot = snapshotOf(m), newer = snapshot && snapshots.get(snapshot.base)!
      if (!date && !numbered) continue
      const reached = date && rolling(m) && date > lineDate ? date : lineDate
      if (date && cutoff && reached < cutoff.slice(0, reached.length)) earlier.add(m.id)
      else if (rolling(m)) continue
      else if (numbered && best && compareVersion(m, best) > 0) earlier.add(m.id)
      // A catalog can give two dated versions the same release date.
      else if (newer && newer.length === snapshot.dateKey.length && newer > snapshot.dateKey) earlier.add(m.id)
      else if (date && (numbered ? date < bestDate || date < aliasDate : date < lineDate)) earlier.add(m.id)
    }
  }
  return earlier
}

function candidateQuality(a: CatalogModel, b: CatalogModel): number {
  const generation = compareGeneration(a, b)
  if (generation) return generation
  const sizeDiff = (PARAM_SIZE_RE.test(a.id) ? 1 : 0) - (PARAM_SIZE_RE.test(b.id) ? 1 : 0)
  if (sizeDiff) return sizeDiff
  const nicheDiff = (NICHE_VARIANT_RE.test(a.id) ? 1 : 0) - (NICHE_VARIANT_RE.test(b.id) ? 1 : 0)
  if (nicheDiff) return nicheDiff
  if ((a.ubiquity ?? 0) !== (b.ubiquity ?? 0)) return (b.ubiquity ?? 0) - (a.ubiquity ?? 0)
  if (Boolean(a.tool_call) !== Boolean(b.tool_call)) return (b.tool_call ? 1 : 0) - (a.tool_call ? 1 : 0)
  if ((a.context ?? 0) !== (b.context ?? 0)) return (b.context ?? 0) - (a.context ?? 0)
  return a.id.localeCompare(b.id)
}

function firstPartyStemsFor(preset?: Preset): readonly string[] | undefined {
  if (!preset) return undefined
  if (preset.first_party_stems && preset.first_party_stems.length > 0) return preset.first_party_stems
  return FALLBACK_FIRST_PARTY_STEMS[preset.id]
}

export function isFirstPartyModel(m: CatalogModel, preset?: Preset): boolean {
  const stems = firstPartyStemsFor(preset)
  if (!stems) return false
  const slug = stripSlugPrefix(m.id), fam = (m.family ?? "").toLowerCase()
  return stems.some((stem) => slug.startsWith(stem.toLowerCase()) || fam.startsWith(stem.toLowerCase()))
}

export const hasPrice = (m: CatalogModel) => {
  const rate = suggestedRate(m) ?? catalogRate(m)
  return rate.input_microdollars_per_1m != null && rate.output_microdollars_per_1m != null
}
export const hasLimits = (m: CatalogModel) => (m.context ?? 0) > 0 || (m.max_output ?? 0) > 0

const inputPrice = (m: CatalogModel) => (suggestedRate(m) ?? catalogRate(m)).input_microdollars_per_1m ?? Infinity

/**
 * The recommended models of a whole catalog, each with the reason. Models already
 * added take part like any other, so adding one never promotes a runner-up.
 */
export function recommendModels(models: CatalogModel[], preset?: Preset): Map<string, Role> {
  const allIds = new Set(models.map((m) => m.id.trim().toLowerCase()))
  // A resold copy ("reseller/model") steps back when the provider lists the model itself.
  const resold = (m: CatalogModel) => m.id.includes("/") && allIds.has(stripSlugPrefix(m.id))
  const byId = new Map(models.map((m) => [m.id.trim().toLowerCase(), m]))
  // A dated version gives way to the undated name, unless it was released later:
  // the undated name does not always move on to the newest version.
  const superseded = (m: CatalogModel) => {
    if (!isDatedSnapshot(m, allIds, byId)) return false
    const undated = byId.get(parseDateSuffix(m.id)?.base ?? "")
    return !(undated?.release_date && m.release_date && m.release_date > undated.release_date)
  }
  const active = models.filter((m) => {
    const lifecycle = m.catalog_status ?? m.status
    return validModel(m.id) && !resold(m) && !m.retired && lifecycle !== "retired" && lifecycle !== "deprecated" && lifecycle !== "alpha" &&
      m.gateway_supported !== false && hasPrice(m) && hasLimits(m) && isChatCapableModel(m) && !superseded(m)
  })
  const clean = active.filter((m) => !NICHE_VARIANT_RE.test(m.id))
  const pool = clean.length >= 2 ? clean : active
  const ownAll = pool.filter((m) => isFirstPartyModel(m, preset))
  const ownNamed = ownAll.filter((m) => !PARAM_SIZE_RE.test(m.id))
  const own = ownNamed.length >= 3 ? ownNamed : ownAll
  if (own.length > 0) {
    const best = new Map<Role, CatalogModel>()
    for (const m of own) {
      const role = classifyRole(m), prev = best.get(role)
      if (!prev || candidateQuality(m, prev) < 0) best.set(role, m)
    }
    // "Low cost" is a claim about price, so it has to hold.
    const low = best.get("fast")
    const others = [best.get("flagship"), best.get("workhorse")].filter((m) => m !== undefined)
    if (low && others.some((m) => inputPrice(m) < inputPrice(low))) best.delete("fast")
    return new Map(ROLES.flatMap((role) => best.has(role) ? [[best.get(role)!.id, role] as const] : []))
  }
  // One model stands for each family: the newest generation, then its main line
  // rather than a small or sized variant that merely came out later.
  const standsFor = (a: CatalogModel, b: CatalogModel) => {
    const va = parseGenerationVersion(a), vb = parseGenerationVersion(b)
    return vb[0] - va[0] || vb[1] - va[1] || Number(PARAM_SIZE_RE.test(a.id)) - Number(PARAM_SIZE_RE.test(b.id)) ||
      ROLES.indexOf(classifyRole(a)) - ROLES.indexOf(classifyRole(b)) || candidateQuality(a, b)
  }
  const byEcosystem = new Map<string, CatalogModel[]>()
  for (const m of pool) {
    const stem = ecosystemStem(m)
    byEcosystem.set(stem, [...(byEcosystem.get(stem) ?? []), m])
  }
  return new Map([...byEcosystem].map(([stem, items]) => {
    const rank = FLAGSHIP_ECOSYSTEMS.indexOf(stem)
    return {
      best: items.sort(standsFor)[0],
      score: Math.max(...items.map((m) => m.ubiquity ?? 0)) * 10 + (rank >= 0 ? (FLAGSHIP_ECOSYSTEMS.length - rank) * 8 : 0),
    }
  }).sort((a, b) => b.score - a.score).slice(0, 6).map(({ best }) => [best.id, classifyRole(best)] as const))
}
