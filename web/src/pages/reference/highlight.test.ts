import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it } from "vitest"
import { I18nProvider } from "@/i18n"
import { CopyValue, Example } from "./blocks"
import { example, protocols, type Format, type Protocol } from "./examples"
import { tokenize, type Syntax } from "./highlight"

const hostile = "it's \"$HOME\" $(echo `id`) # <img src=x onerror=1> \\ 你好"
const syntaxes: Record<Format, Syntax> = { curl: "shell", python: "python", typescript: "typescript", powershell: "powershell" }
const join = (source: string, syntax: Syntax) => tokenize(source, syntax).map((token) => token.text).join("")

describe("code highlighting", () => {
  it("never adds, drops or reorders a character", () => {
    for (const protocol of Object.keys(protocols) as Protocol[]) {
      for (const [format, syntax] of Object.entries(syntaxes) as [Format, Syntax][]) {
        const source = example("https://fixture.test", protocol, hostile, format, hostile)
        expect(join(source, syntax)).toBe(source)
      }
    }
    for (const syntax of ["shell", "powershell", "python", "typescript", "json", "toml", "yaml"] as const) {
      for (const source of ["", "\n", hostile, "'open", '"open', "a = \"b\" # c\n[x.y]\n", hostile.repeat(50)]) {
        expect(join(source, syntax)).toBe(source)
      }
    }
  })

  it("marks the parts a reader edits", () => {
    const kinds = (source: string, syntax: Syntax) => tokenize(source, syntax).filter((t) => t.kind !== "plain").map((t) => [t.kind, t.text])
    expect(kinds("curl 'https://x.test' -H \"a: $KEY\"", "shell")).toEqual([
      ["keyword", "curl"], ["string", "'https://x.test'"], ["name", "-H"], ["string", '"a: $KEY"'],
    ])
    expect(kinds("import os # note\nm(max_tokens=256)", "python")).toEqual([
      ["keyword", "import"], ["comment", "# note"], ["name", "max_tokens"], ["number", "256"],
    ])
    expect(kinds("--data '{\"model\": \"a\"}'", "shell")).toContainEqual(["name", '"model"'])
  })

  it("contains the focused language toggle beneath the sticky page header", () => {
    const html = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(Example, {
        base: "https://fixture.test",
        models: [{ id: "code", protocols: ["openai-chat"], claude: false }],
      }),
    }))
    const group = html.match(/<div[^>]*data-slot="toggle-group"[^>]*>/)?.[0]
    expect(group).toMatch(/\bisolate\b/)
    expect(html).toContain("TypeScript")
  })

  it("renders source as text, never as markup", () => {
    const html = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(CopyValue, { value: hostile, label: "x", syntax: "shell" }),
    }))
    expect(html).not.toContain("<img")
    expect(html).toContain("&lt;img")
  })
})
