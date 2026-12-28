import { describe, expect, it } from "vitest"
import { csvName, signInMethods, validVisibility } from "./data"

describe("settings", () => {
  it("lists only configured methods and distinguishes missing data", () => {
    expect(signInMethods(undefined)).toBeNull()
    expect(signInMethods([])).toEqual([])
    expect(signInMethods(["constructor", "oidc", "password", "password", "gateway_key"])).toEqual(["password", "oidc", "gateway_key"])
  })

  it("never turns an invalid response into a hidden switch", () => {
    expect(validVisibility({ show_providers: false, revision: 0 })).toBe(true)
    expect(validVisibility({ show_providers: true, revision: -1 })).toBe(false)
    expect(validVisibility({ show_providers: "no", revision: 3 } as never)).toBe(false)
    expect(validVisibility(null as never)).toBe(false)
  })

  it("allows simple CSV filenames only", () => {
    expect(csvName('attachment; filename="report-1.csv"', "safe.csv")).toBe("report-1.csv")
    for (const header of [null, 'filename="../unsafe.csv"', 'filename="wrong.html"']) {
      expect(csvName(header, "safe.csv")).toBe("safe.csv")
    }
  })
})
