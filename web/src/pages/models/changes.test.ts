import { describe, expect, it } from "vitest"

import { parseModelTab } from "./changes"

describe("models tab routing", () => {
  it("parses supported tabs and falls back from removed simulate tab", () => {
    expect(parseModelTab("")).toBe("catalog")
    expect(parseModelTab("?tab=aliases")).toBe("aliases")
    expect(parseModelTab("?tab=simulate&target=tollarch/coding")).toBe("catalog")
  })
})
