import { describe, expect, it } from "vitest"

import {
  canOpen,
  canonicalPath,
  defaultPage,
  hashToLocation,
  isCliLogin,
  locationToHash,
  navSections,
  sidebarPage,
  PAGES,
  pageForPath,
  pathFor,
} from "./routes"

describe("classic hash to shell path", () => {
  const cases: [string, string | null][] = [
    ["#vendors", "/vendors"],
    ["vendors", "/vendors"],
    ["#home", "/overview"],
    ["#connect", "/connect"],
    ["#member-connect", "/connect/tools"],
    ["#cli", "/cli"],
    ["#member-tools", "/keys"],
    ["#member-api", "/api-reference"],
    ["#usage?status=failed", "/usage?status=failed"],
    ["#traces?user=bob", "/traces?user=bob"],
    ["#people?groups", "/people?groups"],
    ["#plugins", "/plugins"],
    ["#connect-mcp-demo-docs", "/connect?open=mcp-demo-docs"],
    ["#catalog", "/connect"],
    ["#vendors?model=demo&channel=a", "/models?model=demo&channel=a"],
    ["#models", "/models"],
    ["#channels?model=ai%2Fdemo", "/models?model=ai%2Fdemo"],
    ["#channels?connection=demo", "/vendors?connection=demo"],
    ["#channels?proxies&model=test", "/settings"],
    ["#channels", "/vendors"],
    ["#channels?proxies", "/settings"],
    ["#review", "/overview"],
    ["#overview", "/overview"],
    ["#requests", "/overview"],
    ["#access", "/people"],
    ["#audit", "/traces"],
    ["#proxies", "/settings"],
    ["", null],
    ["#", null],
    ["#nope", null],
    ["#constructor", null],
  ]
  it.each(cases)("%s -> %s", (hash, path) => {
    const loc = hashToLocation(hash)
    expect(loc ? pathFor(loc.page, loc.search) : null).toBe(path)
  })

  it("returns the same classic hash for every page", () => {
    for (const hash of ["#vendors", "#traces?user=bob", "#people?groups", "#connect-mcp-demo-docs", "#member-api"]) {
      const loc = hashToLocation(hash)!
      expect(locationToHash(loc.page, loc.search)).toBe(hash)
    }
  })
})

describe("paths", () => {
  it("retains route IDs from old supplier bookmarks without redirecting account requests", () => {
    expect(canonicalPath("/vendors/", "?model=x&channel=y")).toBe("/models?model=x&channel=y")
    expect(canonicalPath("/vendors", "?connection=x")).toBe("/vendors?connection=x")
    expect(canonicalPath("/usage", "?model=x")).toBe("/usage?model=x")
  })
  it("sends retired addresses to the pages that replaced them", () => {
    expect(canonicalPath("/plugins", "")).toBe("/plugins")
    expect(canonicalPath("/plugins/", "?x=1")).toBe("/plugins/?x=1")
    expect(canonicalPath("/settings", "?tab=plugins")).toBe("/plugins")
    expect(canonicalPath("/settings", "?tab=audit")).toBe("/changes")
    expect(canonicalPath("/settings", "?tab=proxies")).toBe("/settings?tab=proxies")
    expect(pageForPath("/plugins")?.admin).toBe(true)
    expect(canOpen(pageForPath("/plugins")!, false)).toBe(false)
  })
  it("sends an old link to a member's panel to the member's page", () => {
    expect(canonicalPath("/people", "?member=bob")).toBe("/people/bob")
    expect(canonicalPath("/people/", "?member=team%2Fbob%40example.com")).toBe("/people/team%2Fbob%40example.com")
    expect(canonicalPath("/people", "?groups")).toBe("/people?groups")
    expect(canonicalPath("/people/bob", "")).toBe("/people/bob")
  })
  it("finds every page by its path, with or without a trailing slash", () => {
    for (const page of PAGES) {
      expect(pageForPath(page.path)).toBe(page)
      expect(pageForPath(page.path + "/")).toBe(page)
    }
    expect(pageForPath("/vendors/new")?.id).toBe("vendors")
    expect(pageForPath("/vendors/conn-1")?.id).toBe("vendors")
    expect(pageForPath("/models/gpt-4.1")?.id).toBe("models")
    expect(pageForPath("/models/tollarch/coding")?.id).toBe("models")
    expect(pageForPath("/people/bob%40example.com")?.id).toBe("people")
    expect(pageForPath("/cli/login")).toBeNull()
    expect(isCliLogin("/cli/login/")).toBe(true)
    expect(isCliLogin("/cli")).toBe(false)
    expect(pageForPath("/")).toBeNull()
    expect(pageForPath("/legacy/")).toBeNull()
  })

  it("gives every page a distinct path outside the API prefixes", () => {
    const paths = PAGES.map((p) => p.path)
    expect(new Set(paths).size).toBe(paths.length)
    for (const p of paths) expect(p).not.toMatch(/^\/(v1|v1beta|admin|portal|auth|mcp|legacy|setup|invite|assets|i18n)(\/|$)/)
  })

})

