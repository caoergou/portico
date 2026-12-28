import { join } from "node:path"
import { lazy } from "react"
import ts from "typescript"
import { build } from "vite"
import { describe, expect, it, vi } from "vitest"

import { en } from "@/i18n/en"
import { LOCALES } from "@/i18n"
import { zhCN } from "@/i18n/zh-CN"
import { PAGES } from "@/lib/routes"
import { cssVars, read, repoRoot, walk, webRoot } from "./source"

const src = join(webRoot, "src")

// Words that describe internal routing, not something a user acts on (INV-19).
const BANNED = /渠道|连接|部署|上游|\bchannels?\b|\bconnections?\b|\bdeployments?\b|\bupstreams?\b/i

// Text a user can read in TSX: JSX text, and the string props that reach the screen.
function visibleText(source: string): string[] {
  const jsxText = [...source.matchAll(/>([^<>{}]*[A-Za-z一-鿿][^<>{}]*)</g)].map((m) => m[1])
  const props = [...source.matchAll(/\b(?:title|alt|placeholder|aria-label)="([^"]*)"/g)].map((m) => m[1])
  return [...jsxText, ...props].map((s) => s.trim()).filter(Boolean)
}

// The "Avoid" column of the glossary in DESIGN.md section 4. Entries with a
// qualifier ("凭证 for a member's key") depend on context and are left to review.
function retiredTerms(design: string): string[] {
  const start = design.indexOf("## 4. Glossary")
  const section = design.slice(start, design.indexOf("\n## ", start + 1))
  const rows = section.split("\n").filter((line) => line.startsWith("|")).slice(2)
  return rows
    .flatMap((row) => (row.split("|")[3] ?? "").split(/[,;]/))
    .map((term) => term.trim())
    .filter((term) => term && term !== "—" && !term.includes(" for "))
}

function termPattern(term: string): string {
  const escaped = term.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
  return /^[\x20-\x7e]+$/.test(term) ? `\\b${escaped}s?\\b` : escaped
}

const TERMS = retiredTerms(read(join(repoRoot, "DESIGN.md")))
const RETIRED = new RegExp(TERMS.map(termPattern).join("|"), "i")
// TSX text extraction also picks up code between generics, so only Chinese terms are checked there.
const RETIRED_CJK = new RegExp(TERMS.filter((t) => !/^[\x20-\x7e]+$/.test(t)).map(termPattern).join("|"))

// Double-quoted string literals outside line comments in a Go source file.
function goStrings(source: string): string[] {
  const code = source.split("\n").filter((line) => !line.trim().startsWith("//")).join("\n")
  return [...code.matchAll(/"((?:[^"\\\n]|\\.)*)"/g)].map((m) => m[1])
}

