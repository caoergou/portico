import { join } from "node:path"
import ts from "typescript"
import { expect, it } from "vitest"

import { en } from "@/i18n/en"
import { repoRoot, walk, webRoot } from "./source"

function escape(text: string) {
  return text.replace(/[.*+?^$(){}|[\]\\]/g, "\\$&")
}

// Server values can be open-ended. Keep those slots inside a named namespace,
// but narrow each finite slot to the values the caller can actually supply.
function pattern(template: ts.TemplateExpression, checker: ts.TypeChecker) {
  let source = escape(template.head.text)
  for (const span of template.templateSpans) {
    const type = checker.getNonNullableType(checker.getTypeAtLocation(span.expression))
    const members = type.isUnion() ? type.types : [type]
    if (members.every((t) => t.isStringLiteral() || t.isNumberLiteral())) {
      source += "(?:" + members.map((t) => escape(String(t.value))).join("|") + ")"
    } else {
      if (!template.head.text.includes(".")) return
      source += ".*"
    }
    source += escape(span.literal.text)
  }
  return new RegExp("^" + source + "$")
}

it("every message has a consumer outside the dictionaries", () => {
  const src = join(webRoot, "src")
  const files = [
    ...walk(src, (name) => /\.tsx?$/.test(name)).filter((file) =>
      !file.startsWith(join(src, "i18n")) || /\.test\.tsx?$/.test(file)),
    ...walk(join(repoRoot, "scripts"), (name) => /\.[cm]?js$/.test(name)),
  ]
  const config = ts.readConfigFile(join(webRoot, "tsconfig.app.json"), ts.sys.readFile)
  const { options } = ts.parseJsonConfigFileContent(config.config, ts.sys, webRoot)
  const program = ts.createProgram(files, { ...options, allowJs: true })
  const checker = program.getTypeChecker()
  const missing = new Set<string>(Object.keys(en))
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
    const match = pattern(template, checker)
    if (!match) continue
    for (const key of candidates) if (match.test(key)) missing.delete(key)
  }
  expect([...missing].sort()).toEqual([])
}, 60_000)
