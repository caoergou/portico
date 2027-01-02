import { useEffect, useReducer, useState, type ReactNode } from "react"
import { IPPlace, validPlace, type Place } from "@/components/ip-place"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { useTime } from "@/lib/time-zone"
import { hasPortalKey, portalFetch, portalJSON, PortalError, responseError } from "@/lib/portal"
import { cliCodePattern, CLI_LOGIN_PATH } from "@/lib/routes"
import { signInURL, signOut, type Me } from "@/lib/session"
import { cliLoginSetupPath } from "@/lib/setup-context"
import { AccountError, AccountPage, Field, useAccountAction } from "./signin/account"
import { Verification, type ComputerLogin } from "./tools/installer"

const closed = ["approved", "denied", "used", "expired", "cancelled"] as const
type Closed = { status: "approved"; computer?: ComputerLogin } | { status: "denied" | "unknown"; requestId?: string }
type Waiting = { status: "pending"; name: string; system: string; started_at: string; expires_at: string; expires_in: number
  address?: string; address_same?: boolean; address_location?: Place }
type Login = Waiting | { status: (typeof closed)[number] }

function valid(data: Login) {
  if (data?.status !== "pending") return closed.some((id) => id === data?.status)
  return [data.name, data.system].every((text) => typeof text === "string" && !!text) &&
    [data.started_at, data.expires_at].every((time) => Number.isFinite(Date.parse(time))) &&
    Number.isFinite(data.expires_in) && data.expires_in > 0 &&
    (data.address === undefined || typeof data.address === "string") &&
    validPlace(data.address_location)
}

function SwitchAccount({ code }: { code: string }) {
  const { t } = useI18n()
  const { pending, error, run } = useAccountAction()
  return <>
    <Button variant="link" className="h-auto px-0" disabled={pending} onClick={() => run(async () => {
      window.location.replace(signInURL(CLI_LOGIN_PATH + "?code=" + code, await signOut()))
    })}>{t("cli.login.switch")}</Button>
    {error && <AccountError error={error} message={t("shell.logout_failed")} />}
  </>
}

const link = "text-primary hover:underline max-md:inline-flex max-md:items-center"

function CodeEntry({ submit }: { submit: (code: string) => void }) {
  const { t } = useI18n()
  const [input, setInput] = useState("")
  const [invalid, setInvalid] = useState(false)
  return (
    <AccountPage name="cli-login" state="empty" title={t("cli.login.enter")}>
      <form className="space-y-5" onSubmit={(event) => {
        event.preventDefault()
        const value = input.trim().replace(/[a-z]/g, c => c.toUpperCase())
        const code = value.length === 8 ? value.slice(0, 4) + "-" + value.slice(4) : value
        if (!cliCodePattern.test(code)) return setInvalid(true)
        submit(code)
      }}>
        <div className="space-y-1.5">
          <Field label={t("cli.login.field")} type="text" value={input} placeholder="XXXX-XXXX" required
            autoCapitalize="characters" autoComplete="off" autoCorrect="off" spellCheck={false}
            aria-invalid={invalid} aria-describedby={invalid ? "code-error" : undefined}
            onChange={event => { setInput(event.target.value); setInvalid(false) }} />
          {invalid && <p role="alert" id="code-error" className="text-destructive">{t("cli.login.format")}</p>}
        </div>
        <Button type="submit">{t("cli.login.review")}</Button>
      </form>
    </AccountPage>
  )
}

function Allowed({ computer, setupHref }: { computer?: ComputerLogin; setupHref: string }) {
  const { t } = useI18n()
  const [checking, setChecking] = useState(true)
  const [complete, setComplete] = useState(false)
  return <>
    {!complete && <ol className="list-decimal space-y-1 ps-5">
      <li>{t("cli.login.stepTerminal")}</li>
      <li>{t("cli.login.stepMessage")}</li>
    </ol>}
    {computer
      ? <Verification computer={computer} models={[]} active={checking} setActive={setChecking} onSuccess={() => setComplete(true)} />
      : <p><a className={link} href="/usage">{t("cli.login.checkUsage")}</a></p>}
    <p><a className={link} href={setupHref}>{t("cli.login.setup")}</a></p>
  </>
}

function Outcome(result: Closed & { setupHref: string }) {
  const { t } = useI18n()
  if (result.status === "approved") return <Allowed computer={result.computer} setupHref={result.setupHref} />
  const { status, requestId } = result
  return <>
    <p role="status">{t(status === "denied" ? "cli.login.deniedNext" : "cli.login.again")}</p>
    {requestId && <p className="font-mono text-xs text-muted-foreground">{t("shell.request_id", requestId)}</p>}
    <div className="flex flex-wrap items-center gap-x-5">
      <a className={link} href={CLI_LOGIN_PATH}>{t("cli.login.another")}</a>
      <a className={link} href="/connect">{t("cli.login.console")}</a>
    </div>
  </>
}

