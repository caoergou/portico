import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, beforeEach, expect, it, vi } from "vitest"

type Refresh = false | { busy?: boolean; onClick?: () => void }
const state = vi.hoisted(() => ({
  page: undefined as { refresh?: false | { busy?: boolean; onClick?: () => void } } | undefined,
  reads: {} as Record<string, { loading?: boolean; refreshing?: boolean }>,
  reloads: {} as Record<string, ReturnType<typeof vi.fn>>,
}))

vi.mock("@/components/portal", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/components/portal")>()
  return { ...actual, PortalPage: (props: { refresh?: false | { busy?: boolean; onClick?: () => void } }) => {
    state.page = props
    return null
  } }
})

import { I18nProvider } from "@/i18n"
import * as portal from "@/lib/portal"
import ModelsPage from "../models"

const kinds = ["dir", "accounts", "pools", "slots", "reviews", "activity"] as const
const kind = (path: string | null): (typeof kinds)[number] | undefined =>
  !path ? undefined : path.startsWith("/admin/api/provider-changes") ? "reviews" : path.startsWith("/admin/api/stats/model?") ? "activity"
  : path.startsWith("/admin/api/channels") ? "dir" : path === "/admin/api/connections" ? "accounts"
  : path === "/admin/api/budget-pools" ? "pools" : path === "/admin/api/slots" ? "slots" : undefined

beforeEach(() => {
  state.page = undefined
  state.reads = {}
  state.reloads = Object.fromEntries(kinds.map(key => [key, vi.fn()]))
  vi.stubGlobal("window", { location: new URL("https://portal.invalid/models"), addEventListener() {}, removeEventListener() {} })
  vi.spyOn(portal, "usePortal").mockImplementation((path) => {
    const key = kind(path as string | null), read = (key && state.reads[key]) || {}
    return { data: undefined, error: null, loading: !!read.loading, refreshing: !!read.refreshing,
      reload: key ? state.reloads[key] : vi.fn() } as ReturnType<typeof portal.usePortal>
  })
})

afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals() })

function render(hash: string) {
  renderToStaticMarkup(createElement(I18nProvider, { children: createElement(ModelsPage, { hash, title: "" }) }))
  return state.page
}

it("gives the page of one model a refresh that reads its data and activity again", () => {
  const refresh: Refresh | undefined = render("#models?model=alias")?.refresh
  expect(refresh).toMatchObject({ busy: false })
  if (!refresh) return
  refresh.onClick?.()
  for (const key of kinds) expect(state.reloads[key]).toHaveBeenCalledOnce()
})

it("keeps the refresh busy while every read of the model or the list is pending", () => {
  const both = ["#models?model=alias", "#models"], detail = ["#models?model=alias"]
  for (const [key, flag, hashes] of [
    ["dir", "loading", both], ["dir", "refreshing", both], ["accounts", "loading", both], ["accounts", "refreshing", both],
    ["pools", "loading", both], ["slots", "loading", both], ["slots", "refreshing", both],
    ["reviews", "loading", detail], ["activity", "loading", detail],
  ] as const) {
    state.reads = { [key]: { [flag]: true } }
    for (const hash of hashes) expect(render(hash)?.refresh, `${key}.${flag} ${hash}`).toMatchObject({ busy: true })
  }
})
