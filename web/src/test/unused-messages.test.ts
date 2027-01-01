import { join } from "node:path"
import ts from "typescript"
import { expect, it } from "vitest"

import { en } from "@/i18n/en"
import { ERROR_CODES } from "@/pages/reference/errors"
import { repoRoot, walk, webRoot } from "./source"

function escape(text: string) {
  return text.replace(/[.*+?^$(){}|[\]\\]/g, "\\$&")
}

function choices(type: ts.Type) {
  const members = type.isUnion() ? type.types : [type]
  if (members.every((t) => t.isStringLiteral() || t.isNumberLiteral())) return members.map((t) => String(t.value))
}

type Slot = { values?: string[]; suffix: string }

function pattern(head: string, slots: Slot[], errorCodes: string[]) {
  let source = escape(head)
  for (const [i, slot] of slots.entries()) {
    // ErrorCodeEntry.code is a string, but the reference page only iterates its catalog.
    const values = slot.values ?? (head === "reference.err." && i === 0 ? errorCodes : undefined)
    if (values) {
      source += "(?:" + values.map(escape).join("|") + ")"
    } else {
      // Open-ended server values still need a named namespace.
      if (!head.includes(".")) return
      source += ".*"
    }
    source += escape(slot.suffix)
  }
  return new RegExp("^" + source + "$")
}

it("narrows catalog lookups but keeps server values open", () => {
  const slot = [{ suffix: "" }]
  const codes = ["listed", "example.code"]
  const catalog = pattern("reference.err.", slot, codes)
  expect(catalog?.test("reference.err.listed")).toBe(true)
  expect(catalog?.test("reference.err.retired")).toBe(false)
  expect(catalog?.test("reference.err.exampleXcode")).toBe(false)
  expect(pattern("request.stage.", slot, codes)?.test("request.stage.new_stage")).toBe(true)
  expect(pattern("", slot, codes)).toBeUndefined()
})

it("every message has a consumer outside the dictionaries", () => {
  const src = join(webRoot, "src")
  const files = [
    ...walk(src, (name) => /\.tsx?$/.test(name)).filter((file) => file !== import.meta.filename &&
      (!file.startsWith(join(src, "i18n")) || /\.test\.tsx?$/.test(file))),
    ...walk(join(repoRoot, "scripts"), (name) => /\.[cm]?js$/.test(name)),
  ]
  const config = ts.readConfigFile(join(webRoot, "tsconfig.app.json"), ts.sys.readFile)
  const { options } = ts.parseJsonConfigFileContent(config.config, ts.sys, webRoot)
  const program = ts.createProgram(files, { ...options, allowJs: true })
  const checker = program.getTypeChecker()
  const missing = new Set<string>(Object.keys(en))
  const errorCodes = ERROR_CODES.map(({ code }) => code)
  const templates: ts.TemplateExpression[] = []

  // Keys also travel through arrays, maps and helpers before reaching t().
  function visit(node: ts.Node) {
    if (ts.isStringLiteralLike(node)) missing.delete(node.text)
    if (ts.isTemplateExpression(node)) templates.push(node)
    ts.forEachChild(node, visit)
  }
  for (const file of files) visit(program.getSourceFile(file)!)
  // Resolve types only for templates whose fixed pieces fit a remaining key.
  for (const template of templates) {
    const head = template.head.text
    const parts = template.templateSpans.map((span) => span.literal.text)
    if (!head && !parts.some(Boolean)) continue
    const candidates = [...missing].filter((key) => key.startsWith(head) && parts.every((part) => key.includes(part)))
    if (!candidates.length) continue
    const slots = template.templateSpans.map(({ expression, literal }) => ({
      values: choices(checker.getNonNullableType(checker.getTypeAtLocation(expression))),
      suffix: literal.text,
    }))
    const match = pattern(head, slots, errorCodes)
    if (!match) continue
    for (const key of candidates) if (match.test(key)) missing.delete(key)
  }
  expect([...missing].sort()).toEqual([])
}, 60_000)
