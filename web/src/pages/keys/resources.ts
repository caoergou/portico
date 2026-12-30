import { quote } from "../reference/examples"
import { validPath } from "./data"

export type Tool = { name: string; allowed: boolean; held?: boolean; group?: string }
export type Resource = {
  kind: "tool" | "mcp" | "skill"; id: string; name: string; plugin: string; available: boolean; entitled: boolean
  credential?: string; connected?: boolean; description?: string; tools?: Tool[]
  request?: { status: string; reason?: string; note?: string }
}

export function resources(rows: unknown): Resource[] | null {
  if (!Array.isArray(rows)) return null
  const result = []
  for (const r of rows) {
    if (!r || typeof r.kind !== "string") return null
    if (!["tool", "mcp", "skill"].includes(r.kind)) continue
    if (typeof r.id !== "string" || !r.id || typeof r.name !== "string" ||
      (r.kind !== "tool" && !validPath(r.plugin)) ||
      typeof r.entitled !== "boolean" || typeof r.available !== "boolean") return null
    if (r.tools && (!Array.isArray(r.tools) || r.tools.some((tool: Tool) =>
      typeof tool?.name !== "string" || typeof tool.allowed !== "boolean" ||
      (tool.group !== undefined && typeof tool.group !== "string") ||
      (tool.held !== undefined && typeof tool.held !== "boolean")))) return null
    // The manifest of a server or skill may leave its name empty.
    if (r.available || r.entitled) result.push((r.kind === "tool" || r.name.trim() ? r : { ...r, name: r.plugin }) as Resource)
  }
  return result
}

export function canUseMCP(r: Resource) {
  if (!r.entitled || !r.available) return false
  if (r.kind === "skill") return true
  if (r.kind === "tool") return ["web-search", "image-generation"].includes(r.name)
  return (r.credential === "per_user_oauth" && r.connected === false) ||
    !!r.tools?.some((tool) => tool.allowed && !tool.held)
}

export function status(r: Resource) {
  if (!r.available) return "unavailableTool"
  if (!r.entitled) return r.request?.status === "pending" ? "pending" : "access"
  if (r.credential === "per_user_oauth") return r.connected === true ? "saved" : r.connected === false ? "account" : "unknown"
  return "ready"
}

export const mcpClients = ["claude", "codex", "cursor"] as const

export function mcpSetup(base: string, client: typeof mcpClients[number]) {
  const url = base + "/mcp"
  const headers = { Authorization: "Bearer YOUR_TOLLARCH_API_KEY" }
  switch (client) {
    case "claude": return `claude mcp add --transport http --scope user tollarch ${quote(url)} \\\n  --header "Authorization: Bearer $TOLLARCH_API_KEY"`
    case "cursor": return JSON.stringify({ mcpServers: { tollarch: { url, headers } } }, null, 2)
    case "codex": return `[mcp_servers.tollarch]\nurl = ${JSON.stringify(url)}\nbearer_token_env_var = "TOLLARCH_API_KEY"`
  }
}

export function skillInstall(base: string) {
  return `(
  script=$(mktemp) && trap 'rm -f "$script"' EXIT &&
  curl -q --max-redirs 0 --retry 0 -fsSL ${quote(base + "/v1/skills/pull.sh")} -o "$script" &&
  TOLLARCH_API_KEY="$TOLLARCH_API_KEY" sh "$script"
)`
}

export function safeLink(value: string) {
  if (!/^https?:\/\//i.test(value)) return null
  try {
    const url = new URL(value)
    return url.username || url.password ? null : url.href
  } catch {
    return null
  }
}
