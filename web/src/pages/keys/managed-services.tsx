import { useEffect, useLayoutEffect, useRef, useState } from "react"
import { Heading } from "@/components/heading"
import { ServiceKeyResult } from "@/components/service-key-result"
import { focusWriteError, PortalEmpty, PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { useI18n } from "@/i18n"
import { hasPortalKey, PortalError, portalJSON, useLastGood, usePortal } from "@/lib/portal"
import { usePageLeave } from "@/lib/use-page-leave"
import { useRefresh } from "@/lib/use-refresh"
import { useWrite } from "../tools/use-write"
import { masked, validPath } from "./data"
import { ResourceDisclosure } from "./resource-disclosure"

export const managedServicesPath = "/portal/api/service-accounts"
type Key = { id: string; name: string; prefix: string }
export type ManagedService = { id: string; name: string; disabled: boolean; revision: number; keys: Key[] }
type Request = { id: string; name: string; status: "pending" | "approved" | "rejected"; revision: number }
export type ManagedServicesData = { service_accounts: ManagedService[]; requests: Request[] | null }
type Issued = { key: string; meta: Key; revision: number }
const text = (s: unknown): s is string => typeof s === "string" && !!s.trim()
const revision = (n: unknown): n is number => Number.isSafeInteger(n) && (n as number) >= 0
const validMeta = (k: Key) => !!k && validPath(k.id) && text(k.name) && text(k.prefix)
const unique = (rows: { id: string }[]) => new Set(rows.map(r => r.id)).size === rows.length
const validRequest = (r: Request) => !!r && validPath(r.id) && text(r.name)
  && ["pending", "approved", "rejected"].includes(r.status) && revision(r.revision)

export function validManagedServices(d: ManagedServicesData) {
  return !!d && Array.isArray(d.service_accounts)
    && d.service_accounts.every(a => !!a && validPath(a.id) && text(a.name) && typeof a.disabled === "boolean"
      && revision(a.revision) && Array.isArray(a.keys) && a.keys.every(validMeta) && unique(a.keys)) && unique(d.service_accounts)
    && (d.requests === null || (Array.isArray(d.requests) && d.requests.every(validRequest) && unique(d.requests)))
}

// Approval history never grants management rights. Re-read the current scope
// before a write, and keep the revision the person actually reviewed.
export async function changeManagedKey(account: ManagedService, name: string, signal: AbortSignal, key?: Key) {
  if (hasPortalKey() || (account.disabled && !key)) throw new PortalError(403, "")
  const current = await portalJSON<ManagedServicesData>(managedServicesPath, { signal, validate: validManagedServices })
  const fresh = current.service_accounts.find(a => a.id === account.id)
  if (!fresh || (fresh.disabled && !key)) throw new PortalError(403, "")
  if (fresh.revision !== account.revision || (key && !fresh.keys.some(k => k.id === key.id))) throw new PortalError(409, "")
  const path = managedServicesPath + "/" + encodeURIComponent(fresh.id) + "/keys"
  if (key) {
    await portalJSON<{ revision: number }>(path + "/" + encodeURIComponent(key.id), {
      method: "DELETE", body: { revision: account.revision }, signal,
      validate: value => revision(value?.revision) && value.revision > account.revision,
    })
    return
  }
  if (!text(name) || name.trim().length > 128) throw new PortalError(400, "")
  return portalJSON<Issued>(path, { method: "POST", body: { revision: account.revision, name: name.trim() }, signal,
    validate: value => text(value?.key) && validMeta(value.meta) && revision(value.revision) && value.revision > account.revision,
  })
}

export type ServiceRequestState = "draft" | "pending"
type ServiceProps = {
  refresh?: number
  unavailable?: boolean
  trial?: boolean
  onRequest?: (state: ServiceRequestState | undefined) => void
}

export function ManagedServices(props: ServiceProps) {
  const { t } = useI18n()
  const [visited, setVisited] = useState(false)
  return <ResourceDisclosure label={t("keys.services")} testId="managed-services" onOpen={() => setVisited(true)}>
    {visited && !hasPortalKey() && <ManagedServiceContents {...props} />}
  </ResourceDisclosure>
}

function useServiceRequest(unavailable = false) {
  const read = usePortal<ManagedServicesData>(unavailable ? null : managedServicesPath, 0, validManagedServices)
  const [purpose, setPurpose] = useState("")
  const application = useWrite<Request>()
  return { read, purpose, setPurpose, application }
}

export function ManagedServiceContents({ refresh, unavailable, trial, onRequest }: ServiceProps) {
  const { t } = useI18n()
  const draft = useServiceRequest(unavailable)
  const request = draft.application.pending ? "pending" : draft.purpose ? "draft" : undefined
  useLayoutEffect(() => {
    onRequest?.(request)
    return () => onRequest?.(undefined)
  }, [onRequest, request])
  usePageLeave("member-tools", unavailable && request && !trial ? go => {
    if (!window.confirm(t(draft.application.pending ? "people.leaveSaving" : "people.leaveTitle"))) return
    draft.application.clear()
    go()
  } : undefined, "dialog")
  // Keep the application and its response, but unmount all key material
  // and cancel key operations until the profile has been verified again.
  return unavailable ? null : <ServiceControls {...draft} refresh={refresh} trial={trial} />
}

type Target = { account: ManagedService; key?: Key }
function ServiceControls({ read, purpose, setPurpose, application, refresh: turn, trial }: ReturnType<typeof useServiceRequest> & Pick<ServiceProps, "refresh" | "trial">) {
  const { t } = useI18n()
  const list = { ...read, data: useLastGood(read) }
  const write = useWrite<Issued | undefined>()
  const pending = !!write.pending || !!application.pending
  const [keyName, setKeyName] = useState("")
  const [target, setTarget] = useState<Target>()
  const [copiedAt, setCopiedAt] = useState(0)
  const opener = useRef<HTMLButtonElement | null>(null)
  const fallback = useRef<HTMLParagraphElement>(null)
  const value = write.value?.key
  const applications = list.data?.requests?.filter(r => r.status !== "approved") ?? []

  const question = pending ? (target && !target.key ? "keys.leave_pending" : "people.leaveSaving") : value ? (!copiedAt && "keys.discard")
    : keyName && "people.leaveTitle"
  // A trial asks about the request as well, but never for a key dialog.
  const ask = target || !trial ? question || purpose : false
  usePageLeave("member-tools", ask ? go => {
    if (!window.confirm(t(question || "people.leaveTitle"))) return
    write.clear()
    application.clear()
    setTarget(undefined)
    setKeyName("")
    go()
  } : undefined, "dialog")

  function retryKey() {
    if (!target || list.loading || list.refreshing) return
    const account = list.data?.service_accounts.find(a => a.id === target.account.id)
    const key = account?.keys.find(k => k.id === target.key?.id)
    if (!account || (target.key ? !key : account.disabled)) {
      list.reload()
      return
    }
    setTarget({ account, key })
    write.clear()
  }

  function refresh() {
    if (pending || value) return list.reload()
    write.clear()
    application.clear()
    setTarget(undefined)
    list.reload()
  }
  // A new key that is not copied yet stays on the page.
  useRefresh(turn, refresh)
  const [hidden, setHidden] = useState(false)
  useEffect(() => {
    // useWrite clears on pagehide. Switching apps must not destroy an uncopied key.
    const conceal = () => setHidden(document.hidden)
    document.addEventListener("visibilitychange", conceal)
    return () => document.removeEventListener("visibilitychange", conceal)
  }, [])

  // Only the button that says so counts as "saved": the clipboard loses the key with the next copy.
  function close(saved = false) {
    const ask = value && copiedAt ? !saved && "keys.saved_question" : question
    if (write.pending || (ask && !window.confirm(t(ask)))) return
    write.clear()
    setTarget(undefined)
    setKeyName("")
    setCopiedAt(0)
    if (value) list.reload()
  }
  function select(account: ManagedService, button: HTMLButtonElement, key?: Key) {
    if ((account.disabled && !key) || pending || list.loading || list.error) return
    write.clear()
    setCopiedAt(0)
    setKeyName("")
    opener.current = button
    setTarget({ account, key })
  }
  function request() {
    if (hasPortalKey() || !purpose.trim() || pending || !list.data?.requests || list.error || list.loading) return
    void application.run(signal => portalJSON<Request>(managedServicesPath, {
      method: "POST", signal, body: { name: purpose.trim(), revision: 0 }, validate: validRequest,
    }), () => { setPurpose(""); list.reload() })
  }
  function manage() {
    if (!target || pending || write.error || list.loading || list.refreshing) return
    const selected = target
    void write.run(async signal => {
      try {
        return await changeManagedKey(selected.account, keyName, signal, selected.key)
      } catch (error) {
        // A transfer, disablement or stale read removes the old controls.
        if (!signal.aborted) list.reload()
        throw error
      }
    }, () => { if (selected.key) { setTarget(undefined); list.reload() } })
  }
  return <div className="space-y-4 py-3 text-sm wrap-anywhere" data-testid="managed-services-content">
    <p ref={fallback} tabIndex={-1} className="text-muted-foreground outline-none">{t("keys.services_hint")}</p>
    {list.loading && !list.data ? <PortalLoading /> : list.error ? <PortalErrorView error={list.error} retry={refresh} /> : list.data && <>
      {list.data.requests === null ? <p role="status" className="text-warning">{t("keys.services_unavailable")}</p> :
      <form className="flex flex-wrap items-end gap-2" data-testid="service-request-form" onSubmit={e => { e.preventDefault(); request() }}>
        <label className="min-w-0 flex-1 space-y-1">
          <span>{t("keys.service_purpose")}</span>
          <Input data-testid="service-request-name" value={purpose} required maxLength={128} autoComplete="off" disabled={pending}
            onChange={e => setPurpose(e.target.value)} />
        </label>
        <Button type="submit" variant="outline" data-testid="service-request-submit" disabled={pending || list.loading || !purpose.trim()}>{t("keys.service_request")}</Button>
      </form>}
      {application.value && <p role="status">{t("keys.service_requested")}</p>}
      {!!applications.length && <ul className="divide-y" data-testid="service-requests">
        {applications.map(r => <li key={r.id} className="flex flex-wrap justify-between gap-2 py-2">
          <span>{r.name}</span><span className="text-muted-foreground">{t(r.status === "pending" ? "keys.service_pending" : "keys.service_rejected")}</span>
        </li>)}
      </ul>}
      {!applications.length && !list.data.service_accounts.length && <PortalEmpty title={t("keys.services_empty")} />}
      {!!list.data.service_accounts.length && <div className="divide-y">
        {list.data.service_accounts.map(a => <section key={a.id} data-testid="managed-service" data-service-account={a.id} className="space-y-2 py-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <Heading level={3}>{a.name}</Heading>
            {a.disabled ? <span className="text-muted-foreground">{t("keys.service_disabled")}</span>
              : <Button variant="outline" data-testid="service-key-issue" disabled={pending || list.loading} onClick={e => select(a, e.currentTarget)}>{t("keys.service_issue")}</Button>}
          </div>
          {a.keys.length ? <ul className="divide-y">{a.keys.map(k => <li key={k.id} className="flex flex-wrap items-center justify-between gap-2 py-2" data-service-key={k.id}>
            <span className="min-w-0 wrap-anywhere">{k.name} · <code>{masked(k.prefix)}</code></span>
            <Button variant="ghost" data-testid="service-key-revoke" disabled={pending || list.loading} onClick={e => select(a, e.currentTarget, k)}>{t("keys.revoke")}</Button>
          </li>)}</ul> : <p className="text-muted-foreground">{t("keys.service_no_keys")}</p>}
        </section>)}
      </div>}
    </>}
    {!target && application.error != null && <PortalErrorView error={application.error} retry={refresh} />}
    <Dialog open={!!target} onOpenChange={open => { if (!open) close() }}>
      <DialogContent closeLabel={t("keys.close")} onEscapeKeyDown={e => { if (write.pending) e.preventDefault() }}
        onInteractOutside={e => { if (write.pending || value) e.preventDefault() }}
        onCloseAutoFocus={e => { e.preventDefault(); (opener.current?.isConnected ? opener.current : fallback.current)?.focus() }}>
        {value ? <ServiceKeyResult name={target?.account.name ?? ""} value={value} hidden={hidden}
          testId="service-key-secret" copiedAt={copiedAt} onCopied={() => setCopiedAt(Date.now())} close={() => close(!!copiedAt)}
          closeLabel={copiedAt ? t("keys.saved_close") : undefined} />
        : <form className="space-y-3" onSubmit={e => { e.preventDefault(); manage() }}>
          <DialogHeader>
            <DialogTitle>{t(target?.key ? "keys.service_revoke_title" : "keys.service_issue_title", target?.account.name ?? "")}</DialogTitle>
            <DialogDescription>{t(target?.key ? "keys.service_revoke_hint" : "keys.service_issue_hint")}</DialogDescription>
          </DialogHeader>
          {target?.key ? <p>{target.key.name} · <code>{masked(target.key.prefix)}</code></p> : <label className="block space-y-1">
            <span>{t("keys.name")}</span><Input data-testid="service-key-name" value={keyName} onChange={e => setKeyName(e.target.value)} required maxLength={128} autoComplete="off" disabled={!!write.pending} />
          </label>}
          {write.error != null && <PortalErrorView ref={focusWriteError} error={list.error ?? write.error} retry={retryKey} />}
          <DialogFooter><Button variant="outline" type="button" disabled={!!write.pending} onClick={() => close()}>{t("keys.cancel")}</Button>
            <Button variant={target?.key ? "destructive" : "default"} data-testid="service-key-confirm" type="submit" disabled={!!write.pending || !!write.error || list.loading || list.refreshing || (!target?.key && !keyName.trim())}>
              {t(write.pending ? "keys.busy" : target?.key ? "keys.revoke" : "keys.service_issue")}
            </Button></DialogFooter>
        </form>}
      </DialogContent>
    </Dialog>
  </div>
}
