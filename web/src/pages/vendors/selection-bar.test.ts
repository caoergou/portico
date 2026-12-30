import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { SelectionBar } from "./selection-bar"

vi.mock("@/hooks/use-mobile", () => ({ useIsMobile: () => true }))
afterEach(() => vi.unstubAllGlobals())

it("keeps the disclosure outside the scrolling list of selected models on phones", () => {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const selected = Array.from({ length: 17 }, (_, i) => "model-" + i)
  const children = h(SelectionBar, { selected, change: vi.fn() })
  const html = renderToStaticMarkup(h(I18nProvider, { children }))
  const [list, actions] = html.split("</ul>")
  expect(list.match(/data-chip="[^"]+"/g)).toEqual(selected.slice(-3).map(id => 'data-chip="' + id + '"'))
  expect(list).not.toContain("aria-expanded=")
  const listId = list.match(/<ul[^>]* id="([^"]+)"/)?.[1]
  expect(listId).toBeTruthy()
  expect(actions).toContain(`aria-controls="${listId}"`)
  expect(actions).toContain('aria-expanded="false"')
  expect(actions).toContain("14 more")
  expect(actions).toContain("17 selected")
  // Both link buttons must meet the phone target width even for short translations.
  const buttons = actions.match(/<button [^>]+>/g) ?? []
  expect(buttons).toHaveLength(2)
  for (const button of buttons) expect(button).toContain("max-sm:min-w-11")
})

it.each([
  ["en", "0 selected to add", "Select a model below"],
  ["zh-CN", "已选 0 个待添加模型", "向下选择模型"],
])("labels the empty count as models selected to add (%s)", (locale, count, direction) => {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  const children = h(SelectionBar, { selected: [], change: vi.fn() })
  const html = renderToStaticMarkup(h(I18nProvider, { children }))
  expect(html).not.toContain(direction)
  expect(html).toContain(`>${count}</span>`)
  expect(html).not.toContain("<button")
})
