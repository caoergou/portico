import { describe, expect, it } from "vitest"

import { formatCatalogTime } from "./instance"

describe("formatCatalogTime", () => {
  it("formats loaded_at in the selected zone, and names the zone", () => {
    expect(formatCatalogTime("Asia/Shanghai", "2026-12-21T07:58:30Z", "2026-12-21")).toBe("2026-12-21 15:58 UTC+8")
    expect(formatCatalogTime("UTC", "2026-12-21T07:58:30Z", "2026-12-21")).toBe("2026-12-21 07:58 UTC")
  })

  it("falls back to snapshot_captured_at date when loaded_at is missing or invalid", () => {
    expect(formatCatalogTime("UTC", undefined, "2026-12-21")).toBe("2026-12-21")
    expect(formatCatalogTime("America/New_York", "not-a-date", "2026-12-20T00:00:00Z")).toBe("2026-12-20")
    expect(formatCatalogTime("UTC", undefined, undefined)).toBe("")
  })
})
