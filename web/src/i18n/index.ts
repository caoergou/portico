import * as React from "react"

import { en, type MessageKey } from "./en"
import { readPref, writePref, LOCALE_KEY } from "@/lib/prefs"

type Dictionary = Record<MessageKey, string>
// Account pages show the next language's own name before it is selected.
const zhCN: Dictionary = { ...en, "shell.language_name": "中文" }
export const LOCALES = { en, "zh-CN": zhCN } satisfies Record<string, Dictionary>
export type Locale = keyof typeof LOCALES
const registeredLocales = () => Object.keys(LOCALES) as Locale[]

const loaders = new Map<Locale, () => Promise<Dictionary>>([
  ["zh-CN", () => import("./zh-CN").then(module => module.zhCN)],
])

async function loadLocale(code: Locale) {
  const load = loaders.get(code)
  if (!load) return
  // Replace the preview entirely so missing keys remain visible to parity checks.
  const dictionaries: Record<Locale, Dictionary> = LOCALES
  dictionaries[code] = await load()
  loaders.delete(code)
}

// A server render can select any language synchronously and never runs effects.
if (import.meta.env.SSR) await Promise.all([...loaders.keys()].map(loadLocale))

export function followingLocale(locale: Locale): Locale {
  const tags = registeredLocales()
  return tags[(tags.indexOf(locale) + 1) % tags.length]
}

// Prefer saved choice, then browser languages, then English.
export function pickLocale(preferences: readonly (string | null | undefined)[]): Locale {
  const tags = registeredLocales()
  for (const raw of preferences) {
    const tag = (raw ?? "").toLowerCase()
    if (!tag) continue
    const exact = tags.find(code => code.toLowerCase() === tag)
    if (exact) return exact
    const language = tag.split(/[-_]/)[0]
    const related = tags.find(code => code.toLowerCase().split("-")[0] === language)
    if (related) return related
  }
  return "en"
}

export function translate(locale: Locale, key: MessageKey, ...args: (string | number)[]): string {
  const text = LOCALES[locale][key] ?? en[key]
  return args.reduce<string>((s, v, i) => s.split(`{${i}}`).join(String(v)), text)
}

type I18n = {
  locale: Locale
  setLocale: (l: Locale) => Promise<void>
  t: (key: MessageKey, ...args: (string | number)[]) => string
}
const I18nContext = React.createContext<I18n | null>(null)

export function I18nProvider({ children }: { children: React.ReactNode }) {
  const [locale, setLocaleState] = React.useState<Locale>(() =>
    pickLocale([readPref(LOCALE_KEY), ...(typeof navigator === "undefined" ? [] : navigator.languages)]),
  )
  const [ready, setReady] = React.useState(() => !loaders.has(locale))
  const selection = React.useRef<Promise<void> | null>(null)
  const select = React.useCallback(async (next: Locale, source: "boot" | "switch") => {
    const pending = loadLocale(next)
    selection.current = pending
    try {
      await pending
    } catch {
      // At boot use English. A failed switch keeps the current page and preference.
      if (source === "switch") return
      next = "en"
    }
    if (selection.current !== pending) return
    if (source === "switch") writePref(LOCALE_KEY, next)
    setLocaleState(next)
    setReady(true)
  }, [])
  React.useLayoutEffect(() => {
    if (ready) document.documentElement.lang = locale
    else void select(locale, "boot")
    return () => { selection.current = null }
  }, [locale, ready, select])
  const value = React.useMemo<I18n>(
    () => ({
      locale,
      setLocale: next => select(next, "switch"),
      t: (key, ...args) => translate(locale, key, ...args),
    }),
    [locale, select],
  )
  if (!ready) return React.createElement("div", { "aria-busy": true, className: "m-6 h-8 animate-pulse bg-muted" })
  return React.createElement(I18nContext.Provider, { value }, children)
}

export function useI18n(): I18n {
  const value = React.useContext(I18nContext)
  if (!value) throw new Error("useI18n outside I18nProvider")
  return value
}

const ZH_CATALOG_LOCALES = new Set<string>(["zh-CN"])

export function localizedCopy(locale: Locale, enText?: string, zhText?: string): string | undefined {
  return ZH_CATALOG_LOCALES.has(locale) ? (zhText || enText) : (enText || zhText)
}

export function localizedList(locale: Locale, enItems?: string[], zhItems?: string[]): string[] {
  if (ZH_CATALOG_LOCALES.has(locale)) return (zhItems?.length ? zhItems : enItems) ?? []
  return (enItems?.length ? enItems : zhItems) ?? []
}

export function localizedRecord(
  map: Record<string, string> | undefined,
  fallback: string,
  preference?: string,
): string {
  if (!map) return fallback
  const loc = pickLocale([preference])
  if (map[loc]) return map[loc]
  const primary = loc.toLowerCase().split("-")[0]
  for (const [k, v] of Object.entries(map)) {
    if (v && k.toLowerCase().split("-")[0] === primary) return v
  }
  return map.en || fallback
}
