import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it, vi } from "vitest"

import { filterUserPickerOptions, UserPicker, type UserPickerOption } from "./user-picker"

const options: UserPickerOption[] = [
  { value: "eric", label: "Eric Cao (eric@acme.dev)", searchText: "Eric Cao eric@acme.dev eric" },
  { value: "dana", label: "Dana Lin (dana@acme.dev)", searchText: "Dana Lin dana@acme.dev dana" },
]

describe("UserPicker", () => {
  it("filters candidates by name, email, or user ID case-insensitively", () => {
    expect(filterUserPickerOptions(options, "")).toEqual(options)
    expect(filterUserPickerOptions(options, "dana")).toEqual([options[1]])
    expect(filterUserPickerOptions(options, "ERIC@ACME")).toEqual([options[0]])
    expect(filterUserPickerOptions(options, "nobody")).toEqual([])
  })

  it("renders combobox trigger with selected label or fallback placeholder", () => {
    const htmlSelected = renderToStaticMarkup(
      createElement(UserPicker, {
        options,
        value: "dana",
        onChange: vi.fn(),
        placeholder: "Select admin",
        searchPlaceholder: "Search admin…",
        emptyText: "No match",
        ariaLabel: "Service owner",
        testId: "picker-test",
      }),
    )
    expect(htmlSelected).toContain('data-testid="picker-test"')
    expect(htmlSelected).toContain('role="combobox"')
    expect(htmlSelected).toContain("Dana Lin (dana@acme.dev)")

    const htmlUnset = renderToStaticMarkup(
      createElement(UserPicker, {
        options,
        value: "",
        onChange: vi.fn(),
        placeholder: "Select admin",
        searchPlaceholder: "Search admin…",
        emptyText: "No match",
        ariaLabel: "Service owner",
        testId: "picker-empty",
      }),
    )
    expect(htmlUnset).toContain('data-testid="picker-empty"')
    expect(htmlUnset).toContain("Select admin")
  })
})
