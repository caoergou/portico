import { join } from "node:path"
import ts from "typescript"
import { expect, it } from "vitest"

import { en } from "@/i18n/en"
import { ERROR_CODES } from "@/pages/reference/errors"
import { repoRoot, walk, webRoot } from "./source"

// Keep JavaScript's spelling of each finite alternative, including nullish values.
// A wider type leaves this slot open, subject to the namespace checks below.
function choices(type: ts.Type, checker: ts.TypeChecker) {
  const values = new Set<string>()
  for (const member of type.isUnion() ? type.types : [type]) {
    if (member.isLiteral()) {
      const value = member.value
      values.add(typeof value === "object" ? String(BigInt((value.negative ? "-" : "") + value.base10Value)) : String(value))
    } else if (member.flags & ts.TypeFlags.BooleanLiteral) {
      values.add(checker.isTypeAssignableTo(member, checker.getTrueType()) ? "true" : "false")
    } else if (member.flags & ts.TypeFlags.Null) values.add("null")
    else if (member.flags & ts.TypeFlags.Undefined) values.add("undefined")
    else if (!(member.flags & ts.TypeFlags.Never)) return
  }
  return values
}

it("keeps finite primitive slots distinct from open strings", () => {
  const checker = ts.createProgram([], { strict: true, noLib: true, types: [] }).getTypeChecker()
  const values = (type: ts.Type) => choices(type, checker)
  expect(values(checker.getStringLiteralType("fixed"))).toEqual(new Set(["fixed"]))
  expect(values(checker.getNumberLiteralType(-23))).toEqual(new Set(["-23"]))
  expect(values(checker.getBigIntLiteralType({ negative: true, base10Value: "90071992547409931" }))).toEqual(new Set(["-90071992547409931"]))
  expect(values(checker.getBooleanType())).toEqual(new Set(["true", "false"]))
  expect(values(checker.getFalseType())).toEqual(new Set(["false"]))
  expect(values(checker.getNullType())).toEqual(new Set(["null"]))
  expect(values(checker.getUndefinedType())).toEqual(new Set(["undefined"]))
  expect(values(checker.getStringType())).toBeUndefined()
})

type Slot = { values?: Set<string>; suffix: string }

function matches(key: string, head: string, slots: Slot[], errorCodes: Set<string>) {
  if (!key.startsWith(head)) return false
  // Keep each possible end of the matched prefix. A finite slot can supply
  // part or all of the namespace, even when adjacent slots have no separator.
  let offsets = new Set([head.length])
  for (const { values, suffix } of slots) {
    const next = new Set<number>()
    for (const start of offsets) {
      const prefix = key.slice(0, start)
      // The reference page only iterates its catalog despite code being a string.
      const allowed = values ?? (prefix === "reference.err." ? errorCodes : undefined)
      if (!allowed && prefix.indexOf(".") < 1) continue
      for (let end = start; end <= key.length - suffix.length; end++) {
        if (!key.startsWith(suffix, end)) continue
        if (!allowed || allowed.has(key.slice(start, end))) next.add(end + suffix.length)
      }
    }
    if (!next.size) return false
    offsets = next
  }
  return offsets.has(key.length)
}

it("narrows catalog lookups but keeps server values open", () => {
  const slot = [{ suffix: "" }]
  const codes = new Set(["listed", "example.code"])
  expect(matches("reference.err.listed", "reference.err.", slot, codes)).toBe(true)
  expect(matches("reference.err.retired", "reference.err.", slot, codes)).toBe(false)
  expect(matches("reference.err.exampleXcode", "reference.err.", slot, codes)).toBe(false)
  expect(matches("request.stage.new_stage", "request.stage.", slot, codes)).toBe(true)
  expect(matches("unrelated.key", "", slot, codes)).toBe(false)
})

it("accepts only the namespaces built by the finite slots before a server value", () => {
  const codes = new Set(["listed"])
  const server = { suffix: "" }
  const group = { values: new Set(["state"]), suffix: "." }
  const mixed = { values: new Set(["state.", "bare", "reference.err."]), suffix: "" }
  const ready = { values: new Set(["ready"]), suffix: "" }
  expect(matches("state.ready", "", [group, server], codes)).toBe(true)
  expect(matches("other.ready", "", [group, server], codes)).toBe(false)
  expect(matches("state.ready", "", [mixed, ready], codes)).toBe(true)
  expect(matches("state.other", "", [mixed, ready], codes)).toBe(false)
  expect(matches("state.other", "", [mixed, server], codes)).toBe(true)
  expect(matches("bare.other", "", [mixed, server], codes)).toBe(false)
  expect(matches("reference.err.listed", "", [mixed, server], codes)).toBe(true)
  expect(matches("reference.err.retired", "", [mixed, server], codes)).toBe(false)
})

it("every message has a literal or template reference outside the dictionaries", () => {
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
  const errorCodes = new Set(ERROR_CODES.map(({ code }) => code))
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
    const candidates = [...missing].filter((key) => key.startsWith(head) && parts.every((part) => key.includes(part)))
    if (!candidates.length) continue
    const slots = template.templateSpans.map(({ expression, literal }) => ({
      values: choices(checker.getTypeAtLocation(expression), checker),
      suffix: literal.text,
    }))
    for (const key of candidates) if (matches(key, head, slots, errorCodes)) missing.delete(key)
  }
  expect([...missing].sort()).toEqual([])
}, 60_000)
