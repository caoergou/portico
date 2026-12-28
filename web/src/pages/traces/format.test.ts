import { describe, expect, it } from "vitest"

import { readableJSON } from "./format"

describe("readableJSON", () => {
  it("only adds white space", () => {
    const text = '{"error":{"message":"a, {b}: \\"c\\"","id":12345678901234567890,"a":1,"a":2,"none":{},"list":[1.0,null]}}'
    const shown = readableJSON(text)
    expect(shown).toBe(`{
  "error": {
    "message": "a, {b}: \\"c\\"",
    "id": 12345678901234567890,
    "a": 1,
    "a": 2,
    "none": {},
    "list": [
      1.0,
      null
    ]
  }
}`)
  })
  it("leaves text that is not complete JSON alone", () => {
    for (const text of ["<html>  <b>", '{"error":{"mess', "data: {}\n\n"]) expect(readableJSON(text)).toBe(text)
  })
})
