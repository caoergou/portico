import { expect, it } from "vitest"
import { canUseMCP, mcpClients, mcpSetup, resources, safeLink, skillInstall, status, type Resource } from "./resources"

const server: Resource = {
  kind: "mcp", id: "mcp:docs", name: "Docs", plugin: "docs", available: true, entitled: true,
  tools: [{ name: "Read", allowed: true }],
}

it("respects entitlement, unavailable tools, held actions and missing token state", () => {
  expect(canUseMCP(server)).toBe(true)
  expect(canUseMCP({ ...server, available: false })).toBe(false)
  expect(canUseMCP({ ...server, tools: [{ name: "Write", allowed: true, held: true }] })).toBe(false)
  expect(canUseMCP({ ...server, entitled: false })).toBe(false)
  expect(status({ ...server, credential: "per_user_oauth" })).toBe("unknown")
  expect(status({ ...server, credential: "per_user_oauth", connected: false })).toBe("account")
  expect(status({ ...server, credential: "per_user_oauth", connected: true })).toBe("saved")
  expect(resources([{ ...server, plugin: ".." }])).toBeNull()
  expect(resources([{ ...server, tools: [{}] }])).toBeNull()
  expect(resources([server, { kind: "model" }])).toEqual([server])
})

it("only makes web URLs with no embedded credentials clickable", () => {
  expect(safeLink("javascript:alert(1)")).toBeNull()
  expect(safeLink("data:image/svg+xml;base64,example")).toBeNull()
  expect(safeLink("https://user:secret@fixture.test")).toBeNull()
  expect(safeLink("https://fixture.test/a")).toBe("https://fixture.test/a")
})

it("offers MCP and skill examples without credentials in URLs", () => {
  const base = "https://fixture.test"
  for (const client of mcpClients) {
    const snippet = mcpSetup(base, client)
    expect(snippet).toContain(base + "/mcp")
    expect(snippet).toContain("TOLLARCH_API_KEY")
    expect(snippet).not.toContain("?")
  }
  expect(skillInstall(base)).toContain("curl -q --max-redirs 0 --retry 0 -fsSL")
  expect(skillInstall(base)).toContain(base + "/v1/skills/pull.sh")
})
