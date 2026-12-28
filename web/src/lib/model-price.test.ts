import { afterEach, describe, expect, it } from "vitest"

import { setDisplayCurrency } from "./currency"
import { inputOnly, pricePair } from "./model-price"

const t = ((key: string) => (key === "models.inputOnly" ? "input only" : key)) as Parameters<typeof pricePair>[0]

describe("models without an output price", () => {
  afterEach(() => setDisplayCurrency(undefined))

  it("are the types that return no tokens, unless the provider charges for output", () => {
    for (const type of ["embedding", "rerank"]) {
      for (const output of [0, null, undefined]) expect(inputOnly(type, output), type).toBe(true)
      expect(inputOnly(type, 0.12), type).toBe(false)
    }
    // A zero of any other type is a known price, and an unknown type is never guessed.
    for (const type of ["chat", "decision", "image", "audio", "", undefined]) expect(inputOnly(type, 0), type).toBe(false)
  })

  it("show the input alone, in the display currency or in their own without a rate", () => {
    expect(pricePair(t, "embedding", 0.02, 0)).toBe("$0.02 · input only")
    expect(pricePair(t, "chat", 0.02, 0)).toBe("$0.02 / $0.00")
    expect(pricePair(t, "rerank", 0.12, 0.12)).toBe("$0.12 / $0.12")
    expect(pricePair(t, "embedding", 0.5, 0, "CNY")).toBe("0.50 CNY · input only")
    setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })
    expect(pricePair(t, "embedding", 0.02, 0, "USD")).toBe("0.16 CNY · input only")
  })
})
