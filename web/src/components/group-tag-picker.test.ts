import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it } from "vitest"

import { GroupTagPicker, type GroupTagOption } from "./group-tag-picker"

const options: GroupTagOption[] = [
  { id: "engineering", label: "Platform & AI Engineering", meta: "2 位成员" },
  { id: "product", label: "Product & Design Studio", meta: "2 位成员" },
  { id: "ops", label: "Growth & Automation", meta: "继承", locked: true, lockedHint: "只读继承" },
]

describe("GroupTagPicker", () => {
  it("renders compact tags with lock indicator and zero input elements when closed", () => {
    const html = renderToStaticMarkup(
      createElement(GroupTagPicker, {
        options,
        value: ["engineering", "ops"],
        onChange: () => {},
        placeholder: "暂未选择",
        addLabel: "添加分组…",
        searchPlaceholder: "搜索分组…",
        emptyText: "无匹配",
        removeLabel: (label) => `移除 ${label}`,
      }),
    )

    expect(html).toContain('aria-haspopup="dialog"')
    expect(html).toContain('data-slot="popover-trigger"')
    expect(html).toContain('data-group-tag="engineering"')
    expect(html).toContain('data-group-remove="engineering"')
    expect(html).toContain('data-group-tag="ops"')
    expect(html).not.toContain('data-group-remove="ops"')
    expect(html).not.toContain('data-group-option="product"')
    expect(html).not.toContain("<input")
  })
})