describe("navigation by role", () => {
  const ids = (admin: boolean) => navSections(admin).map((s) => s.pages.map((p) => p.id))

  it.each([false, true])("omits an unavailable CLI without retiring bookmarks (admin=%s)", admin => {
    const pages = (available: boolean) => navSections(admin, available).flatMap(section => section.pages.map(page => page.path))
    expect(pages(true)).toContain("/cli")
    expect(pages(false)).toEqual(pages(true).filter(path => path !== "/cli"))
    expect(pages(false)).toContain("/connect/tools")
    expect(canOpen(pageForPath("/cli")!, admin)).toBe(true)
    expect(isCliLogin("/cli/login")).toBe(true)
  })

  it("marks one sidebar item for each console address a role can open", () => {
    for (const admin of [false, true]) {
      const links = navSections(admin).flatMap(section => section.pages)
      for (const path of [...PAGES.map(page => page.path), "/vendors/new", "/vendors/demo", "/models/team/code"]) {
        const page = pageForPath(path)!
        // The account menu below the sidebar marks the own account.
        if (!canOpen(page, admin) || page.id === "account") continue
        const current = sidebarPage(page)
        expect(links.filter(link => link.id === current.id), path).toEqual([current])
      }
    }
    expect(sidebarPage(pageForPath("/api-reference")!).path).toBe("/connect/tools")
  })

  it("orders personal navigation causally (models -> keys -> client setup -> command line -> usage)", () => {
    expect(ids(false)).toEqual([["connect", "member-tools", "member-connect", "cli", "usage"]])
  })

  it("orders administrator navigation with operations first, then governance, and the personal pages last", () => {
    expect(ids(true)).toEqual([
      ["home", "inbox", "status", "traces"],
      ["vendors", "models", "people", "plugins", "settings", "changes"],
      ["connect", "member-tools", "member-connect", "cli", "usage"],
    ])
    expect(navSections(true)[0].pages[0]).toBe(defaultPage(true))
  })

  it("keeps Client setup and Command line apart, each with an icon of its own", () => {
    expect([pageForPath("/connect/tools")!.id, pageForPath("/cli")!.id]).toEqual(["member-connect", "cli"])
    // Two terminals next to each other look like one page.
    expect(PAGES.filter((p) => /Terminal/.test(p.icon.displayName ?? "")).map((p) => p.id)).toEqual(["cli"])
    expect(new Set(PAGES.map((p) => p.icon)).size).toBe(PAGES.length)
  })

  it("keeps the status page admin only", () => {
    const page = pageForPath("/status")!
    expect(page.id).toBe("status")
    expect(canOpen(page, false)).toBe(false)
    expect(canOpen(page, true)).toBe(true)
  })

  it("keeps administrator pages from members", () => {
    for (const page of PAGES) {
      expect(canOpen(page, true)).toBe(true)
      expect(canOpen(page, false)).toBe(!page.admin)
    }
    expect(defaultPage(false).id).toBe("connect")
    expect(defaultPage(true).id).toBe("home")
  })
})