function Confirm({ me, code, login, close }: {
  me: Me; code: string; login: Waiting; close: (result: Closed) => void
}) {
  const { t } = useI18n()
  const { pending, error, run } = useAccountAction()
  const time = useTime().clock
  // Both expiry fields come from the gateway. Anchor its clock when the confirmation opens.
  const [clockOffset] = useState(() => Date.parse(login.expires_at) - login.expires_in * 1000 - performance.now())
  // Only these two buttons send a decision. Nothing is sent when the page opens.
  const decide = (allow: boolean) => run(async (signal) => {
    try {
      const response = await portalFetch("/portal/api/cli-login/" + (allow ? "allow" : "deny"), {
        method: "POST", headers: { Accept: "application/json", "Content-Type": "application/json" },
        body: JSON.stringify({ code }), signal,
      })
      if (response.status !== 204) {
        // A previous gateway could return the decision as JSON. A proxy's sign-in page is not a decision.
        const decision = response.status === 200 ? await response.json().catch(() => null) : null
        if (decision?.status !== (allow ? "approved" : "denied")) throw responseError(response)
      }
      if (signal.aborted) return
      if (!allow) return close({ status: "denied" })
      // Older gateways and proxies may omit the ID. Never infer it from the device name.
      const keyId = response.headers.get("X-Tollarch-Cli-Key-Id")
      const computer = keyId && /^[a-f0-9]{32}$/.test(keyId) ? { keyId, name: login.name, clockOffset } : undefined
      close({ status: "approved", computer })
    } catch (error) {
      // Older gateways reported a closed sign-in as 409.
      if (!(error instanceof PortalError) || (error.status !== 409 && error.status !== 404)) throw error
      close({ status: "unknown", requestId: error.requestId })
    }
  })
  const rows: [string, ReactNode][] = [
    [t("cli.login.computer"), login.name],
    [t("cli.login.system"), login.system],
    [t("cli.login.address"), login.address ? <>
      {login.address}
      {login.address_same !== undefined && <span className={`block text-xs ${login.address_same ? "text-muted-foreground" : "text-warning"}`}>{t(login.address_same ? "cli.login.same" : "cli.login.differs")}</span>}
    </> : t("cli.login.noAddress")],
    ...(login.address_location ? [[t("cli.login.location"), <IPPlace value={login.address_location} explain />] as [string, ReactNode]] : []),
    [t("cli.login.started"), time(login.started_at)],
    [t("cli.login.expires"), time(login.expires_at)],
  ]
  return <>
    <p className="flex flex-wrap items-center gap-x-2">
      <span className="text-muted-foreground">{t("cli.login.as", me.principal.email || me.principal.name || me.principal.user)}</span>
      <SwitchAccount code={code} />
    </p>
    <div>
      <p className="text-xs text-muted-foreground">{t("cli.login.code")}</p>
      <p className="font-mono text-kpi-hero font-semibold select-all">{code}</p>
    </div>
    <dl className="divide-y border-y">
      {rows.map(([label, value]) => (
        <div key={label} className="flex gap-4 py-2">
          <dt className="w-24 shrink-0 text-muted-foreground">{label}</dt>
          <dd className="min-w-0 tabular-nums">{value}</dd>
        </div>
      ))}
    </dl>
    <p>{t("cli.login.warn")}</p>
    <div className="flex flex-wrap gap-2">
      <Button disabled={pending} onClick={() => decide(true)}>{t("cli.login.allow")}</Button>
      <Button variant="outline" disabled={pending} onClick={() => decide(false)}>{t("cli.login.deny")}</Button>
    </div>
    {error && <AccountError error={error} message={t(error instanceof PortalError && error.status === 429 ? "cli.login.limit" : "cli.login.failed")} />}
  </>
}

export default function CliLoginPage({ me, code: initial }: { me: Me; code: string }) {
  const [code, setCode] = useState(initial)
  if (!code && !hasPortalKey()) return <CodeEntry submit={setCode} />
  return <Review me={me} code={code} />
}

function Review({ me, code }: { me: Me; code: string }) {
  const { t } = useI18n()
  const [attempt, reload] = useReducer((n: number) => n + 1, 0)
  const [login, setLogin] = useState<Waiting | Closed | undefined>(cliCodePattern.test(code) ? undefined : { status: "unknown" })
  const [error, setError] = useState<unknown>()
  const keyOnly = hasPortalKey()
  const expiresIn = login?.status === "pending" ? login.expires_in : 0

  useEffect(() => {
    if (keyOnly || !cliCodePattern.test(code)) return
    const control = new AbortController()
    portalJSON<Login>("/portal/api/cli-login/lookup", {
      method: "POST", body: { code }, signal: control.signal, validate: valid,
    }).then(
      (data) => {
        // A previous gateway may still return a closed status. Show approval or
        // denial only in response to a decision made on this page.
        if (!control.signal.aborted) setLogin(data.status === "pending" ? data : { status: "unknown" })
      },
      (reason: unknown) => {
        if (control.signal.aborted) return
        if (reason instanceof PortalError && reason.status === 404) setLogin({ status: "unknown", requestId: reason.requestId })
        else setError(reason)
      },
    )
    return () => control.abort()
  }, [code, keyOnly, attempt])

  useEffect(() => {
    if (!expiresIn) return
    const timer = window.setTimeout(() => setLogin({ status: "unknown" }), expiresIn * 1000)
    return () => window.clearTimeout(timer)
  }, [expiresIn])

  if (keyOnly) return (
    <AccountPage name="cli-login" state="empty" title={t("cli.login.account")}>
      <p>{t("cli.login.accountNext")}</p>
      <SwitchAccount code={code} />
    </AccountPage>
  )
  const status = login?.status
  const title = !status || status === "pending" ? t("cli.login.title") : t(`cli.login.${status}`)
  return (
    <AccountPage name="cli-login" state={error ? "error" : status ?? "loading"} title={title}>
      {error ? <PortalErrorView error={error} retry={() => { setError(undefined); reload() }}
        message={error instanceof PortalError && error.status === 429 ? t("cli.login.limit") : undefined} />
        : !login ? <PortalLoading />
        : login.status === "pending"
          ? <Confirm me={me} code={code} login={login} close={setLogin} />
          : <Outcome {...login} setupHref={cliLoginSetupPath(me.principal.user)} />}
    </AccountPage>
  )
}
