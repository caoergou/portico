import { join } from "node:path"
import { describe, expect, it } from "vitest"

import { en, zhCN } from "@/i18n/reference"
import { read, repoRoot } from "@/test/source"
import { ERROR_CODES } from "./errors"

// What the gateway decided for each code, read from its source.
function gatewayCodes(goSource: string): Map<string, { status: number; retry: string }> {
  const start = goSource.indexOf("var modelErrorCodes = map[string]modelErrorCode{")
  expect(start, "modelErrorCodes not found in retry_advice.go").toBeGreaterThanOrEqual(0)
  const block = goSource.slice(start, goSource.indexOf("\n}\n", start))
  const words: Record<string, string> = { retryLater: "true", retryOpen: "depends", retryUseless: "false", retryUnsafe: "false" }
  const rows = block.split("\n").filter((line) => line.startsWith("\t") && !line.trim().startsWith("//"))
  return new Map(rows.map((line) => {
    const row = /^\t"([a-z_]+)":\s*\{(\d+), (\w+)\},$/.exec(line)
    expect(row, `cannot read ${line}`).not.toBeNull()
    return [row![1], { status: Number(row![2]), retry: words[row![3]] }]
  }))
}

describe("reference error code catalog parity", () => {
  const codes = gatewayCodes(read(join(repoRoot, "internal/gateway/retry_advice.go")))

  it("lists every code of the gateway with its status and advice, and no other", () => {
    expect(codes.size).toBeGreaterThan(30)
    const listed = Object.fromEntries(ERROR_CODES.map(({ code, status, retry }) => [code, { status, retry }]))
    expect(Object.keys(listed)).toHaveLength(ERROR_CODES.length)
    expect(listed).toEqual(Object.fromEntries(codes))
  })

  it("has English and Chinese descriptions for every error code", () => {
    for (const entry of ERROR_CODES) {
      const key = `reference.err.${entry.code}` as keyof typeof en
      expect(en[key], `missing en copy for ${key}`).toBeTruthy()
      expect(zhCN[key], `missing zh-CN copy for ${key}`).toBeTruthy()
    }
  })
})
