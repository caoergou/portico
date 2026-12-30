import * as React from "react"
import { Languages, Moon, Sun } from "lucide-react"

import { PortalErrorView } from "@/components/portal"
import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { followingLocale, LOCALES, useI18n } from "@/i18n"
import { originMismatch, requestId } from "@/lib/portal"
import { useTheme } from "@/lib/theme"

type Page = { name: string; title: string; state: string; children: React.ReactNode }

export function AccountPage({ name, title, state, children }: Page) {
  const { t, locale, setLocale } = useI18n()
  const nextLocale = followingLocale(locale)
  const theme = useTheme()
  const dark = theme.effective === "dark"
  const main = React.useRef<HTMLElement>(null)
  React.useEffect(() => { document.title = title + " · Tollarch" }, [title])
  React.useEffect(() => {
    const clear = () => main.current?.querySelectorAll<HTMLInputElement>('input[type="password"]').forEach((el) => { el.value = "" })
    window.addEventListener("pagehide", clear)
    return () => window.removeEventListener("pagehide", clear)
  }, [])

  return (
    <main ref={main} data-testid={name + "-page"} data-state={state} className="mx-auto min-h-svh max-w-lg px-5 py-6 text-sm md:px-8 md:py-12">
      <header className="mb-8 flex items-center gap-2 border-b pb-4">
        <img src={dark ? "/tollarch-dark.svg" : "/tollarch-light.svg"} className="size-7" alt="" />
        <span className="mr-auto text-base font-semibold">Tollarch</span>
        <Button size="icon-lg" variant="ghost" onClick={theme.toggle}
          aria-label={t(dark ? "shell.theme_to_light" : "shell.theme_to_dark")}>{dark ? <Sun /> : <Moon />}</Button>
        <Button variant="ghost" lang={nextLocale}
          onClick={() => setLocale(nextLocale)}><Languages />{LOCALES[nextLocale]["shell.language_name"]}</Button>
      </header>
      <Heading level={1} className="mb-5">{title}</Heading>
      <div className="space-y-5 wrap-anywhere">{children}</div>
    </main>
  )
}

export function Field({ label, ...input }: React.ComponentProps<"input"> & { label: string }) {
  return (
    <label className="grid gap-1.5">
      {label}
      <Input {...input} className="border-muted-foreground" />
    </label>
  )
}

export function NewPassword() {
  const { t } = useI18n()
  return <Field label={t("signin.newPassword")} name="password" required type="password" minLength={10} maxLength={1024} autoComplete="new-password" />
}

export function AccountError({ message, error }: { message: string; error: unknown }) {
  const { t } = useI18n()
  if (originMismatch(error)) return <PortalErrorView error={error} />
  const id = requestId(error)
  return (
    <div role="alert" className="space-y-1">
      <p className="text-destructive">{message}</p>
      {id && <p className="font-mono text-xs text-muted-foreground">{t("shell.request_id", id)}</p>}
    </div>
  )
}

// Guard against duplicate form submission even before the first state update.
// Account writes are initiated only by user action and are never replayed.
export function useAccountAction() {
  const active = React.useRef<AbortController | null>(null)
  const [pending, setPending] = React.useState(false)
  const [error, setError] = React.useState<Error>()
  React.useEffect(() => {
    const stop = () => { active.current?.abort(); setPending(false) }
    window.addEventListener("pagehide", stop)
    return () => {
      window.removeEventListener("pagehide", stop)
      active.current?.abort()
    }
  }, [])
  async function run(action: (signal: AbortSignal) => Promise<void>) {
    if (active.current) return
    const ctrl = new AbortController()
    active.current = ctrl
    setPending(true)
    setError(undefined)
    try {
      await action(ctrl.signal)
    } catch (e) {
      if (!ctrl.signal.aborted) setError(e instanceof Error ? e : new Error())
    } finally {
      active.current = null
      if (!ctrl.signal.aborted) setPending(false)
    }
  }
  return { pending, error, run }
}
