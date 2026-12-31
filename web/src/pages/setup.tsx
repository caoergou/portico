import * as React from "react"
import { ArrowRight, Check, Copy, Download, Eye, EyeOff } from "lucide-react"

import { useCopyFeedback } from "@/components/copy-id"
import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { waitDuration, type Translate } from "@/lib/time"
import { useI18n, type Locale } from "@/i18n"
import { AccountError, AccountPage, Field, NewPassword, useAccountAction } from "./signin/account"
import { backupFile, configuredOrigin, createAdmin, markStartup, setupCommands, SetupError, setupMessage, startupSteps } from "./setup/data"

const methods = ["docker", "compose", "binary"] as const
type Method = typeof methods[number]

function Command({ text }: { text: string }) {
  const { t } = useI18n()
  const { state, copy: copyValue } = useCopyFeedback()
  const copied = state === "copied"
  const command = React.useRef<HTMLElement>(null)
  async function copy() {
    const ok = await copyValue(text, command.current)
    if (!ok && command.current) window.getSelection()?.selectAllChildren(command.current)
  }
  return (
    <div className="flex items-center justify-between gap-2 rounded-lg bg-muted py-1 pr-1 pl-3">
      <code ref={command} className="min-w-0 font-mono text-xs select-all">{text}</code>
      <Button variant="ghost" size="icon-lg" type="button" onClick={copy}
        aria-label={t(copied ? "setup.copied" : "setup.copy")}>{copied ? <Check /> : <Copy />}</Button>
    </div>
  )
}

function SetupCommand() {
  const { t } = useI18n()
  const [method, setMethod] = React.useState<Method>("docker")
  return (
    <div className="space-y-3">
      <p className="text-muted-foreground">{t("setup.intro")}</p>
      <ToggleGroup type="single" variant="outline" value={method} aria-label={t("setup.method")}
        onKeyDown={e => selectOnArrow(e.currentTarget, methods, method, e.key, setMethod)}
        onValueChange={value => value && setMethod(value as Method)}>
        {methods.map(id => <ToggleGroupItem key={id} value={id}>
          {t(`setup.${id}`)}
        </ToggleGroupItem>)}
      </ToggleGroup>
      <Command key={method} text={setupCommands[method]} />
      <details className="text-xs text-muted-foreground" data-testid="setup-paas-hint">
        <summary className="cursor-pointer py-1">{t("setup.paasTitle")}</summary>
        <p className="pt-1 leading-relaxed">{t("setup.paasHelp")}</p>
      </details>
    </div>
  )
}

function clearSecrets(form: HTMLFormElement | null) {
  // A revealed setup code is still a secret, even when its type is text.
  form?.querySelectorAll<HTMLInputElement>('input[name="token"],input[name="password"]').forEach(el => { el.value = "" })
}

export function setupErrorMessage(error: Error, complete: { backup: boolean } | undefined, locale: Locale, t: Translate): string {
  if (complete) return t("setup.downloadFailed")
  if (error instanceof SetupError && error.status === 429 && error.retryAfter !== undefined) {
    return t("setup.wait", waitDuration(error.retryAfter, locale, t))
  }
  return t(setupMessage(error))
}

