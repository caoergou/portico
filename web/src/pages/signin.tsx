import { ArrowRight } from "lucide-react"

import { PortalEmpty, PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { PortalError, setPortalKey, usePortal } from "@/lib/portal"
import { rememberSignInReturn, signedOutHereOnly, type Me } from "@/lib/session"
import { AccountError, AccountPage, Field, useAccountAction } from "./signin/account"
import { authenticate, demoAccounts, signInMethods, validInfo, type AuthInfo, type Credentials, type DemoAccount } from "./signin/data"

type Props = { next: string; onSignedIn: (me: Me, signal: AbortSignal) => Promise<void> }

import { LocalDemoLink } from "@/components/demo-reason"
import { chooseRole } from "@/lib/demo"
import { useTime } from "@/lib/time-zone"
import { demoVersion } from "@/lib/demo-version"

export default function SignIn(props: Props) {
  return demoVersion ? <DemoSignIn next={props.next} /> : <StandardSignIn {...props} />
}

function DemoSignIn({ next }: { next: string }) {
  const { t } = useI18n()
  const { zone } = useTime()
  const { pending, error, run } = useAccountAction()
  const accounts = demoAccounts({ mock: true, methods: ["oidc"], demo_accounts: [
    { user: "bob", name: "Bob", admin: false },
    { user: "alice", name: "Alice", admin: true },
  ] })
  return <AccountPage name="signin" state="ready" title={t("demo.title")}>
    <p>{t("demo.intro")}</p>
    <div className="grid gap-3">
      {accounts.map(account => <Button key={account.id} variant="outline" disabled={pending}
        className="h-auto flex-col items-start gap-1 p-4 text-left whitespace-normal"
        onClick={() => run(() => chooseRole(account.admin, next, zone))}>
        <span className="font-semibold">{account.name} · {t(account.admin ? "demo.admin" : "shell.member_role")}</span>
        <span className="font-normal text-muted-foreground">{t(account.admin ? "demo.team" : "demo.own")}</span>
      </Button>)}
    </div>
    {error && <PortalErrorView error={error} />}
    <p className="text-sm text-muted-foreground">{t("demo.visit")}</p>
    <p className="flex gap-3 text-xs"><span className="font-mono">{demoVersion}</span><LocalDemoLink /></p>
  </AccountPage>
}

function StandardSignIn({ next, onSignedIn }: Props) {
  const { t } = useI18n()
  const info = usePortal<AuthInfo>("/auth/info", 0, validInfo)
  const { pending, error, run } = useAccountAction()
  const methods = info.data && signInMethods(info.data)
  const demos = info.data ? demoAccounts(info.data) : []
  const unavailable = !methods?.oidc && !methods?.key && !methods?.password
  const state = info.loading ? "loading" : info.error || error ? "error" : unavailable ? "empty" : "ready"
  const submit = (credentials: Credentials) => run(async (signal) => {
    const me = await authenticate(credentials, signal)
    if (!signal.aborted) await onSignedIn(me, signal)
  })
  const signInDemo = (acct: DemoAccount) => {
    if (methods?.oidc && info.data?.mock && acct.user) {
      setPortalKey("")
      rememberSignInReturn(next)
      window.location.assign(`/auth/login?user=${encodeURIComponent(acct.user)}`)
      return
    }
    if (acct.key) void submit({ key: acct.key })
  }
  const status = error instanceof PortalError ? error.status : 0
  const demoPicker = demos.length > 0 && (
    <div className="flex flex-wrap gap-2">
      <p className="w-full text-xs text-muted-foreground">{t("signin.demo")}</p>
      {demos.map((acct) => (
        <Button key={acct.id} variant="outline" className={acct.hasRole ? "text-xs" : "font-mono text-xs"} disabled={pending}
          onClick={() => signInDemo(acct)}>
          {acct.hasRole ? `${acct.name} · ${t(acct.admin ? "shell.admin_role" : "shell.member_role")}` : acct.name}
        </Button>
      ))}
    </div>
  )
  const keyForm = methods?.key && (
    <div className="space-y-3">
      <form method="post" className="grid gap-3" onSubmit={(event) => {
        event.preventDefault()
        const form = event.currentTarget
        const key = String(new FormData(form).get("key") ?? "")
        form.reset()
        void submit({ key })
      }}>
        <Field label={t("signin.key")} name="key" type="password" autoComplete="off" required spellCheck={false} autoCapitalize="none" />
        <p className="text-xs text-muted-foreground">{t("signin.memory")}</p>
        <Button type="submit" disabled={pending} variant={methods.oidc || methods.password ? "outline" : "default"}>
          {t("signin.useKey")}
        </Button>
      </form>
    </div>
  )
  return (
    <AccountPage name="signin" state={state} title={t("signin.title")}>
      {signedOutHereOnly(window.location.search) && <p role="status" className="text-warning">{t("signin.browserOnly")}</p>}
      {info.loading && <PortalLoading />}
      {info.error && <PortalErrorView error={info.error} retry={info.reload} />}
      {methods && unavailable && <PortalEmpty title={t("signin.none")}><Button variant="outline" onClick={info.reload}>{t("shell.retry")}</Button></PortalEmpty>}
      {methods?.oidc && (
        <Button disabled={pending} className="w-full" onClick={() => {
          rememberSignInReturn(next)
          window.location.assign("/auth/login")
        }}>{t("signin.oidc")} <ArrowRight /></Button>
      )}
      {methods?.password && (
        <form method="post" className="grid gap-4" onSubmit={(event) => {
          event.preventDefault()
          const form = event.currentTarget
          const values = new FormData(form)
          const password = form.elements.namedItem("password")
          if (password instanceof HTMLInputElement) password.value = ""
          void submit({ email: String(values.get("email")), password: String(values.get("password")) })
        }}>
          <Field label={t("signin.email")} name="email" type="email" autoComplete="username" required maxLength={254} />
          <Field label={t("signin.password")} name="password" type="password" autoComplete="current-password" required maxLength={1024} />
          <Button type="submit" disabled={pending} variant={methods.oidc ? "outline" : "default"}>
            {t(pending ? "signin.pending" : "signin.submit")}
          </Button>
        </form>
      )}
      {demoPicker}
      {methods?.key && (methods.oidc || methods.password ? (
        <details className="border-t pt-2">
          <summary className="cursor-pointer py-3 text-muted-foreground">{t("signin.useKey")}</summary>
          {keyForm}
        </details>
      ) : keyForm)}
      {error && <AccountError error={error} message={t(status === 429 ? "signin.wait" :
        status === 401 || status === 403 ? "signin.invalid" : "signin.failed")} />}
    </AccountPage>
  )
}
