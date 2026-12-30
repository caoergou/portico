import { act, createElement as h, Fragment, type ComponentProps, type ReactElement } from "react"
import { createRoot } from "react-dom/client"
import { expect, it, onTestFinished, vi } from "vitest"

import * as filters from "@/components/filters"
import * as portal from "@/components/portal"
import * as tables from "@/components/ui/table"
import { I18nProvider } from "@/i18n"
import { PAGE_SIZE } from "./contract"
import { AccountList } from "./list"

it("updates the mounted list and starts at the first page when the address changes", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] })
  const doc = Object.assign(new EventTarget(), { documentElement: { lang: "" } })
  vi.stubGlobal("document", doc)
  vi.stubGlobal("window", {
    location: new URL("https://gateway.invalid/vendors"), document: doc, HTMLIFrameElement: class {}, setTimeout, clearTimeout,
  })
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  const element = (): object => Object.assign(new EventTarget(), {
    nodeType: 1, nodeName: "DIV", tagName: "DIV", ownerDocument: Object.assign(new EventTarget(), { createElement: element }), style: {},
    setAttribute() {}, appendChild() {}, insertBefore() {}, removeChild() {},
  })
  const root = createRoot(element() as HTMLElement)
  onTestFinished(async () => {
    await act(async () => root.unmount())
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
    vi.useRealTimers()
  })
  const controls = vi.spyOn(filters, "ListFilters").mockReturnValue(h(Fragment))
  const pager = vi.spyOn(portal, "Pager").mockReturnValue(null)
  vi.spyOn(tables, "Table").mockReturnValue(h(Fragment))
  const accounts = Array.from({ length: PAGE_SIZE + 1 }, (_, id) => ({
    id: String(id), name: "Demo " + id, base_url: "https://example.invalid",
    revision: 1, auto_sync: false, default_groups: [], deployments: [],
  }))
  const navigate = async (search: string) => {
    window.location.search = search
    await act(async () => root.render(h(I18nProvider, { children: h(AccountList, {
      accounts, poolAction: null, open: vi.fn(), history: { loading: false, error: null, reload: vi.fn() },
      directory: { presets: [], protocols: [], groups: [], proxy_profiles: [], channel_status: {} },
    }) })))
    await act(async () => { vi.advanceTimersByTime(250) })
    const { fields, search: box } = controls.mock.calls.at(-1)![0]
    const input = box as ReactElement<ComponentProps<typeof portal.SearchBox>>
    const { page, total } = pager.mock.calls.at(-1)![0]
    return { query: input.props.value, state: fields[0].value, page, total }
  }
  const all = { query: "", state: "", page: 0, total: accounts.length }
  expect(await navigate("")).toEqual(all)
  await act(async () => pager.mock.calls.at(-1)![0].onPage(1))
  expect(pager.mock.calls.at(-1)![0].page).toBe(1)
  expect(await navigate("?q=demo")).toEqual({ ...all, query: "demo" })
  await act(async () => pager.mock.calls.at(-1)![0].onPage(1))
  expect(await navigate("?q=demo&state=inactive")).toEqual({ ...all, query: "demo", state: "inactive" })
  expect(await navigate("?q=demo+12&state=inactive")).toEqual({ query: "demo 12", state: "inactive", page: 0, total: 1 })
  expect(await navigate("?state=bad")).toEqual(all)
  expect(await navigate("?state=inactive")).toEqual({ ...all, state: "inactive" })
  expect(await navigate("")).toEqual(all)
})
