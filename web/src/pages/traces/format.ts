/** Adds line breaks to JSON for reading. Every token stays as the provider wrote it; anything else is returned unchanged. */
export function readableJSON(text: string): string {
  try { JSON.parse(text) } catch { return text }
  let depth = 0
  const line = () => "\n" + "  ".repeat(depth)
  const tokens = text.match(/"(?:[^"\\]|\\.)*"|[{}[\],:]|[^\s"{}[\],:]+/g) ?? []
  return tokens.map((token, i) => {
    const next = tokens[i + 1]
    if (token === "{" || token === "[") {
      if (next === "}" || next === "]") return token
      depth++
      return token + line()
    }
    if (token === "}" || token === "]") {
      if (tokens[i - 1] === "{" || tokens[i - 1] === "[") return token
      depth--
      return line() + token
    }
    return token === "," ? token + line() : token === ":" ? ": " : token
  }).join("")
}

export const fileSize = (bytes: number, locale: string) => bytes < 1024 ? `${bytes} B`
  : `${(bytes / 1024).toLocaleString(locale, { maximumFractionDigits: 1 })} KB`
