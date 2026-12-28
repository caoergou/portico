import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"
import { pageIndex, pageValue, useListQuery } from "./list-query"

// One render of the hook over an address bar that records each entry.
function open(search: string, state: object | null = null) {
  const entries: [string, unknown, string][] = []
  const events: string[] = []
  vi.stubGlobal("window", {
    location: { search },
    history: {
      state,
      pushState: (s: unknown, _: string, to: string) => entries.push(["push", s, to]),
      replaceState: (s: unknown, _: string, to: string) => entries.push(["replace", s, to]),
    },
    dispatchEvent: (e: Event) => events.push(e.type),
  })
  let query!: ReturnType<typeof useListQuery>
  function Probe() { query = useListQuery("/changes"); return null }
  renderToStaticMarkup(h(Probe))
  return { query, entries, events }
}

describe("a list in the address", () => {
  afterEach(() => vi.unstubAllGlobals())

  it("counts the pages of a link from one and ignores a broken number", () => {
    const at = (page: string) => pageIndex(new URLSearchParams({ page }))
    expect([at("2"), at("1"), at("0"), at("-3"), at("2.5"), at("x"), at("9".repeat(20))]).toEqual([1, 0, 0, 0, 0, 0, 0])
    expect([pageValue(0), pageValue(1)]).toEqual(["", "2"])
  })

  it("reads the filters and the page, and keeps what a control does not change", () => {
    const { query, entries, events } = open("?q=opus&page=3", { from: "shell" })
    expect([query.params.get("q"), query.page]).toEqual(["opus", 2])
    query.write({ action: "pool.save", page: "" })
    expect(entries).toEqual([["replace", { from: "shell" }, "/changes?q=opus&action=pool.save"]])
    expect(events).toEqual(["popstate"])
  })

  it("adds an entry only when asked to, and none without a change", () => {
    const { query, entries } = open("?q=opus")
    query.write({ q: "opus" })
    expect(entries).toEqual([])
    query.write({ id: "r1" }, { traceScroll: 40 })
    expect(entries).toEqual([["push", { traceScroll: 40 }, "/changes?q=opus&id=r1"]])
  })

  it("keeps a pasted key out of the address, but not the start of one", () => {
    for (const key of ["ptc_" + "a1".repeat(16), "sk-" + "b2".repeat(16)]) {
      const { query, entries } = open("?action=pool.save")
      query.write({ q: `Bearer ${key}` })
      expect(entries).toEqual([["replace", null, "/changes?action=pool.save"]])
    }
    const { query, entries } = open("")
    query.write({ q: "ptc_ab12" })
    expect(entries[0][2]).toBe("/changes?q=ptc_ab12")
  })
})
