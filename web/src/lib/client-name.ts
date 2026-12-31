import type { useI18n } from "@/i18n"

// The names people know for the clients the gateway recognizes
// (IdentifyClient in internal/access). Any other value is shown as it is. The
// search in My usage reads a name as its value with spaces for the hyphens.
export const names: Record<string, string> = {
  "claude-code": "Claude Code", codex: "Codex", cursor: "Cursor", "anthropic-sdk": "Anthropic SDK", "openai-sdk": "OpenAI SDK", curl: "curl",
  "gemini-cli": "Gemini CLI", opencode: "OpenCode", pi: "Pi", "deepseek-harness": "DeepSeek Harness",
}

const knownClient = (client: string) => names[client] ?? client

// "other" sent a name nobody knows, "none" sent no name at all.
export function clientName(client: string, t: ReturnType<typeof useI18n>["t"], version = "") {
  if (client === "other") return t("client.other")
  if (client === "none") return t("client.none")
  return [knownClient(client), version].filter(Boolean).join(" ")
}

// The gateway could not tell which client it was, or did not record it.
export const unknownClient = (client?: string) => !client || client === "other" || client === "none"

// For a place without a label, where "not provided" would say nothing.
export const namesClient = (client?: string): client is string => !unknownClient(client) || client === "other"

// The client as one part of such a line; empty when there is nothing to say.
export const clientPart = (client: string | undefined, t: ReturnType<typeof useI18n>["t"], version?: string) =>
  namesClient(client) ? clientName(client, t, version) : ""
