import { join } from "node:path"
import { describe, expect, it } from "vitest"

import { pickLocale } from "@/i18n"
import { canonicalPath, canOpen, defaultPage, hashToLocation, PAGES } from "@/lib/routes"
import { signInURL } from "@/lib/session"
import { read, repoRoot } from "./source"

// scripts/test_portal_contract.cjs also checks return paths at the sign-in
// form and verifies that retired navigation messages have no effect.
type Contract = {
  hashes: { hash: string; page: string; admin?: boolean }[]
  paths: { path: string; to: string }[]
  locales: { prefs: (string | null)[]; locale: string }[]
  returns: { next: string; ok: boolean }[]
}
const contract: Contract = JSON.parse(read(join(repoRoot, "scripts/fixtures/portal-contract.json")))

describe("portal compatibility", () => {
  it("opens the page the contract lists for every hash", () => {
    for (const c of contract.hashes) {
      const admin = c.admin !== false
      const loc = hashToLocation(c.hash)
      const def = loc ? PAGES.find((p) => p.id === loc.page) : undefined
      const page = def && canOpen(def, admin) ? def.id : defaultPage(admin).id
      expect(page, `${c.hash} as ${admin ? "admin" : "member"}`).toBe(c.page)
    }
  })

  it("sends every retired path where the contract lists", () => {
    expect(contract.paths.length).toBeGreaterThan(0)
    for (const c of contract.paths) {
      const url = new URL(c.path, "http://portal.example")
      expect(canonicalPath(url.pathname, url.search), c.path).toBe(c.to)
    }
  })

  it("picks the locale the contract lists", () => {
    for (const c of contract.locales) expect(pickLocale(c.prefs), JSON.stringify(c.prefs)).toBe(c.locale)
  })

  it("passes only safe return paths to the sign-in page", () => {
    for (const c of contract.returns) {
      const url = new URL(signInURL(c.next), "http://portal.example")
      expect(url.origin).toBe("http://portal.example")
      expect(url.pathname).toBe("/signin")
      expect(url.searchParams.get("next"), c.next).toBe(c.ok ? c.next : "/")
    }
  })
})
