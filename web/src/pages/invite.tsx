import { groupLabel } from "./overview/overview-data"
import * as React from "react"

import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { PortalError } from "@/lib/portal"
import { AccountError, AccountPage, Field, NewPassword, useAccountAction } from "./signin/account"
import { discard, inspectLink, redeemLink, type Token } from "./invite/data"

type State =
  | { kind: "loading" | "success" }
  | { kind: "ready"; info: Awaited<ReturnType<typeof inspectLink>> }
  | { kind: "error" | "empty"; error: unknown }

export default function Invite({ token }: { token: Token }) {
  const { t } = useI18n()
  const kind = window.location.pathname === "/invite/reset" ? "reset" : "invite"
  const [state, setState] = React.useState<State>({ kind: "loading" })
  const [version, retry] = React.useReducer((n: number) => n + 1, 0)
  const { pending, error, run } = useAccountAction()
  const status = error instanceof PortalError ? error.status : 0

  React.useEffect(() => {
    const ctrl = new AbortController()
    const expire = (error?: unknown) => {
      discard(token)
      ctrl.abort()
      setState({ kind: "empty", error })
    }
    const leave = () => expire()
    window.addEventListener("pagehide", leave)
    // A development StrictMode remount must not submit two status requests.
    const timer = window.setTimeout(async () => {
      try {
        const info = await inspectLink(token, kind, ctrl.signal)
        if (!ctrl.signal.aborted) setState({ kind: "ready", info })
      } catch (cause) {
        if (ctrl.signal.aborted) return
        if (cause instanceof PortalError && cause.status === 404) expire(cause)
        else setState({ kind: "error", error: cause })
      }
    }, 0)
    return () => {
      window.clearTimeout(timer)
      window.removeEventListener("pagehide", leave)
      ctrl.abort()
    }
  }, [token, kind, version])

  const title = state.kind === "empty" ? "invite.expired"
    : state.kind === "success" ? (kind === "invite" ? "invite.signedIn" : "invite.saved")
      : kind === "reset" ? "invite.reset" : "invite.accept"
  const inviteGroupLabel = state.kind === "ready" && state.info.group
    ? (state.info.group_label || (state.info.group === "selfhost" ? t("people.defaultGroup") : groupLabel(state.info.group, t("overview.flow.admin_group"))))
    : ""
  return (
    <AccountPage name="invite" state={state.kind === "ready" && error ? "error" : state.kind} title={t(title)}>
      {state.kind === "loading" && <PortalLoading />}
      {state.kind === "error" && <PortalErrorView error={state.error} retry={() => { setState({ kind: "loading" }); retry() }} />}
      {state.kind === "empty" && <AccountError message={t("invite.ask")} error={state.error} />}
      {state.kind === "ready" && (
        <form method="post" className="grid gap-4" onSubmit={(event) => {
          event.preventDefault()
          const formData = new FormData(event.currentTarget)
          const password = String(formData.get("password") ?? "")
          const name = kind === "invite" ? String(formData.get("name") ?? "").trim() : undefined
          event.currentTarget.reset()
          void run(async (signal) => {
            try {
              await redeemLink(token, kind, password, signal, name)
              if (signal.aborted) return
              setState({ kind: "success" })
              if (kind === "invite" && typeof window.location.assign === "function") {
                window.location.assign("/")
              }
            } catch (cause) {
              if (signal.aborted) return
              if (!(cause instanceof PortalError) || cause.status !== 404) throw cause
              discard(token)
              setState({ kind: "empty", error: cause })
            }
          })
        }}>
          <div className="space-y-1">
            <p className="font-semibold">{state.info.email}</p>
            {inviteGroupLabel && <p className="text-muted-foreground">{t("invite.group", inviteGroupLabel)}</p>}
          </div>
          {kind === "invite" && (
            <Field
              label={t("invite.name")}
              name="name"
              autoComplete="name"
              maxLength={120}
              defaultValue={state.info.name ?? ""}
              placeholder={t("invite.namePlaceholder")}
            />
          )}
          <NewPassword />
          {error && <AccountError error={error} message={t(status === 429 ? "signin.wait" : status === 400 ? "invite.invalid" : "invite.failed")} />}
          <Button type="submit" disabled={pending}>
            {t(pending ? "invite.saving" : kind === "invite" ? "invite.acceptSubmit" : "invite.save")}
          </Button>
        </form>
      )}
      {state.kind === "success" && <p role="status">{t(kind === "invite" ? "invite.entering" : "invite.next")}</p>}
      {state.kind === "success" && kind === "invite" && (
        <Button asChild><a href="/">{t("invite.openPortal")}</a></Button>
      )}
      {(state.kind === "empty" || (state.kind === "success" && kind === "reset")) && (
        <Button asChild><a href="/signin">{t("signin.submit")}</a></Button>
      )}
    </AccountPage>
  )
}
