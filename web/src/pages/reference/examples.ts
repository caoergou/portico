export const protocols = {
  "openai-chat": { name: "OpenAI Chat Completions", path: "/v1/chat/completions" },
  "openai-responses": { name: "OpenAI Responses", path: "/v1/responses" },
  anthropic: { name: "Anthropic Messages", path: "/v1/messages" },
  gemini: { name: "Google Gemini", path: "/v1beta/models/{model}:generateContent" },
} as const
export type Protocol = keyof typeof protocols
export type Model = { id: string; protocols: Protocol[]; claude: boolean; fixed?: boolean }
export type Format = "curl" | "python" | "typescript" | "powershell"

export function gateway(value: unknown): string | null {
  if (typeof value !== "string" || !/^https?:\/\/[a-zA-Z0-9.:[\]-]+(\/[a-zA-Z0-9._~/-]*)?$/.test(value)) return null
  try {
    const url = new URL(value)
    return url.hostname ? value.replace(/\/+$/, "") : null
  } catch {
    return null
  }
}

// 判断是否为本机回环 HTTP 地址（开发与本地调试无需阻塞性明文警告）。
export function isLoopbackHttp(base: string): boolean {
  const parsed = URL.parse(base)
  if (!parsed || parsed.protocol !== "http:") return false
  return parsed.hostname === "localhost" || parsed.hostname === "127.0.0.1" || parsed.hostname === "[::1]" || parsed.hostname === "::1"
}

// Only the portal directory can vouch for the protocols currently available to this user.
export function availableModels(rows: unknown): Model[] | null {
  if (!Array.isArray(rows)) return null
  const models: Model[] = []
  for (const row of rows) {
    if (!row || typeof row.id !== "string" || !row.id.trim() || typeof row.availability !== "string") return null
    if (row.availability !== "ready" || row.client_protocols === undefined) continue
    if (!Array.isArray(row.client_protocols) || row.client_protocols.some((p: unknown) => typeof p !== "string")) return null
    const allowed = row.client_protocols.filter((p: string) => Object.hasOwn(protocols, p)) as Protocol[]
    if (allowed.length) models.push({ id: row.id, protocols: allowed, claude: row.claude_code === true, ...(row.fixed_name === true ? { fixed: true } : {}) })
  }
  return models
}

export const quote = (value: string) => "'" + value.replaceAll("'", "'\\''") + "'"
// PowerShell recognizes curly single quotes as string delimiters too.
export const psQuote = (value: string) => "'" + value.replace(/['‘’‚‛]/g, "$&$&") + "'"

export function endpoint(base: string, protocol: Protocol, model: string) {
  const path = model.split("/").map(encodeURIComponent).join("/")
  return base + protocols[protocol].path.replace("{model}", path)
}

function payload(protocol: Protocol, model: string, content: string) {
  const messages = [{ role: "user", content }]
  switch (protocol) {
    case "anthropic": return { model, messages, max_tokens: 256 }
    case "openai-chat": return { model, messages, max_tokens: 256 }
    case "openai-responses": return { model, input: content, max_output_tokens: 256 }
    case "gemini": return { contents: [{ role: "user", parts: [{ text: content }] }], generationConfig: { maxOutputTokens: 256 } }
  }
}

// Keep one short top-level field per line.
function pretty(body: object) {
  return "{\n" + Object.entries(body).map(([key, value]) => `  ${JSON.stringify(key)}: ${JSON.stringify(value)}`).join(",\n") + "\n}"
}

// The official clients follow redirects and retry by default. Turn both off so
// the key stays with this gateway and one run is one request.
function python(base: string, protocol: Protocol, model: string, prompt: string) {
  const key = 'api_key=os.environ["TOLLARCH_API_KEY"]'
  const name = `model=${JSON.stringify(model)}`
  const text = JSON.stringify(prompt)
  const messages = `messages=[{"role": "user", "content": ${text}}]`
  if (protocol === "gemini") return `# pip install google-genai
import os
from google import genai

client = genai.Client(
    ${key},
    http_options={
        "base_url": ${JSON.stringify(base)},
        "api_version": "v1beta",
        "client_args": {"follow_redirects": False},
        "retry_options": {"attempts": 1},
    },
)
reply = client.models.generate_content(
    ${name},
    contents=${text},
    config={"max_output_tokens": 256},
)
print(reply.text)`
  const [sdk, client, url] = protocol === "anthropic" ? ["anthropic", "Anthropic", base] : ["openai", "OpenAI", base + "/v1"]
  const [method, input, limit, output] = {
    anthropic: ["messages.create", messages, "max_tokens=256", "content[0].text"],
    "openai-chat": ["chat.completions.create", messages, "max_tokens=256", "choices[0].message.content"],
    "openai-responses": ["responses.create", `input=${text}`, "max_output_tokens=256,\n    store=False", "output_text"],
  }[protocol]
  return `# pip install ${sdk}
import os
import httpx
from ${sdk} import ${client}

client = ${client}(
    base_url=${JSON.stringify(url)},
    ${key},
    max_retries=0,
    http_client=httpx.Client(follow_redirects=False),
)
reply = client.${method}(
    ${name},
    ${input},
    ${limit},
)
print(reply.${output})`
}

export function example(base: string, protocol: Protocol, model: string, format: Format, prompt: string) {
  if (format === "python") return python(base, protocol, model, prompt)
  const url = endpoint(base, protocol, model)
  const data = payload(protocol, model, prompt)
  const header = protocol === "anthropic" ? "x-api-key" : protocol === "gemini" ? "x-goog-api-key" : "Authorization"
  const bearer = header === "Authorization" ? "Bearer " : ""
  const anthropic = protocol === "anthropic"
  if (format === "typescript") {
    // Native fetch makes one request. Reject redirects before sending credentials elsewhere.
    const body = pretty(protocol === "openai-responses" ? { ...data, store: false } : data)
    return `// Node.js 24: node example.mts
const key = process.env.TOLLARCH_API_KEY
if (!key) throw new Error("Set TOLLARCH_API_KEY")
const headers: Record<string, string> = {
  "Content-Type": "application/json",
  "${header}": ${bearer ? '"Bearer " + ' : ""}key,${anthropic ? '\n  "anthropic-version": "2023-06-01",' : ""}
}
const body = ${body}
const response = await fetch(${JSON.stringify(url)}, {
  method: "POST",
  redirect: "error",
  headers,
  body: JSON.stringify(body),
})
if (!response.ok) throw new Error("HTTP " + response.status)
console.log(await response.json())`
  }
  const body = pretty(data)
  if (format === "powershell") return `$headers = @{
  '${header}' = "${bearer}$env:TOLLARCH_API_KEY"${anthropic ? "\n  'anthropic-version' = '2023-06-01'" : ""}
}
$body = ${psQuote(body)}
Invoke-RestMethod ${psQuote(url)} -Method Post -Headers $headers -Body $body \`
  -ContentType 'application/json; charset=utf-8' -MaximumRedirection 0 -ErrorAction Stop`
  // -q skips ~/.curlrc, so curl neither follows a redirect nor retries.
  return [
    "curl -q " + quote(url),
    `-H "${header}: ${bearer}$TOLLARCH_API_KEY"`,
    ...(anthropic ? ["-H 'anthropic-version: 2023-06-01'"] : []),
    "-H 'Content-Type: application/json'",
    "--data " + quote(body),
  ].join(" \\\n  ")
}
