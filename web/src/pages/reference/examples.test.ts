import { spawnSync } from "node:child_process"
import { describe, expect, it } from "vitest"
import { availableModels, example, gateway, psQuote, type Protocol } from "./examples"

const base = "https://fixture.test"
const hostile = "ok' \"$HOME $(echo fired) `id`"

describe("member API examples", () => {
  it("uses the ready public ID, known protocols in server order, and no private fields", () => {
    const model = { id: "public", name: "Display", availability: "ready", client_protocols: ["gemini", "other", "openai-chat"] }
    expect(availableModels([{ ...model, availability: "failed" }, model, { ...model, client_protocols: ["constructor"] }]))
      .toEqual([{ id: "public", protocols: ["gemini", "openai-chat"], claude: false }])
    expect(availableModels({})).toBeNull()
    expect(availableModels([null])).toBeNull()
    expect(availableModels([{ ...model, client_protocols: "gemini" }])).toBeNull()
  })

  it("rejects credentials, non-HTTP schemes, query strings and command fragments", () => {
    for (const bad of ["http://a:b@b", "https://host/?key=bad", "https://host/x'bad", "//host", "file:///a", 3]) {
      expect(gateway(bad)).toBeNull()
    }
    expect(gateway("https://[::1]:8000/demo/")).toBe("https://[::1]:8000/demo")
    expect(gateway("http://localhost:8080")).toBe("http://localhost:8080")
  })

  const cases: [Protocol, string, string, string, string][] = [
    ["openai-chat", "/v1/chat/completions", "Authorization", "max_tokens", "chat.completions.create"],
    ["openai-responses", "/v1/responses", "Authorization", "max_output_tokens", "responses.create"],
    ["anthropic", "/v1/messages", "x-api-key", "max_tokens", "messages.create"],
    ["gemini", "/v1beta/models/team/text:generateContent", "x-goog-api-key", "maxOutputTokens", "generate_content"],
  ]
  it.each(cases)("uses the %s payload and header in all examples", (protocol, path, header, field, method) => {
    for (const format of ["curl", "powershell"] as const) {
      const snippet = example(base, protocol, "team/text", format, "Hello")
      for (const part of [base + path, header, "TOLLARCH_API_KEY", field]) expect(snippet).toContain(part)
      if (protocol === "anthropic") expect(snippet).toContain("anthropic-version")
      expect(snippet).not.toContain("?key=")
    }
    const sdk = example(base, protocol, "team/text", "python", hostile)
    expect(sdk).toContain('model="team/text"')
    expect(sdk).toContain('os.environ["TOLLARCH_API_KEY"]')
    expect(sdk).toContain(JSON.stringify(hostile))
    expect(sdk).toContain(method)
    if (protocol === "openai-chat") expect(sdk).toContain("max_tokens=256")
    if (protocol === "gemini") expect(sdk).toContain('"api_version": "v1beta"')
    if (protocol === "openai-responses") expect(sdk).toContain("store=False")
  })

  it("keeps quotes, shell expansion and markup inside the payload", () => {
    const text = hostile + "<img src=x>"
    const snippet = example(base, "openai-chat", hostile, "curl", text)
    const shell = "curl() { printf '%s' \"${!#}\"; }\n" + snippet
    const result = spawnSync("bash", ["-c", shell], { encoding: "utf8" })
    expect(JSON.parse(result.stdout)).toEqual({ model: hostile, messages: [{ role: "user", content: text }], max_tokens: 256 })
    expect(psQuote("d'Art’")).toBe("'d''Art’’'")
  })
})