describe("interface copy", () => {
  it("avoids internal routing words in every locale", () => {
    for (const [code, messages] of [["en", en], ["zh-CN", zhCN]] as const) {
      for (const [key, value] of Object.entries(messages)) expect(value, `${code} ${key}`).not.toMatch(BANNED)
    }
  })

  it("avoids internal routing words in text written into components", () => {
    const files = walk(src, (n) => n.endsWith(".tsx")).filter((f) => !f.includes(join("components", "ui")))
    expect(files.length).toBeGreaterThan(0)
    for (const file of files) {
      for (const text of visibleText(read(file))) expect(text, file).not.toMatch(BANNED)
    }
  })

  it("catches a banned word", () => {
    expect(visibleText('<p title="Add upstream">Connect a channel</p>').some((t) => BANNED.test(t))).toBe(true)
    expect("新增渠道").toMatch(BANNED)
  })

  it("uses no retired glossary term in any locale", () => {
    for (const [code, messages] of Object.entries(LOCALES)) {
      for (const [key, value] of Object.entries(messages)) expect(value, `${code} ${key}`).not.toMatch(RETIRED)
    }
  })

  it("names providers, never routes, on the Models page", () => {
    for (const [code, messages] of Object.entries(LOCALES)) {
      for (const [key, value] of Object.entries(messages)) {
        if (key.startsWith("models.")) expect(value, `${code} ${key}`).not.toMatch(/线路|\broutes?\b/i)
      }
    }
  })

  it("uses no retired glossary term in components or gateway messages", () => {
    const files = walk(src, (n) => n.endsWith(".tsx")).filter((f) => !f.includes(join("components", "ui")))
    for (const file of files) {
      for (const text of visibleText(read(file))) expect(text, file).not.toMatch(RETIRED_CJK)
    }
    const literals = goStrings(read(join(repoRoot, "internal", "gateway", "errors_catalog.go")))
    expect(literals.length).toBeGreaterThan(50)
    for (const text of literals) expect(text, "errors_catalog.go").not.toMatch(RETIRED)
  })

  it("reads the retired terms from the glossary and catches each kind", () => {
    const terms = retiredTerms(read(join(repoRoot, "DESIGN.md")))
    expect(terms).toEqual(expect.arrayContaining(["槽位", "预算池", "待核对", "切备", "支持团队", "slot"]))
    expect(terms.some((t) => t.includes(" for "))).toBe(false)
    expect("添加模型槽位").toMatch(RETIRED)
    expect("Model slots").toMatch(RETIRED)
    expect("Timeslot").not.toMatch(RETIRED)
    expect(goStrings('// "槽位"\nx := map[string]string{"zh-CN": "部门预算池"}')).toEqual(["zh-CN", "部门预算池"])
  })
})


