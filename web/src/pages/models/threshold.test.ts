import { describe, expect, it } from "vitest"
import { editRate } from "../vendors/account"
import { editableRate } from "./validation"

const saved = { currency: "USD", input_microdollars_per_1m: 0, output_microdollars_per_1m: 2000001,
  cache_read_microdollars_per_1m: 0, cache_write_microdollars_per_1m: 3000000, context_threshold_tokens: 272000 }

describe("context thresholds", () => {
  it("keeps the saved threshold and cache prices when a price changes", () => {
    expect(editRate(saved, "0", "2.000001")).toEqual(saved)
    expect(editRate(saved, "1", "2.5")).toEqual({ ...saved, input_microdollars_per_1m: 1000000, output_microdollars_per_1m: 2500000 })
  })

  it("protects stored rates that cannot be faithfully round-tripped", () => {
    expect(editableRate(saved)).toBe(true)
    expect(editableRate({ ...saved, context_threshold_tokens: null })).toBe(true)
    expect(editableRate({ ...saved, context_threshold_tokens: 2 ** 53 })).toBe(false)
    expect(editableRate({ ...saved, currency: "CNY" })).toBe(true)
    expect(editableRate({ ...saved, currency: "EURO" })).toBe(false)
    expect(editableRate({ ...saved, input_microdollars_per_1m: undefined })).toBe(false)
  })
})
