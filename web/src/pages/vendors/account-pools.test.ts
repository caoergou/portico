import { createElement as h, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { AccountPools } from "./account-pools"

const state = vi.hoisted(() => ({ id: "team", members: ["east"] }))
vi.mock("@/components/side-panel", () => ({
  usePanelAddress: () => ({ id: state.id }),
  SidePanel: ({ children }: { children: ReactNode }) => children,
  PanelFooter: ({ children }: { children: ReactNode }) => children,
}))
vi.mock("@/lib/portal", async importOriginal => ({
  ...await importOriginal<typeof import("@/lib/portal")>(),
  usePortal: () => ({ data: { revision: 3, pools: [{ id: "team", name: "<QA>", account_ids: state.members, missing: 1 }] } }),
}))

function render(id: string, members = ["east"]) {
  state.id = id
  state.members = members
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const children = h(AccountPools, {
    accounts: ["east", "west"].map(id => ({
      id, name: id, revision: 6, base_url: "https://private.invalid", has_secret: true, masked_hint: "••1234",
      default_groups: ["eng"], auto_sync: false, deployments: [],
    })),
    directory: { groups: [], presets: [], protocols: [], proxy_profiles: [], channel_status: {} },
    refresh: vi.fn(),
  })
  return renderToStaticMarkup(h(I18nProvider, { children }))
}
afterEach(() => vi.unstubAllGlobals())

it("explains the scope and risks before a selection and escapes the pool name", () => {
  const html = render("list")
  expect(html).toContain("Management only")
  expect(html).toContain("suspension or a ban")
  expect(html).toContain("&lt;QA&gt;")
  expect(html).toContain("Unavailable: 1")
  expect(html).not.toContain("https://private.invalid")
})

it("checks just the saved accounts and warns before removing unavailable references", () => {
  const html = render("team")
  expect(html.match(/type="checkbox"/g)).toHaveLength(2)
  expect(html.match(/checked=""/g)).toHaveLength(1)
  expect(html).toContain("Saving removes these references")
  expect(html).toContain("••1234")
  expect(html).not.toContain("private.invalid")
})

it("blocks saving if the provider page is older than the pool", () => {
  const html = render("team", ["east", "new-account"])
  expect(html).toContain("Discard and reload")
  expect(html).not.toContain("Save changes")
})
