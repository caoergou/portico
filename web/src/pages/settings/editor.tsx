import * as React from "react"
import { Heading } from "@/components/heading"
import { PortalEmpty, PortalErrorView, PortalLoading } from "@/components/portal"
import { PanelFooter, SidePanel, type Panel } from "@/components/side-panel"
import { NativeSelect } from "@/components/ui/native-select"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { useI18n } from "@/i18n"
import { DraftReview, lockOf } from "../models/draft-review"
import { PortalError, portalJSON } from "@/lib/portal"
import { draft, endpoint, parseProxyURL, proxyPath, schemes, validProxy, type Inventory, type ProxyPaste, type ProxyRow } from "./proxy"
import type { useSetting } from "./data"
import { useProxyWrites } from "./proxy-writes"
import { Diagnostics } from "./diagnostics"

type Done = (message?: "settings.saved" | "settings.deleted") => void

function deletionMessage(error: unknown, deletion: boolean | undefined, row?: ProxyRow) {
  if (!deletion || !(error instanceof PortalError) || error.status !== 409) return
  return row?.connections.length ? "settings.deleteUsed" : "settings.deleteConflict"
}

function ProxyForm({ id, reload, refreshing, row: current, source, busy, waits, onSend, deletion, error, update, onUnsaved, leave, forget, done }: {
  id: string
  reload: () => void
  refreshing: boolean
  row?: ProxyRow
  source?: Inventory
  busy: boolean
  /** The running write is from this form, so it stays for the answer. */
  waits: boolean
  onSend: () => void
  deletion?: boolean
  error?: unknown
  update: ReturnType<typeof useProxyWrites>["update"]
  onUnsaved: (unsaved: boolean) => void
  /** Closes, after a question when there are edits. */
  leave: () => void
  /** Starts again with an empty form. */
  forget: () => void
  done: Done
}) {
  const { t } = useI18n()
  const [row, setRow] = React.useState(current)
  const [removing, setRemoving] = React.useState(false)
  const [reopened] = React.useState(busy || refreshing)
  // A write from an earlier visit still runs: the form says what it waits for.
  const [resumed] = React.useState(busy)
  const refused = !!row && error instanceof PortalError && error.status === 409
  const conflict = refused && !deletion
  const newer = !!current && current.revision !== row?.revision
  const username = React.useRef<HTMLInputElement>(null)
  const password = React.useRef<HTMLInputElement>(null)
  const [problem, setProblem] = React.useState("")
  const [scheme, setScheme] = React.useState(row?.scheme ?? "http")
  const [address, setAddress] = React.useState(row?.address ?? "")
  const [invalidPaste, setInvalidPaste] = React.useState(false)
  const defaultAuth = row?.has_auth ? "keep" : "none"
  const [auth, setAuth] = React.useState(defaultAuth)
  // Keep both parts of pasted credentials out of the form and the DOM.
  const pasted = React.useRef<ProxyPaste | undefined>(undefined)
  const [parts, setParts] = React.useState<"user" | "both">("both")
  const [confirmed, setConfirmed] = React.useState(false)
  const [label, setLabel] = React.useState(row?.name ?? "")
  const renamed = label !== (row?.name ?? "")
  const unsaved = renamed || scheme !== (row?.scheme ?? "http") || address !== (row?.address ?? "") || auth !== defaultAuth
  const lock = lockOf(false, newer && (conflict || (unsaved && (reopened || refused))), conflict)
  React.useEffect(() => {
    onUnsaved(unsaved)
    return () => onUnsaved(false)
  }, [onUnsaved, unsaved])
  const form = React.useRef<HTMLFormElement>(null)
  const formId = React.useId()
  React.useLayoutEffect(() => {
    if (!unsaved && newer && !busy && !conflict) forget()
  }, [unsaved, newer, busy, conflict, forget])
  function keep() {
    if (!current || !row) return
    if (!renamed) setLabel(current.name)
    const nextScheme = scheme === row.scheme ? current.scheme : scheme
    const nextAddress = address === row.address ? current.address : address
    if ((auth === "new" || auth === "pasted") && (scheme !== nextScheme || address !== nextAddress)) {
      forgetPaste()
      setProblem(t("settings.credentialsRequired"))
    }
    setScheme(nextScheme)
    setAddress(nextAddress)
    if (auth === defaultAuth) setAuth(current.has_auth ? "keep" : "none")
    setConfirmed(false)
    setRow(current)
    update(id)
  }
  React.useEffect(() => {
    const clear = () => { pasted.current = undefined; form.current?.reset(); forget() }
    window.addEventListener("pagehide", clear)
    return () => window.removeEventListener("pagehide", clear)
  }, [forget])
  function forgetPaste() {
    pasted.current = undefined
    setInvalidPaste(false)
    if (auth === "pasted") setAuth("new")
    setConfirmed(false)
  }
  function changeDestination() {
    if (username.current?.value || password.current?.value || pasted.current) setProblem(t("settings.credentialsCleared"))
    forgetPaste()
  }
  function importURL(value: string) {
    // More than one colon outside brackets can be host:port:user:password.
    if (!/[@%/?#\\]/.test(value) && (/^\s*\[/.test(value) || value.split(":").length < 3)) return false
    const proxy = parseProxyURL(value)
    if (proxy && !proxy.auth && (proxy.scheme !== scheme || proxy.address !== address)) changeDestination()
    else { forgetPaste(); setProblem("") }
    setInvalidPaste(!proxy)
    if (proxy) {
      setScheme(proxy.scheme)
      setAddress(proxy.address)
      pasted.current = proxy.auth ? proxy : undefined
      setParts(proxy.auth?.password ? "both" : "user")
      // An address without credentials leaves what was chosen for them.
      setAuth(proxy.auth ? "pasted" : auth === "pasted" ? defaultAuth : auth)
    }
    return true
  }
  async function send(name: string, deleting: boolean, write: () => Promise<Parameters<Done>[0]>) {
    const owner = form.current
    onSend()
    update(id, { name, busy: true, deletion: deleting })
    try {
      const message = await write()
      if (owner && owner === form.current) {
        update(id)
        done(message)
      } else {
        // Wait for the other editor to close before replacing its data.
        update(id, { name, busy: false })
      }
    } catch (error) {
      if (owner === form.current) forgetPaste()
      update(id, { name, busy: false, error, deletion: deleting })
      if ((deleting || owner === form.current) && row && error instanceof PortalError && error.status === 409) reload()
    }
  }
  function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (busy || lock || invalidPaste) return
    setProblem("")
    const result = draft(new FormData(e.currentTarget), row, pasted.current)
    if (!result.body) return setProblem(t(result.problem))
    if (auth === "clear" && !confirmed) return setConfirmed(true)
    void send(row?.name ?? result.body.name, false, async () => {
      await portalJSON<ProxyRow>(row ? endpoint(row) : proxyPath, {
        method: row ? "PUT" : "POST", body: result.body, validate: validProxy,
      })
      return "settings.saved"
    })
  }
  function remove() {
    if (busy || lock || !row) return
    setRemoving(false)
    void send(row.name, true, async () => {
      await portalJSON<{ id: string }>(endpoint(row), {
        method: "DELETE", body: { revision: row.revision }, validate: v => v?.id === row.id,
      })
      return "settings.deleted"
    })
  }
  const used = !!current?.connections.length
  const reason = deletionMessage(error, deletion, current)
  const failure = reason ? t(reason)
    : conflict ? t("portal.draftConflict") : undefined
  return (
    <div className="space-y-6">
      {current && <DraftReview ref={null} lock={lock} held={{ error: null, retry: reload }} refresh={reload}
        keep={keep} discard={() => { update(id); forget() }}>
        <p>{current.name} · {current.scheme}://{current.address}</p>
        <p>{current.has_auth ? t("settings.secured") : t("settings.credentials") + " · " + t("settings.none")}</p>
      </DraftReview>}
      {resumed && busy && <p role="status">{t(deletion ? "settings.deletingStill" : "settings.savingStill")}</p>}
      <form ref={form} id={formId} onSubmit={submit} className="space-y-4" autoComplete="off">
        <fieldset className="space-y-4" disabled={busy || !!lock}>
          <label className="block space-y-1">{t("settings.name")}
            <Input name="name" required maxLength={120} autoFocus={!row} value={label}
              onChange={e => { setInvalidPaste(false); setLabel(e.target.value) }} />
          </label>
          <label className="block space-y-1">{t("settings.scheme")}
            <NativeSelect name="scheme" className="block" value={scheme} onChange={e => { changeDestination(); setScheme(e.target.value) }}>
              {schemes.map(s => <option key={s} value={s}>{s.toUpperCase()}</option>)}
            </NativeSelect>
          </label>
          <label className="block space-y-1">{t("settings.address")}
            <Input name="address" required maxLength={255} spellCheck={false} value={address}
              aria-invalid={invalidPaste}
              onPaste={e => { if (importURL(e.clipboardData.getData("text/plain"))) e.preventDefault() }}
              onChange={e => {
                // A phone can insert a whole address without a paste. A single
                // character is typing, and Save checks the result.
                if (Math.abs(e.target.value.length - address.length) > 1 && importURL(e.target.value)) return
                changeDestination()
                setAddress(e.target.value)
              }} />
          </label>
          <label className="block space-y-1">{t("settings.credentials")}
            <NativeSelect name="auth" className="block" value={auth} onChange={e => { forgetPaste(); setAuth(e.target.value) }}>
              {auth === "pasted" && <option value="pasted">{t("settings.pasted")}</option>}
              {row?.has_auth ? <option value="keep">{t("settings.keep")}</option> : <option value="none">{t("settings.none")}</option>}
              <option value="new">{t("settings.new")}</option>
              {row?.has_auth && <option value="clear">{t("settings.clear")}</option>}
            </NativeSelect>
          </label>
          {auth === "pasted" && (parts === "user" || row?.has_auth) && <p role="status" className="text-warning">
            {[parts === "user" && t("settings.pastedUserOnly"), row?.has_auth && t("settings.pastedReplaces")].filter(Boolean).join(" ")}
          </p>}
          {auth === "new" && <React.Fragment key={scheme + ":" + address}>
            <label className="block space-y-1">{t("settings.user")}
              <Input ref={username} onInput={() => setProblem("")} name="username" required maxLength={255} autoComplete="off" />
            </label>
            <label className="block space-y-1">{t("settings.pass")}
              <Input ref={password} onInput={() => setProblem("")} name="password" type="password" required={scheme.startsWith("socks")} maxLength={255} autoComplete="new-password" />
            </label>
          </React.Fragment>}
        </fieldset>
        <p className="text-muted-foreground">{t(row?.has_auth ? "settings.change" : "settings.invalid")}</p>
        {(invalidPaste || problem) && <p role="alert" className="text-destructive">{invalidPaste ? t("settings.invalidPaste") : problem}</p>}
      </form>
      {current && source && <section className="space-y-3 border-t pt-4">
        <Heading level={3}>{t("settings.checks")}</Heading>
        {unsaved && <p className="text-muted-foreground">{t("settings.checksSaved")}</p>}
        <Diagnostics row={current} source={source} />
      </section>}
      {row && <section className="space-y-2 border-t pt-4">
        <Heading level={3}>{t("settings.users")}</Heading>
        {used && <p className="flex flex-wrap gap-x-4">
          {current?.connections.map(c => <a key={c.id} className="inline-flex items-center text-primary hover:underline max-md:min-h-11"
            href={`/vendors?connection=${encodeURIComponent(c.id)}`}>{c.name}</a>)}
        </p>}
        <p className="text-muted-foreground">{t(used ? "settings.inUse" : "settings.noUsers")}</p>
      </section>}
      <PanelFooter>
        {!!error && <PortalErrorView error={error} message={failure} />}
        <div className="flex flex-wrap gap-2">
          <Button type="submit" form={formId} disabled={busy || !!lock || invalidPaste} variant={confirmed ? "destructive" : "default"}>
            {t(confirmed ? "settings.clear" : "settings.save")}
          </Button>
          <Button variant="outline" type="button" disabled={waits} onClick={leave}>{t("settings.cancel")}</Button>
          {!!error && <Button type="button" variant="ghost" disabled={busy} onClick={() => { update(id); done() }}>{t("settings.discard")}</Button>}
          {row && !used && <Button type="button" variant="ghost" className="ms-auto text-destructive" disabled={busy || !!lock}
            onClick={() => setRemoving(true)}>{t("settings.remove")}</Button>}
        </div>
      </PanelFooter>
      <Dialog open={removing} onOpenChange={setRemoving}>
        <DialogContent showCloseButton={false}>
          <DialogHeader>
            <DialogTitle>{t("settings.removeTitle", row?.name ?? "")}</DialogTitle>
            <DialogDescription>{t("settings.removeText")}</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setRemoving(false)}>{t("settings.cancel")}</Button>
            <Button type="button" variant="destructive" onClick={remove}>{t("settings.remove")}</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}

/** The ID in the address while a proxy is added. The gateway's own begin with "proxy-". */
export const newProxy = "new"

/** One proxy: its settings, the checks and the providers that use it. */
export function ProxyPanel({ panel, proxies, onUnsaved, done, returnFocus }: {
  panel: Panel & { close: () => void }
  proxies: ReturnType<typeof useSetting<Inventory>>
  onUnsaved: (unsaved: boolean) => void
  done: Done
  returnFocus: (id: string) => HTMLElement | null | undefined
}) {
  const { t } = useI18n()
  const { rows, update } = useProxyWrites()
  const { reload } = proxies
  React.useEffect(() => {
    for (const [id, write] of rows) {
      if (!write.busy && !write.error && (!panel.id || panel.id === id)) {
        update(id)
        reload()
      }
    }
  }, [panel.id, reload, rows, update])
  const prefix = React.useId()
  const [visit, setVisit] = React.useState({ id: panel.id, number: 0 })
  if (visit.id !== panel.id) setVisit({ id: panel.id, number: visit.number + 1 })
  const writeId = panel.id === newProxy ? prefix + ":" + visit.number : panel.id
  const current = rows.get(writeId)
  const seen = current?.error
  React.useLayoutEffect(() => {
    if (seen) return () => update(writeId, undefined, seen)
  }, [seen, writeId, update])
  const busy = !!current?.busy
  const [forgotten, forget] = React.useReducer((n: number) => n + 1, 0)
  const adding = panel.id === newProxy
  const row = proxies.data?.proxies.find(p => p.id === panel.id && !p.read_only)
  const title = adding ? t("settings.add") : row?.name ?? t("settings.proxies")
  // The form that sent a running write waits for it on an explicit close. One
  // opened again can be closed: only its Save and Delete stay off. History and
  // links can always change the address.
  const formKey = writeId + ":" + visit.number + ":" + forgotten
  const [sender, setSender] = React.useState("")
  const waits = busy && sender === formKey
  const select = (id: string) => { if (!waits) panel.select(id) }
  // What failed for another proxy stands where the reader is: an open panel
  // covers the page. It names the proxy and what was tried, because the form
  // below it belongs to another one.
  const elsewhere = Array.from(rows).filter(([id, write]) => id !== writeId && write.error).map(([id, write]) => {
    const known = proxies.data?.proxies.find(p => p.id === id)
    const refusal = deletionMessage(write.error, write.deletion, known)
    // Only a refusal of the server says that nothing was written. Without one
    // (no answer, an answer that cannot be read, a fault on the way) the write
    // may have gone through.
    const status = write.error instanceof PortalError ? write.error.status : 0
    const refused = status >= 400 && status < 500
    const stale = !!known && !write.deletion && status === 409
    const heading = refused ? (write.deletion ? "settings.deleteFailed" : "settings.saveFailed")
      : write.deletion ? "settings.deleteUnconfirmed" : "settings.saveUnconfirmed"
    const message = !refused ? t("settings.checkFirst") : stale ? t("settings.newerValues", write.name) : refusal && t(refusal)
    return (
      <div key={id} className="flex flex-wrap items-center gap-2">
        <strong className="wrap-anywhere">{t(heading, write.name)}</strong>
        <PortalErrorView error={write.error} message={message} />
        {/* Only the message goes. Reading the list here could take the form below from under its edits. */}
        <Button variant="ghost" onClick={() => update(id)}>{t("settings.dismiss")}</Button>
      </div>
    )
  })
  return (
    <>
      {!panel.id && elsewhere}
      <SidePanel panel={{ ...panel, select }} kind="task" title={title}
        description={row ? row.scheme + "://" + row.address : title} returnFocus={returnFocus}>
        {elsewhere.length > 0 && <div className="mb-4 space-y-2 border-b pb-4">{elsewhere}</div>}
        {adding || row ? <ProxyForm id={writeId} reload={reload} refreshing={!!proxies.refreshing} key={formKey} row={row} source={proxies.data} busy={busy} waits={waits} onSend={() => setSender(formKey)} deletion={current?.deletion} error={current?.error} update={update}
          onUnsaved={onUnsaved} leave={() => select("")} forget={forget} done={done} />
          : proxies.loading ? <PortalLoading />
            : proxies.error ? <PortalErrorView error={proxies.error} retry={proxies.reload} />
              : <PortalEmpty title={t("settings.missingProxy")} description={t("settings.missingProxyHint")} />}
      </SidePanel>
    </>
  )
}
