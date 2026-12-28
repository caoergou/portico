import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it } from "vitest"
import { Switch } from "./switch"

it("puts the knob of a partial switch in the middle and leaves every other switch alone", () => {
  const html = (partial?: boolean) => renderToStaticMarkup(createElement(Switch, { checked: false, partial }))
  expect(html()).not.toContain("data-partial")
  expect(html()).not.toContain("50%")
  expect(html()).toContain("data-unchecked:translate-x-0")
  expect(html(true)).toContain('data-partial=""')
  expect(html(true)).toContain('aria-checked="false"')
  expect(html(true)).toContain("group-data-[size=default]/switch:data-unchecked:translate-x-[calc(50%-1px)]")
  expect(html(true)).not.toContain("data-unchecked:translate-x-0")
})