export default function Setup() {
  const { t, locale } = useI18n()
  const [complete, setComplete] = React.useState<{ backup: boolean }>()
  const { pending, error, run } = useAccountAction()
  const [visible, setVisible] = React.useState(false)
  const formRef = React.useRef<HTMLFormElement>(null)
  const more = React.useRef<HTMLDetailsElement>(null)
  const [closed] = React.useState(() =>
    document.head?.querySelector<HTMLMetaElement>('meta[name="tollarch-setup-closed"]')?.content === "1")
  const [locked] = React.useState(() =>
    configuredOrigin(document.head?.querySelector<HTMLMetaElement>('meta[name="tollarch-public-url"]')?.content))
  React.useEffect(() => {
    function hide() {
      clearSecrets(formRef.current)
      setVisible(false)
    }
    window.addEventListener("pagehide", hide)
    return () => window.removeEventListener("pagehide", hide)
  }, [])
  React.useEffect(() => {
    if (!locked && error && setupMessage(error) === "setup.origin" && more.current) more.current.open = true
  }, [locked, error])
  const next = React.useRef<HTMLAnchorElement>(null)
  React.useEffect(() => { if (complete) next.current?.focus() }, [complete])

  function submit(e: React.SubmitEvent<HTMLFormElement>) {
    e.preventDefault()
    const form = e.currentTarget
    const fields = new FormData(form)
    void run(async (signal) => {
      const backup = await createAdmin(fields, signal)
      if (!signal.aborted) {
        clearSecrets(form)
        markStartup(true)
        setComplete({ backup })
      }
    })
  }

  async function download(signal: AbortSignal) {
    const blob = await backupFile(signal)
    if (signal.aborted) return
    const file = document.createElement("a")
    file.href = URL.createObjectURL(blob)
    file.download = "tollarch-credential-key.txt"
    try {
      file.click()
      setComplete({ backup: false })
    } finally {
      window.setTimeout(() => URL.revokeObjectURL(file.href), 1000)
    }
  }

  return (
    <AccountPage name="setup" state={closed ? "ready" : pending ? "loading" : error ? "error" : complete ? "success" : "ready"}
      title={t(complete ? "setup.done" : "setup.title")}>
      {closed ? (
        <div className="space-y-4" data-testid="setup-closed">
          <p className="text-muted-foreground">{t("setup.closed")}</p>
          <Button asChild><a href="/signin">{t("signin.submit")}</a></Button>
        </div>
      ) : !complete ? (
        <>
          <SetupCommand />
          <form ref={formRef} method="post" className="grid gap-4" onSubmit={submit}>
            <p className="text-xs text-muted-foreground">{t("setup.oidc")}</p>
            <div className="flex items-end gap-2">
              <div className="min-w-0 flex-1">
                <Field label={t("setup.token")} name="token" type={visible ? "text" : "password"}
                  autoComplete="off" autoCapitalize="none" spellCheck={false} required />
              </div>
              <Button variant="outline" type="button" size="icon" className="border-muted-foreground"
                aria-label={t(visible ? "setup.hide" : "setup.show")} onClick={() => setVisible(v => !v)}>
                {visible ? <EyeOff /> : <Eye />}
              </Button>
            </div>
            <Field label={t("signin.email")} name="email" type="email" autoComplete="email" maxLength={254} required />
            <NewPassword />
            {locked && <p className="text-muted-foreground">
              {t("setup.locked")}<strong className="block font-medium text-foreground">{locked}</strong>
            </p>}
            {locked === null && <p role="alert" className="text-destructive">{t("setup.invalidLock")}</p>}
            <details ref={more}>
              <summary className="cursor-pointer py-2 text-muted-foreground max-md:min-h-11">{t("setup.more")}</summary>
              <div className="grid gap-3 py-2">
                <Field label={t("setup.name")} name="name" autoComplete="name" maxLength={120} />
                {locked === undefined && <>
                  <Field label={t("setup.address")} name="publicURL" type="url" defaultValue={window.location.origin}
                    onInvalid={(e) => e.currentTarget.closest("details")?.setAttribute("open", "")} />
                  <p className="text-xs text-muted-foreground">{t("setup.addressHelp")}</p>
                </>}
              </div>
            </details>
            <Button type="submit" disabled={pending || locked === null} aria-busy={pending}>
              {t(pending ? "setup.saving" : "setup.submit")}
            </Button>
          </form>
        </>
      ) : (
        <>
          <p role="status">{t("setup.signedIn")}</p>
          {complete.backup && (
            <div className="space-y-3 border-t py-4">
              <p className="text-muted-foreground">{t("setup.reminder")}</p>
              <Button id="backup" variant="default" disabled={pending} onClick={() => run(download)}>
                <Download /> {t("setup.backup")}
              </Button>
            </div>
          )}
          <section className="space-y-2 border-t pt-4" data-testid="startup-steps">
            <Heading level={2}>{t("setup.firstRequest")}</Heading>
            <ol className="space-y-1">
              {startupSteps.map(({ label, href }, index) => (
                <li key={href}>
                  <Button asChild variant={!complete.backup && index === 0 ? "default" : index === 0 ? "outline" : "ghost"}
                    className="h-auto min-h-9 w-full justify-start whitespace-normal py-2">
                    <a href={href}><span className="shrink-0 whitespace-nowrap">{index + 1}.</span>{t(label)}<ArrowRight className="ml-auto" /></a>
                  </Button>
                </li>
              ))}
            </ol>
          </section>
          <Button asChild variant="outline"><a href="/" ref={next}>{t("setup.open")}</a></Button>
        </>
      )}
      {error && <AccountError error={error} message={setupErrorMessage(error, complete, locale, t)} />}
      {error && !complete && !closed && setupMessage(error) === "setup.closed" && (
        <Button asChild variant="outline"><a href="/signin">{t("signin.submit")}</a></Button>
      )}
    </AccountPage>
  )
}
