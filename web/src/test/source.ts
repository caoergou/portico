import { readdirSync, readFileSync, statSync } from "node:fs"
import { join, resolve } from "node:path"

export const webRoot = resolve(import.meta.dirname, "../..")
export const repoRoot = resolve(webRoot, "..")

export function read(path: string): string {
  return readFileSync(path, "utf8")
}

export function walk(dir: string, match: (name: string) => boolean): string[] {
  return readdirSync(dir).flatMap((name) => {
    const full = join(dir, name)
    if (statSync(full).isDirectory()) return walk(full, match)
    return match(name) ? [full] : []
  })
}

// Custom properties declared directly in the first block that matches header.
export function cssVars(css: string, header: RegExp): Record<string, string> {
  const m = css.match(header)
  if (!m) throw new Error(`missing CSS block ${header}`)
  const out: Record<string, string> = {}
  for (const v of m[1].matchAll(/(--[\w-]+)\s*:\s*([^;{}]+)/g)) out[v[1]] = v[2].trim().toLowerCase()
  return out
}
