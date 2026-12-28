// A small tokenizer for the snippets this portal generates. It only picks
// colors: joining the pieces always gives back the exact source.
export type Syntax = "shell" | "powershell" | "python" | "typescript" | "json" | "toml" | "yaml"
export type Kind = "comment" | "string" | "name" | "keyword" | "number" | "plain"
export type Token = { text: string; kind: Kind }

const number = String.raw`(?<number>(?<![\w.-])\d+(?:\.\d+)?(?![\w.-]))`
const double = String.raw`"(?:[^"\\\n]|\\.)*"`
const rules: Record<Syntax, RegExp> = {
  shell: new RegExp(String.raw`(?<comment>(?<![^\s])#.*)|(?<string>'[^']*'(?:\\''[^']*')*|${double})|(?<name>\$\w+|\b[A-Z_]{3,}(?==)|(?<=\s)--?[a-zA-Z][\w-]*)|(?<keyword>(?<=^|\n|\|\| |&& |\( *)(?:curl|chmod|xattr|export|gemini)\b)|${number}`, "g"),
  powershell: new RegExp(String.raw`(?<comment>(?<![^\s])#.*)|(?<string>'(?:[^'‘’‚‛]|['‘’‚‛]{2})*'|"[^"\n]*")|(?<name>\$(?:env:)?\w+|(?<=\s)--?[a-zA-Z][\w-]*)|(?<keyword>\b(?:if|try|finally|throw)\b|\b(?:Invoke-RestMethod|Unblock-File)\b)|${number}`, "g"),
  python: new RegExp(String.raw`(?<comment>#.*)|(?<string>${double})|(?<keyword>\b(?:import|from|print|False|True|None)\b)|(?<name>\b\w+(?==[^=]))|${number}`, "g"),
  typescript: new RegExp(String.raw`(?<comment>//.*)|(?<name>${double}(?=\s*:))|(?<string>${double})|(?<keyword>\b(?:const|if|throw|new|await|false|true|string)\b)|${number}`, "g"),
  json: new RegExp(String.raw`(?<name>${double}(?=\s*:))|(?<string>${double})|(?<keyword>\b(?:true|false|null)\b)|${number}`, "g"),
  toml: new RegExp(String.raw`(?<comment>#.*)|(?<keyword>(?<=^|\n)\[[^\]\n]+\])|(?<name>(?<=^|\n)[\w.-]+(?=\s*=))|(?<string>${double})|${number}`, "g"),
  yaml: new RegExp(String.raw`(?<comment>#.*)|(?<name>(?<=^|\n)[\w-]+(?=:))|(?<string>${double})|${number}`, "g"),
}

export function tokenize(source: string, syntax: Syntax): Token[] {
  const tokens: Token[] = []
  const add = (text: string, kind: Kind) => { if (text) tokens.push({ text, kind }) }
  let end = 0
  for (const match of source.matchAll(rules[syntax])) {
    add(source.slice(end, match.index), "plain")
    const [text] = match
    const kind = Object.entries(match.groups ?? {}).find(([, value]) => value !== undefined)?.[0] as Kind
    // A quoted request body reads better as JSON than as one long string.
    if (kind === "string" && syntax !== "json" && text.startsWith("'{")) tokens.push(...tokenize(text, "json"))
    else add(text, kind)
    end = match.index + text.length
  }
  add(source.slice(end), "plain")
  return tokens
}
