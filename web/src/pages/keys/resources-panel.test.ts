import { createElement as h, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { Details } from "./details"
import { ManagedServices } from "./managed-services"
import { resources, type Resource } from "./resources"
import { Resources } from "./tools"

const server = {
  kind: "mcp", id: "mcp:docs", name: "Team docs", plugin: "docs", available: true, entitled: true,
  credential: "per_user_oauth", connected: false,
  tools: [
    { name: "get_doc", allowed: true, group: "read" },
    { name: "create_note", allowed: false, group: "write" },
    { name: "delete_note", allowed: true, held: true, group: "write" },
  ],
} as const
const docs: Resource = { ...server, tools: [...server.tools] }
const noop = () => undefined
function render(node: ReactElement) {
  return renderToStaticMarkup(h(I18nProvider, { children: node }))
}
function details(changes: Partial<Resource> = {}) {
  return render(h(Details, { item: { ...docs, ...changes }, refresh: noop, onDraft: noop, trial: { text: "", onChange: noop } }))
}
function list(...capabilities: Resource[]) {
  const profile = { principal: { user: "member" }, public_url: "https://gateway.test", capabilities }
  return render(h(Resources, { profile, page: "member-connect", search: "tab=mcp", refresh: noop }))
}
function rows(html: string) {
  return (html.match(/<li\b.*?<\/li>/g) ?? []).map(row => row.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ").trim())
}
afterEach(() => vi.unstubAllGlobals())

it("names the server's tools and ties only allowed tools to the personal token", () => {
  const panel = details()
  expect(panel).toMatch(/<h2\b[^>]*>Tools<\/h2>/)
  expect(panel).toContain('type="password"')
  expect(rows(panel)[0]).toBe("get_doc After you add your token")
  expect(rows(panel)[2]).toBe("delete_note Paused")
  expect(rows(details({ connected: true }))[0]).toBe("get_doc Available")
  expect(rows(details({ connected: undefined }))[0]).toBe("get_doc Status unknown")
  expect(rows(details({ credential: "org", connected: undefined }))[0]).toBe("get_doc Available")
  expect(details({ tools: [] })).not.toContain(">Tools<")
})

it("explains a denied tool with a copyable request for the administrator, without a server request form", () => {
  for (const connected of [false, true, undefined]) {
    const panel = details({ connected })
    expect(rows(panel)[1]).toMatch(/create_note.*write.*administrator.*Copy request/)
    expect(panel).toContain('aria-label="Copy request for create_note"')
    expect(panel.match(/>Copy request</g)).toHaveLength(1)
    expect(panel).not.toContain("Request access")
  }
  expect(rows(details({ tools: [{ name: "custom", allowed: false }] }))[0]).toMatch(/custom.*administrator.*Copy request/)
  const hostile = { ...docs, tools: [{ name: "custom", allowed: false, group: "<img>" }] }
  expect(details(hostile)).toContain("&lt;img&gt;")
  expect(resources([{ ...hostile, tools: [{ name: "custom", allowed: false, group: {} }] }])).toBeNull()
})

it("keeps whole-server requests separate and never offers a second application while pending", () => {
  const access = details({ entitled: false })
  expect(access).toContain("Request access")
  expect(access).not.toMatch(/get_doc|Copy request|Save token/)
  const pending = details({ entitled: false, request: { status: "pending", reason: "Write docs" } })
  expect(pending).toContain("Write docs")
  expect(pending).not.toContain("<form")
})

it("marks actions separately from read-only statuses within the same panel-opening row", () => {
  const html = list(docs, { ...docs, id: "mcp:other", entitled: false })
  expect(html.match(/aria-haspopup="dialog"/g)).toHaveLength(2)
  expect(rows(html)).toEqual(["Team docs MCP server Add token", "Team docs MCP server Request access"])
  expect(html).not.toContain("rounded-full")
  expect(list({ ...docs, connected: true })).toContain("Token saved")
  expect(list({ ...docs, entitled: false, request: { status: "pending" } })).toContain("Pending")
})

it("uses the same disclosure cue for MCP, skills and managed services", () => {
  const skill: Resource = { kind: "skill", id: "skill:test", name: "Notes", plugin: "test", available: true, entitled: true }
  const html = list(docs, skill) + render(h(ManagedServices))
  const summaries = html.match(/<summary\b.*?<\/summary>/g) ?? []
  expect(summaries).toHaveLength(3)
  const cues = summaries.map(summary => summary.replace(/ data-testid="[^"]*"/, "").replace(/MCP setup|Install skills|My service accounts/, ""))
  expect(new Set(cues).size).toBe(1)
})

it("marks the row expanded when an old plugin link opens its tool", () => {
  const one: Resource = { kind: "skill", id: "skill:skill-one", name: "Skill one", plugin: "skill-one", available: true, entitled: true }
  const two: Resource = { ...one, id: "skill:skill-two", name: "Skill two", plugin: "skill-two" }
  const profile = { principal: { user: "member" }, public_url: "https://gateway.test", capabilities: [one, two] }
  for (const [search, expanded] of [["open=skill-one", "true"], ["open=skill:skill-one", "true"], ["open=", "false"]]) {
    const html = render(h(Resources, { profile, page: "member-connect", search, refresh: noop }))
    expect(html.match(/<button[^>]*data-tool="skill:skill-one"[^>]*>/)?.[0]).toContain(`aria-expanded="${expanded}"`)
    expect(html.match(/<button[^>]*data-tool="skill:skill-two"[^>]*>/)?.[0]).toContain('aria-expanded="false"')
  }
  expect(render(h(Resources, { profile, page: "member-connect", search: "open=skill-one", refresh: noop }))).toContain("Skill one")
})

it("keeps a tool row with no plugin closed when the panel is closed", () => {
  const tool: Resource = { kind: "tool", id: "tool:web-search", name: "web-search", plugin: "", available: false, entitled: true }
  const profile = { principal: { user: "member" }, public_url: "https://gateway.test", capabilities: [tool] }
  const html = render(h(Resources, { profile, page: "member-connect", search: "open=", refresh: noop }))
  expect(html.match(/<button[^>]*data-tool="tool:web-search"[^>]*>/)?.[0]).toContain('aria-expanded="false"')
})

it("explains a missing token and denied access in Chinese", () => {
  vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
  const [allowed, denied] = rows(details())
  expect(allowed).toContain("添加令牌后可用")
  expect(denied).toMatch(/write.*管理员.*复制申请/)
})

it("says the token field clears when saving, in English and Chinese", () => {
  const english = details()
  expect(english).toContain('<p class="text-muted-foreground">For safety, the token field is cleared as soon as you press “Save token”. If saving fails, paste it again.</p>')
  expect(english).toContain('<span class="block">Personal access token</span>')
  vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
  const chinese = details()
  expect(chinese).toContain('<p class="text-muted-foreground">为安全起见，点“保存令牌”后，输入框里的令牌会立即清空；如果保存失败，请重新粘贴。</p>')
  expect(chinese).toContain('<span class="block">个人访问令牌</span>')
})