describe("page styling", () => {
  const pages = walk(join(src, "pages"), (n) => /\.(tsx?|css)$/.test(n) && !n.endsWith(".test.ts"))

  it("uses no literal colors in pages", () => {
    expect(pages.length).toBeGreaterThan(0)
    for (const file of pages) {
      const body = read(file)
      expect(body, file).not.toMatch(/#[0-9a-fA-F]{3,8}\b/)
      expect(body, file).not.toMatch(/\b(?:rgba?|hsla?|oklch)\(/)
    }
  })

  it("uses no arbitrary Tailwind values in pages", () => {
    for (const file of pages) expect(read(file), file).not.toMatch(/-\[[^\]]+\]/)
  })

  it("leaves the outer width to PortalPage", () => {
    const tags = pages.flatMap((file) => [...read(file).matchAll(/<PortalPage\b[^>]*/g)].map((m) => ({ file, tag: m[0] })))
    expect(tags.length).toBeGreaterThan(0)
    for (const { file, tag } of tags) expect(tag, file).not.toMatch(/\bwidth=/)
    for (const file of pages) expect(read(file), file).not.toMatch(/\bmax-w-(?:220|280)\b/)

    const shell = read(join(src, "components", "portal.tsx"))
    const page = shell.slice(shell.indexOf("export function PortalPage("), shell.indexOf("export type PortalTabItem"))
    expect(page.match(/\bmax-w-[\w-]+/g)).toEqual(["max-w-280", "max-w-280"])
  })
})

// Every date on screen comes from lib/time, which always knows the zone.
describe("dates and times", () => {
  const files = walk(src, (n) => /\.tsx?$/.test(n) && !n.includes(".test.")).filter((f) => !f.includes(join("components", "ui")) && !f.endsWith(join("lib", "time.ts")))
  // What a page would write to make its own date. Numbers use toLocaleString too, so its receiver is checked by type below.
  const OWN_DATE = /\bDateTimeFormat\b|\bRelativeTimeFormat\b|\.toLocale(?:Date|Time)String\b|\.to(?:Date|Time|UTC)String\(|"sv-SE"|\b(?:dateStyle|timeStyle|timeZoneName)\b|\.get(?:UTC)?(?:Hours|Minutes|Seconds)\(|\.get(?:Date|Day|Month|FullYear)\(|\.toISOString\(\)\.(?:slice|sub|split|replace)|(?:_at|_until|created|last_used|last_seen|\.(?:time|from|to|at|since|until|start|end|day_start|date))\)?!?\??\.(?:slice|split|substring|substr|replace)\(/

  // Calls of toLocaleString on a Date, whatever the variable is called.
  function dateStrings(names: string[], extra: Record<string, string> = {}) {
    const options: ts.CompilerOptions = { target: ts.ScriptTarget.ESNext, module: ts.ModuleKind.ESNext, moduleResolution: ts.ModuleResolutionKind.Bundler,
      jsx: ts.JsxEmit.ReactJSX, skipLibCheck: true, noEmit: true, strict: true, types: [], paths: { "@/*": [join(src, "*")] } }
    const host = ts.createCompilerHost(options)
    const { fileExists, readFile, getSourceFile } = host
    host.fileExists = (name) => name in extra || fileExists(name)
    host.readFile = (name) => extra[name] ?? readFile(name)
    host.getSourceFile = (name, version) => name in extra ? ts.createSourceFile(name, extra[name], version) : getSourceFile(name, version)
    const program = ts.createProgram(names, options, host), checker = program.getTypeChecker()
    const found: string[] = []
    let calls = 0
    for (const name of names) {
      const source = program.getSourceFile(name)!
      const visit = (node: ts.Node) => {
        if (ts.isPropertyAccessExpression(node) && node.name.text === "toLocaleString") {
          calls++
          const type = checker.getNonNullableType(checker.getTypeAtLocation(node.expression))
          if (!(type.flags & ts.TypeFlags.NumberLike)) found.push(`${name}: ${node.getText(source)}`)
        }
        ts.forEachChild(node, visit)
      }
      visit(source)
    }
    return { found, calls }
  }

  it("are formatted only by the shared helper", () => {
    expect(files.length).toBeGreaterThan(100)
    for (const file of files) expect(read(file), file).not.toMatch(OWN_DATE)
    const { found, calls } = dateStrings(files)
    expect(found).toEqual([])
    expect(calls).toBeGreaterThan(20)
    // It resolves the types of every page, which takes seconds on a busy machine.
  }, 60_000)

  it("catches each way a page can format its own", () => {
    for (const code of ["new Intl.DateTimeFormat(locale)", "new Date(x).toLocaleDateString()", "d.toLocaleTimeString(locale)", 'd.toLocaleString("sv-SE")',
      "now.getHours()", "new Date().toISOString().slice(0, 10)", "key.expires_at!.slice(0, 10)", "view.keyMonth.from.slice(0, 10)", "range?.to?.split(\"T\")", "row.at.substring(0, 10)", '{ timeStyle: "short" }']) expect(code).toMatch(OWN_DATE)
    for (const code of ["count.toLocaleString(locale)", "new Date(at).toISOString()", "time.full(row.time)"]) expect(code).not.toMatch(OWN_DATE)
    const page = join(src, "example.ts")
    const { found } = dateStrings([page], { [page]: "const seen = new Date(0), n = 3\nexport const a = seen.toLocaleString(), b = n.toLocaleString()" })
    expect(found).toEqual([`${page}: seen.toLocaleString`])
  }, 60_000)

})

// Every duration on screen comes from lib/time too. A page could write a unit of its own, or take a text that has one.
describe("durations", () => {
  const UNIT = "(?:ms|s|secs?|seconds?|mins?|minutes?|毫秒|秒钟?|分钟?(?!桶))(?![A-Za-z_-])"
  const AFTER_VALUE = new RegExp(`^\\s*${UNIT}`), ALONE = /^(?:\s+(?:s|min)|\s*(?:ms|毫秒|秒|分钟?))\s*$/
  const UNIT_TEXT = new RegExp(`\\{\\d\\}\\s*${UNIT}`)
  // These name a choice of the reader or the step of a chart. Nothing was measured.
  const NOT_MEASURED = ["traces.stepMinute", "refresh.seconds", "refresh.short"]
  // A unit after a value in a template or in JSX, or a unit as a text of its own.
  function ownUnits(source: string): string[] {
    const found: string[] = []
    const visit = (node: ts.Node) => {
      // `usage.${name}s` is the key of a text.
      const key = ts.isTemplateSpan(node) && /^[a-z]\w*\.$/.test(node.parent.head.text)
      if (ts.isTemplateSpan(node) && !key && AFTER_VALUE.test(node.literal.text) || ts.isStringLiteralLike(node) && ALONE.test(node.text)) found.push(node.getText())
      if (ts.isJsxElement(node) || ts.isJsxFragment(node)) node.children.forEach((child, i) => {
        if (i && ts.isJsxText(child) && ts.isJsxExpression(node.children[i - 1]) && AFTER_VALUE.test(child.text)) found.push(node.getText())
      })
      ts.forEachChild(node, visit)
    }
    visit(ts.createSourceFile("page.tsx", source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX))
    return found
  }
  const unitTexts = (messages: Record<string, string>) => Object.entries(messages)
    .filter(([key, text]) => !key.startsWith("time.") && UNIT_TEXT.test(text)).map(([key]) => key)

  it("are written only by the shared helper", () => {
    const files = walk(src, (n) => /\.tsx?$/.test(n) && !n.includes(".test."))
      .filter((f) => !f.includes(join("components", "ui")) && !f.includes(join(src, "i18n")) && !f.endsWith(join("lib", "time.ts")))
    expect(files.length).toBeGreaterThan(100)
    for (const file of files) expect(ownUnits(read(file)), file).toEqual([])
    // It parses every page, which takes seconds on a busy machine.
  }, 30_000)

  it("have no text with a unit of its own in any language", () => {
    for (const [code, messages] of Object.entries(LOCALES)) {
      for (const key of unitTexts(messages)) expect(NOT_MEASURED, `${code} ${key}: ${messages[key as keyof typeof messages]}`).toContain(key)
    }
  })

  it("catches each way a page can write its own", () => {
    for (const code of ["`${v} ms`", "<p>{probe.elapsed_ms} ms</p>", "`${v} 毫秒`", "`${left}s`", "`${m} min ${s} s`", 'value + " ms"', "ready ? 'ms' : unit"]) expect(ownUnits(code), code).not.toEqual([])
    for (const code of ["formatDuration(probe.elapsed_ms, locale, t)", "exactDuration(row.latency_ms, locale, t)", "`${name}s_${id}`", "t(`usage.${name}s`)", "`${a} steps`", "<p>{count} models</p>"]) expect(ownUnits(code), code).toEqual([])
    expect(unitTexts({ "a.ms": "Passed · {0} ms", "a.s": "{0}s left", "a.min": "{0} 分 {1} 秒", "a.zh": "剩余 {0} 秒", "time.s": "{0} s", "a.bucket": "峰值 {0} · {1}分桶", "a.steps": "{0} steps" }))
      .toEqual(["a.ms", "a.s", "a.min", "a.zh"])
  })
})

type Tag = { name: string; classes: string[] }

// Every JSX tag with the class names written in its className, one entry per string.
function jsxTags(source: string): Tag[] {
  const tags: Tag[] = []
  const strings = (node: ts.Node): string[] => {
    const own = ts.isStringLiteralLike(node) || ts.isTemplateHead(node) || ts.isTemplateMiddleOrTemplateTail(node) ? [node.text] : []
    const inner: string[] = []
    ts.forEachChild(node, (child) => { inner.push(...strings(child)) })
    return [...own, ...inner]
  }
  const visit = (node: ts.Node) => {
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const attr = node.attributes.properties.find((p) => ts.isJsxAttribute(p) && p.name.getText() === "className")
      tags.push({ name: node.tagName.getText(), classes: attr ? strings(attr) : [] })
    }
    ts.forEachChild(node, visit)
  }
  visit(ts.createSourceFile("page.tsx", source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX))
  return tags
}

describe("shared controls and headings", () => {
  const CONTROLS = new Set(["Button", "Input", "NativeSelect", "SelectTrigger", "Toggle", "ToggleGroupItem", "DropdownMenuItem"])
  const files = walk(src, (n) => n.endsWith(".tsx") && !n.includes(".test.")).filter((f) => !f.includes(join("components", "ui")))
  // A control whose text may wrap has h-auto and may keep a minimum.
  const ownHeight = ({ name, classes }: Tag) => CONTROLS.has(name) && classes.some((text) =>
    /(?:^|[\s:])(?:h|size)-[\d[]/.test(text) || (!/\bh-auto\b/.test(text) && /(?:^|[\s:])min-h-[\d[]/.test(text)))
  const ownScale = ({ name, classes }: Tag) => name === "Heading" && classes.some((text) =>
    /(?:^|[\s:])(?:font-|text-(?:xs|sm|base|lg|\d?xl|page-title|kpi-hero|\[))/.test(text))

  it("uses Heading and NativeSelect, and sets no control height or heading size in a page", () => {
    let controls = 0
    for (const file of files) {
      for (const tag of jsxTags(read(file))) {
        if (CONTROLS.has(tag.name)) controls++
        if (!file.endsWith(join("components", "heading.tsx"))) expect(tag.name, file).not.toMatch(/^(?:h[1-6]|select)$/)
        expect(ownHeight(tag), `${file}: <${tag.name} className="${tag.classes.join(" ")}">`).toBe(false)
        expect(ownScale(tag), `${file}: <Heading className="${tag.classes.join(" ")}">`).toBe(false)
      }
    }
    expect(controls).toBeGreaterThan(100)
    // It parses every page, which takes seconds on a busy machine.
  }, 30_000)

  const TOGGLE_GROUPS = [
    "components/demo-notice.tsx", "components/filters.tsx", "pages/cli.tsx", "pages/cli/other-ways.tsx", "pages/keys/tools.tsx",
    "pages/models/activity.tsx", "pages/overview.tsx", "pages/people/groups.tsx", "pages/reference/blocks.tsx", "pages/sessions/timeline.tsx",
    "pages/setup.tsx", "pages/tools.tsx", "pages/tools/manual.tsx", "pages/tools/os-toggle.tsx", "pages/usage/trend.tsx",
    "pages/vendors/artwork.tsx", "pages/vendors/subscriptions.tsx",
  ]
  const TOGGLES = [
    "pages/models/activity.tsx", "pages/sessions/view.tsx", "pages/traces/cost-reasons.tsx", "pages/vendors/catalog.tsx",
    "pages/vendors/official-prices.tsx",
  ]
  const SELECTS = [
    "components/billing-group-field.tsx", "components/filters.tsx", "pages/cli.tsx", "pages/connect/actions.tsx", "pages/keys/create.tsx", "pages/models/add.tsx",
    "pages/models/features.tsx", "pages/models/slots.tsx", "pages/people/actions.tsx", "pages/people/group-models.tsx", "pages/reference/fields.tsx",
    "pages/sessions/compare-runs.tsx", "pages/sessions/timeline.tsx", "pages/sessions/view.tsx", "pages/settings/diagnostics.tsx",
    "pages/settings/editor.tsx", "pages/settings/instance.tsx", "pages/tools.tsx", "pages/tools/installer.tsx", "pages/usage/trend.tsx", "pages/vendors/account-pools.tsx",
    "pages/vendors/catalog.tsx", "pages/vendors/options.tsx",
  ]

  // One control for each purpose on every page (DESIGN.md §1.3). A new page passes values to these components.
  it("leaves the period, the refresh button and the filters of a page to their shared components", () => {
    const sources = files.map((file) => ({ name: file.slice(src.length + 1).replaceAll("\\", "/"), code: read(file) }))
    const using = (pattern: RegExp) => sources.filter(({ code }) => pattern.test(code)).map(({ name }) => name).sort()
    expect(using(/<RefreshButton\b/)).toEqual(["components/portal.tsx"])
    // The two pages read a catalog from outside, which is another action.
    expect(using(/\bRefreshCw(?:Icon)?\b/)).toEqual(["components/refresh-button.tsx", "pages/settings/instance.tsx", "pages/vendors/detail.tsx"])
    expect(using(/<PeriodCalendar\b/)).toEqual(["components/period-menu.tsx"])
    expect(using(/components\/ui\/calendar"/)).toEqual(["components/period-calendar.tsx"])
    // The day on which a key ends is no period.
    expect(using(/\btype="(?:date|datetime-local|week|month)"/)).toEqual(["pages/keys/create.tsx"])
    expect(using(/<Filter(?:Chips|Sheet|Menu)\b/)).toEqual(["components/filters.tsx"])
    // A select beside a search is a filter of its own. Three panels where models or accounts are ticked keep one, because a
    // sheet does not open over a panel, and the fields of the API reference fill in an example.
    const selects = sources.filter(({ code }) => /<SearchBox\b/.test(code) && /<(?:Native)?Select\b/.test(code)).map(({ name }) => name).sort()
    expect(selects).toEqual(["pages/people/group-models.tsx", "pages/reference/fields.tsx", "pages/vendors/account-pools.tsx", "pages/vendors/catalog.tsx"])
    // Without its icon a refresh button still has its word. Here an error, an empty list or a held draft reads again.
    expect(using(/"\w+\.refresh"/)).toEqual(["components/refresh-button.tsx", "pages/models/draft-review.tsx", "pages/sessions/control.tsx", "pages/sessions/view.tsx", "pages/vendors.tsx", "pages/vendors/subscription-decision.tsx"])
    // What looks like a period or a filter in a page is one of these. A file is added here only for a switch between
    // two views or the field of a form. A period belongs in PeriodMenu, a filter in ListFilters or CountFilter.
    expect(using(/<ToggleGroup\b/)).toEqual(TOGGLE_GROUPS)
    expect(using(/<Toggle\b/)).toEqual(TOGGLES)
    expect(using(/<(?:Native)?Select\b/)).toEqual(SELECTS)
  })

  it("catches each kind and leaves other code alone", () => {
    const tags = (jsx: string) => jsxTags(`const x = <>${jsx}</>`)
    expect(tags(`<Button title='a > b' className={on ? "px-2 max-md:h-11" : ""} />`).some(ownHeight)).toBe(true)
    expect(tags('<Input className={cn("w-full", `min-h-11 ${x}`)} />').some(ownHeight)).toBe(true)
    expect(tags('<Button className="h-auto min-h-9" data-testid="size-2"><X className="size-4" /></Button>').some(ownHeight)).toBe(false)
    expect(tags('<Heading level={2} className="mt-2 text-xl" />').some(ownScale)).toBe(true)
    expect(tags('<Heading level={2} className="mt-2 text-warning" />').some(ownScale)).toBe(false)
    expect(jsxTags("// was <h2>\nconst x = <p />").map((t) => t.name)).toEqual(["p"])
  })
})

// Record the actual lazy components even when several routes share one page.
vi.mock("react", { spy: true })

describe("route loading", () => {
  it("registers every page through React.lazy", async () => {
    const { PAGE_COMPONENTS } = await import("@/pages")
    for (const { id } of PAGES) expect(lazy, id).toHaveReturnedWith(PAGE_COMPONENTS[id])
  })

  it("keeps page components out of the shell and the calendar off member and status pages", async () => {
    const result = await build({ root: webRoot, logLevel: "error", build: { write: false } })
    if (!("output" in result)) throw new Error("expected a single web build")
    const chunks = result.output.filter((item) => item.type === "chunk")
    const shell = chunks.find((chunk) => chunk.isEntry)
    if (!shell) throw new Error("missing web entry")

    const app = chunks.find(chunk => chunk.isDynamicEntry && chunk.facadeModuleId?.endsWith("/src/App.tsx"))
    if (!app) throw new Error("missing lazy portal shell")

    // Follow only eager imports, including shared chunks whose names change between builds.
    const coldLoad = (page: string) => {
      const entry = chunks.find((chunk) => chunk.isDynamicEntry && chunk.facadeModuleId?.endsWith(`/src/pages/${page}.tsx`))
      if (!entry) throw new Error(`missing lazy entry for ${page}`)
      const files = new Set([shell.fileName, entry.fileName])
      const standalone = page === "setup" || page === "invite"
      if (!standalone) files.add(app.fileName)
      const modules: string[] = []
      for (const file of files) {
        const chunk = chunks.find((c) => c.fileName === file)
        if (!chunk) throw new Error(`missing script ${file}`)
        for (const dependency of chunk.imports) files.add(dependency)
        modules.push(...chunk.moduleIds)
      }
      expect(modules.some(id => id.endsWith("/src/App.tsx")), page).toBe(!standalone)
      return modules
    }

    const status = coldLoad("status")
    const calendar = /\/(?:react-day-picker\/|(?:calendar|period-calendar)\.tsx$)/
    for (const name of ["connect", "tools", "cli", "cli-login", "usage", "keys", "reference", "signin", "invite", "setup"]) {
      const member = coldLoad(name)
      const entries = member.filter((id) => /\/src\/pages\/[^/]+\.tsx$/.test(id))
      expect(entries, name).toEqual([expect.stringContaining("/src/pages/" + name + ".tsx")])
      expect(member.find((id) => calendar.test(id)), name).toBeUndefined()
      expect(member.find((id) => id.endsWith("/legacy-page.tsx")), name).toBeUndefined()
    }
    expect(status.find((id) => calendar.test(id)), "status page").toBeUndefined()
    // Overview has a calendar too, and reads it when the menu of the period opens.
    expect(coldLoad("overview").find((id) => calendar.test(id)), "overview").toBeUndefined()
    expect(chunks.flatMap((chunk) => chunk.moduleIds).some((id) => id.endsWith("/period-calendar.tsx"))).toBe(true)
  }, 30000)
})

describe("shell safety", () => {
  const files = walk(src, (n) => /\.(tsx?|css)$/.test(n) && !n.endsWith(".test.ts")).filter(
    (f) => !f.includes(join("components", "ui")),
  )

  it("writes no raw HTML", () => {
    for (const file of files) expect(read(file), file).not.toMatch(/innerHTML|dangerouslySetInnerHTML/)
  })

  it("does not embed documents or accept navigation via browser messages", () => {
    for (const file of files) {
      expect(read(file), file).not.toMatch(/<iframe\b|\bpostMessage\s*\(|\bonmessage\b|addEventListener\s*\(\s*["'\x60]message["'\x60]/i)
    }
  })
})

describe("design tokens", () => {
  // Pin both values approved before retiring the old stylesheet.
  const tokens: [name: string, light: string, dark: string][] = [
    ["--background", "#fcfcfa", "#101013"],
    ["--foreground", "#252421", "#f4f4f6"],
    ["--primary", "#534aa6", "#b6adff"],
    ["--primary-foreground", "#ffffff", "#15122b"],
    ["--ring", "#534aa6", "#b6adff"],
    ["--muted-foreground", "#67635b", "#9898a3"],
    ["--border", "#e3e0d9", "#2a2a32"],
    ["--input", "#c9c5bc", "#3c3c46"],
    ["--destructive", "#b0302f", "#ff9a98"],
    ["--destructive-soft", "#fdeeee", "#321c1e"],
    ["--success", "#1f6b42", "#7fcb9d"],
    ["--success-soft", "#e9f5ee", "#16281f"],
    ["--warning", "#8a5a00", "#eec06d"],
    ["--warning-soft", "#fdf3dc", "#2c2415"],
  ]
  const web = read(join(src, "index.css"))
  const light = cssVars(web, /\n:root\s*\{([^}]*)\}/)
  const dark = cssVars(web, /\n\.dark\s*\{([^}]*)\}/)
  it.each(tokens)("keeps %s in both themes", (name, day, night) => {
    expect(light[name]).toBe(day)
    expect(dark[name]).toBe(night)
  })
})
