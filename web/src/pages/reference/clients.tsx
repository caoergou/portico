import { CodeXml } from "lucide-react"
import { type Model, type Protocol } from "./examples"

export const clients = ["claude", "codex", "gemini-cli", "opencode", "pi", "dsh", "cursor"] as const
export type SetupClient = typeof clients[number]
// The keys page also labels keys last used by a script or an SDK.
export type Client = SetupClient | "curl"
export const names: Record<Client, string> = {
  claude: "Claude Code",
  codex: "Codex",
  "gemini-cli": "Gemini CLI",
  opencode: "OpenCode",
  pi: "Pi",
  dsh: "DeepSeek Harness (dsh)",
  cursor: "Cursor",
  curl: "API",
}
export const required: Record<SetupClient, Protocol> = {
  claude: "anthropic",
  codex: "openai-responses",
  "gemini-cli": "gemini",
  opencode: "openai-chat",
  pi: "openai-responses",
  dsh: "openai-chat",
  cursor: "openai-chat",
}

export function compatible(client: SetupClient, model: Model) {
  return model.protocols.includes(required[client])
}

function ClientGlyph({ client }: { client: Exclude<Client, "claude" | "codex"> }) {
  switch (client) {
    case "gemini-cli":
      return (
        <svg viewBox="0 0 24 24" className="size-4" aria-hidden="true">
          <path
            d="M12 2.25c0 5.38-4.37 9.75-9.75 9.75 5.38 0 9.75 4.37 9.75 9.75 0-5.38 4.37-9.75 9.75-9.75-5.38 0-9.75-4.37-9.75-9.75Z"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.75"
            strokeLinejoin="round"
          />
        </svg>
      )
    case "pi":
      return (
        <svg viewBox="0 0 24 24" className="size-4" aria-hidden="true">
          <rect x="3" y="3" width="18" height="18" rx="4.5" fill="none" stroke="currentColor" strokeWidth="1.6" />
          <path
            d="M7.25 9.25h9.5M10.25 9.25v6.5M14.25 9.25v4.75a1.5 1.5 0 0 0 2.25 1.3"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.75"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </svg>
      )
    case "cursor":
      return (
        <svg viewBox="0 0 24 24" className="size-4" aria-hidden="true">
          <path
            d="M12 2.5 20.2 7.25v9.5L12 21.5 3.8 16.75v-9.5L12 2.5Z"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.65"
            strokeLinejoin="round"
          />
          <path
            d="M3.8 7.25 12 12l8.2-4.75M12 12v9.5"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.5"
            strokeLinejoin="round"
          />
          <path d="m12 12 5.6 2.1-2.4 1.1-1.1 2.4L12 12Z" fill="currentColor" />
        </svg>
      )
    case "opencode":
      return (
        <svg viewBox="0 0 24 24" className="size-4" aria-hidden="true">
          <path
            d="M14.75 5.2A7.5 7.5 0 1 0 14.75 18.8"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.75"
            strokeLinecap="round"
          />
          <path
            d="m14.25 8.75 3.5 3.25-3.5 3.25"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.75"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
          <circle cx="10" cy="12" r="1.4" fill="currentColor" />
        </svg>
      )
    case "dsh":
      return (
        <svg viewBox="0 0 24 24" className="size-4" aria-hidden="true">
          <path
            d="M3 16c2.2 0 3.6-1.4 5.2-3.4 1.5-1.9 2.9-3.8 3.8-6.4.9 2.6 2.3 4.5 3.8 6.4 1.6 2 3 3.4 5.2 3.4"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.75"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
          <path
            d="M7.2 6C9.1 6 11 7.4 12 9.2 13 7.4 14.9 6 16.8 6"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.75"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
          <path
            d="M4.5 19.25c2.5 1 5 1 7.5 0 2.5 1 5 1 7.5 0"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.6"
            strokeLinecap="round"
          />
        </svg>
      )
    case "curl":
      return <CodeXml className="size-4" aria-hidden="true" />
  }
}

export function ClientIcon({ client }: { client: Client }) {
  return (
    <span role="img" className="inline-flex shrink-0 items-center" title={names[client]} aria-label={names[client]}>
      {client === "claude" || client === "codex" ? (
        <img className="size-4" alt="" src={`/client-icons/${client}.svg`} />
      ) : (
        <ClientGlyph client={client} />
      )}
    </span>
  )
}
