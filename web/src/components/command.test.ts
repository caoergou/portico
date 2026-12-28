import { describe, expect, it } from "vitest"
import { en } from "@/i18n/en"
import { zhCN } from "@/i18n/zh-CN"
import { PAGES } from "@/lib/routes"
import { commandGroups, commandItems, destinations } from "./command-data"

function find(admin: boolean, q: string) {
  return destinations(admin, q, x => x === "people" ? "成员" : x, x => x).map(r => r.path)
}

function findActions(admin: boolean, q: string) {
  return commandItems(admin, q, x => x, x => x, x => x).map(r => ({ id: r.id, path: r.path, category: r.category }))
}

describe("command palette", () => {
  it.each([false, true])("shows the CLI in suggestions and searches only when offered (admin=%s)", admin => {
    const paths = (query: string, available: boolean) =>
      commandGroups(admin, query, commandItems(admin, query, id => id, id => id, id => id, available))
        .flatMap(group => group.items.map(item => item.path))
    expect(paths("", false)).not.toContain("/cli")
    expect(paths("", false)).toContain("/connect/tools")
    for (const query of ["cli", "terminal", "命令行", "/cli"]) {
      expect(paths(query, true)).toContain("/cli")
      expect(paths(query, false)).not.toContain("/cli")
    }
    expect(paths("client", false)).toContain("/connect/tools")
  })

  it("keeps role boundaries, reference docs and reserved pages", () => {
    expect(find(false, "")).toEqual(["/connect", "/keys", "/connect/tools", "/cli", "/usage", "/api-reference", "/account"])
    expect(find(false, "cli")).toEqual(["/cli", "/connect/tools"])
    expect(find(false, "traces")).toEqual([])
    expect(find(true, "plugins")).toEqual(["/plugins"])
    expect(find(true, "插件")).toEqual(["/plugins"])
    expect(find(false, "plugins")).toEqual([])
    expect(find(true, "changes")).toEqual(["/changes"])
    expect(find(true, "成员")).toEqual(["/people"])
    expect(find(true, " SETTings ")).toEqual(["/settings"])
  })

  it("routes real and documented request IDs to the authorized ledger only", () => {
    expect(find(true, "req_one+2/3")).toEqual(["/traces?id=req_one%2B2%2F3"])
    expect(find(true, "req-trace-402-budget")).toEqual(["/traces?id=req-trace-402-budget"])
    expect(find(false, " abcdef0123456789 ")).toEqual(["/usage?record=abcdef0123456789"])
    expect(find(true, "req_a?bad")).toEqual([])
    expect(find(true, "Bearer fixture")).toEqual([])
  })

  it("surfaces role-scoped quick actions in both English and Chinese", () => {
    const adminVendor = findActions(true, "添加供应商")
    expect(adminVendor[0]).toEqual({ id: "action:add-vendor", path: "/vendors?add=1", category: "action" })

    const memberVendor = findActions(false, "添加供应商")
    expect(memberVendor.some(x => x.category === "action")).toBe(false)

    const memberKey = findActions(false, "创建密钥")
    expect(memberKey[0]).toEqual({ id: "action:new-key", path: "/keys?new=1", category: "action" })

    const adminBudget = findActions(true, "budget pool")
    expect(adminBudget.some(x => x.id === "action:manage-budgets" && x.path === "/people?groups")).toBe(true)

    const traceFirst = findActions(true, "req-trace-402-budget")
    expect(traceFirst[0]).toEqual({ id: "request:req-trace-402-budget", path: "/traces?id=req-trace-402-budget", category: "request" })

    const pages = commandItems(true, "changes", x => x, x => x, x => x)
    expect(pages.find(p => p.id === "page:/changes")?.pageId).toBe("changes")
  })

  it("keeps personal and administrative shortcuts in separate keyboard groups", () => {
    const groups = (admin: boolean, query = "") => commandGroups(admin, query, commandItems(admin, query, x => x, x => x, x => x))
    const initial = groups(true)
    expect(initial.map(g => g.category)).toEqual(["ops", "governance", "personal"])
    expect(initial[1].items.map(i => i.id).slice(0, 3)).toEqual(["action:add-vendor", "action:add-model", "action:manage-budgets"])
    expect(initial[2].items.map(i => i.path)).toEqual(["/keys?new=1", "/connect", "/connect/tools"])
    expect(groups(true, "创建密钥")[0].category).toBe("personal")
    expect(groups(true, "changes")[0].category).toBe("governance")
    expect(groups(false).map(g => g.category)).toEqual(["action", "page"])
    expect(groups(false, "添加供应商")).toEqual([])
  })

  it("shows an administrator every page of the gateway before a search", () => {
    const shown = commandGroups(true, "", commandItems(true, "", x => x, x => x, x => x)).flatMap(g => g.items.map(i => i.path))
    for (const page of PAGES.filter(p => p.admin)) expect(shown, page.id).toContain(page.path)
    // A member keeps four shortcuts and four pages.
    expect(commandGroups(false, "", commandItems(false, "", x => x, x => x, x => x)).map(g => g.items.length)).toEqual([4, 4])
  })

  // The console shows one language; the words of the other one work too.
  const best = (admin: boolean, query: string, copy: Record<string, string>) =>
    commandGroups(admin, query, commandItems(admin, query, id => copy["nav." + id], id => copy["command.action." + id], x => x))[0]?.items[0].path
  it.each([
    ["dashboard", "/overview"], ["仪表盘", "/overview"], ["approval", "/inbox"], ["审批", "/inbox"],
    ["monitoring", "/status"], ["告警", "/status"], ["logs", "/traces"], ["日志", "/traces"],
    ["channel", "/vendors"], ["渠道", "/vendors"], ["provider", "/vendors"], ["供应商", "/vendors"],
    ["pricing", "/models"], ["定价", "/models"], ["team", "/people"], ["团队", "/people"],
    ["permissions", "/people"], ["权限", "/people"],
    ["proxy", "/settings"], ["代理", "/settings"], ["currency", "/settings"], ["汇率", "/settings"], ["audit log", "/changes"], ["变更", "/changes"],
    ["balance", "/connect"], ["余额", "/connect"], ["token", "/keys"], ["令牌", "/keys"],
    ["client", "/connect/tools"], ["客户端", "/connect/tools"], ["cli", "/cli"], ["terminal", "/cli"], ["终端", "/cli"],
    ["spend", "/usage"], ["账单", "/settings"], ["docs", "/api-reference"], ["api", "/api-reference"], ["api key", "/keys"], ["文档", "/api-reference"], ["devices", "/account"], ["设备", "/account"],
  ])("%s opens %s first, in both languages", (query, path) => {
    for (const copy of [en, zhCN]) expect(best(true, query, copy)).toBe(path)
  })

  it("matches a Latin word from its start only", () => {
    expect(find(true, "udit")).toEqual([])
    expect(find(true, "aud")).toEqual(["/changes"])
  })

  it("lists each destination once", () => {
    const items = commandItems(true, "", x => x, x => x, x => x)
    expect(items.filter(x => x.category === "action").map(x => x.id))
      .toEqual(["action:add-vendor", "action:add-model", "action:manage-budgets",
        "action:new-key", "action:setup-claude", "action:setup-codex", "action:setup-cursor"])
    expect(new Set(items.map(x => x.path)).size).toBe(items.length)
  })
})
