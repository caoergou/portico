import { useId, useLayoutEffect, useRef, useState, type RefObject } from "react"
import { Check, ChevronRight, Copy } from "lucide-react"

import { copyText } from "@/components/copy-id"
import { GroupTagPicker } from "@/components/group-tag-picker"
import { PortalErrorView } from "@/components/portal"
import { sameAddress } from "@/components/side-panel"
import { NativeSelect } from "@/components/ui/native-select"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Time } from "@/components/time"
import { useI18n } from "@/i18n"
import { useTime } from "@/lib/time-zone"
import { displayCurrency } from "@/lib/currency"
import { PortalError, usePortal } from "@/lib/portal"
import { handOverKey } from "@/lib/key-handoff"
import { keyHandoffToolsPath } from "@/lib/setup-context"
import { availableModels } from "../reference/examples"
import { isValidIpAllowlist, mergeAllowedModels, parseUsdMicros, resolveExpiry, type ExpiryPreset, type Key, type KeyCreatePayload } from "./data"

const validModelList = (data: { models: unknown }) => availableModels(data?.models) !== null
type Props = {
  open: boolean
  suggestedName: string
  pending: boolean
  error: unknown
  issued?: { text: string; id: string }
  /** Who the key is for. */
  user: string
  replacement?: Key
  onReplace?: (hours: number) => void
  // Restore focus to the row menu on replacement, otherwise to Create key.
  returnFocus: RefObject<HTMLButtonElement | null>
  onClose: () => void
  onCreate: (body: KeyCreatePayload) => void
}

// One dialog issues a key and then shows it once. Keep dismissal and navigation
// behind the same guard until the clipboard has confirmed a successful copy.
export function CreateKeyDialog({ open, suggestedName, pending, error, issued, user, returnFocus, onClose, onCreate, replacement, onReplace }: Props) {
  const { t } = useI18n()
  const [copied, setCopied] = useState(false)
  const [confirming, setConfirming] = useState(false)
  // Radix restores focus after the parent has cleared the replacement.
  const trigger = useRef(returnFocus)
  useLayoutEffect(() => {
    if (open) trigger.current = returnFocus
  }, [open, returnFocus])
  const guarded = pending || (!!issued && !copied)
  if (!issued && (copied || confirming)) {
    setCopied(false)
    setConfirming(false)
  }

  useLayoutEffect(() => {
    if (!guarded) return
    const here = window.location.href
    const unload = (event: BeforeUnloadEvent) => {
      event.preventDefault()
      event.returnValue = true
    }
    // Disabling the submit button can leave focus on the document body.
    const shortcut = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") event.preventDefault()
    }
    // The shell handles same-document Back/Forward without a beforeunload.
    const leave = (event: Event) => {
      if (sameAddress(window.location.href, here) || window.confirm(t(pending ? "keys.leave_pending" : "keys.discard"))) return
      event.preventDefault()
      window.history.pushState(null, "", here)
    }
    window.addEventListener("keydown", shortcut, { capture: true })
    window.addEventListener("beforeunload", unload)
    window.addEventListener("tollarch:before-popstate", leave)
    return () => {
      window.removeEventListener("keydown", shortcut, { capture: true })
      window.removeEventListener("beforeunload", unload)
      window.removeEventListener("tollarch:before-popstate", leave)
    }
  }, [guarded, pending, t])

  function close() {
    if (pending) return
    // The clipboard is no safe place: the next copy on any page replaces the key.
    if (issued) setConfirming(true)
    else onClose()
  }
  return (
    <Dialog open={open} onOpenChange={(next) => { if (!next) close() }}>
      <DialogContent closeLabel={t("keys.close")} aria-describedby={undefined}
        onEscapeKeyDown={(e) => {
          if (pending || confirming) e.preventDefault()
          if (confirming) setConfirming(false)
        }}
        onInteractOutside={(e) => { if (pending || issued) e.preventDefault() }}
        onCloseAutoFocus={(e) => {
          const opener = trigger.current.current?.isConnected ? trigger.current.current : returnFocus.current
          if (opener?.isConnected) {
            e.preventDefault()
            opener.focus()
          }
        }}>
        {issued ? <Reveal value={issued.text} setUp={() => handOverKey({ ...issued, user, replacement: !!replacement })} lastClient={replacement?.last_client} copied={copied} onCopy={() => { setCopied(true); setConfirming(false) }}
          close={close} confirming={confirming} cancel={() => setConfirming(false)} onDone={onClose} />
          : open && (replacement && onReplace
            ? <ReplaceForm item={replacement} pending={pending} error={error} submit={onReplace} cancel={onClose} />
            : <KeyForm suggestedName={suggestedName} pending={pending} error={error} onCreate={onCreate} />)}
      </DialogContent>
    </Dialog>
  )
}

function Reveal({ value, setUp, lastClient, copied, onCopy, close, confirming, cancel, onDone }: {
  value: string; setUp: () => void; lastClient?: string; copied: boolean; onCopy: () => void; close: () => void
  confirming: boolean; cancel: () => void; onDone: () => void
}) {
  const { t } = useI18n()
  const code = useRef<HTMLElement>(null)
  const [denied, setDenied] = useState(false)
  async function copy(setup: boolean) {
    const ok = await copyText(value, code.current)
    if (code.current?.textContent !== value) return
    if (!ok) {
      window.getSelection()?.selectAllChildren(code.current)
      setDenied(true)
      return
    }
    setDenied(false)
    onCopy()
    if (setup) {
      setUp()
      onDone()
      window.history.pushState(null, "", keyHandoffToolsPath(lastClient))
      window.dispatchEvent(new Event("popstate"))
    }
  }
  return (
    <>
      <DialogHeader>
        <DialogTitle>{t("keys.created_title")}</DialogTitle>
        <DialogDescription>{t("keys.once")}</DialogDescription>
      </DialogHeader>
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <code ref={code} className="min-w-0 flex-1 basis-52 rounded-md bg-muted p-3 font-mono text-xs wrap-anywhere select-all">{value}</code>
        <Button variant={copied ? "outline" : "default"} onClick={() => copy(false)} aria-live="polite">
          {copied ? <Check /> : <Copy />}{t(copied ? "keys.copied" : "keys.copy")}
        </Button>
      </div>
      {denied && <p role="alert" className="text-warning">{t("keys.manual")}</p>}
      {confirming && <p role="alert">{t(copied ? "keys.saved_question" : "keys.discard")}</p>}
      <DialogFooter>
        {confirming ? <>
          <Button variant="outline" autoFocus onClick={cancel}>{t("keys.cancel")}</Button>
          <Button variant={copied ? "default" : "destructive"} onClick={onDone}>{t(copied ? "keys.saved_close" : "keys.discard_confirm")}</Button>
        </> : <>
          <Button variant="outline" onClick={() => copy(true)}>{t("keys.copy_setup")}</Button>
          <Button variant={copied ? "default" : "outline"} onClick={copied ? onDone : close}>{t(copied ? "keys.saved_close" : "keys.close")}</Button>
        </>}
      </DialogFooter>
    </>
  )
}

function ReplaceForm({ item, pending, error, submit, cancel }: {
  item: Key; pending: boolean; error: unknown; submit: (hours: number) => void; cancel: () => void
}) {
  const { t } = useI18n()
  const [hours, setHours] = useState(0)
  return (
    <>
      <DialogHeader>
        <DialogTitle className="wrap-anywhere">{t("keys.replace_title", item.name)}</DialogTitle>
        <DialogDescription>{t("keys.replace_hint")}<span className="block">{t(hours ? "keys.replace_grace" : "keys.replace_now")}</span></DialogDescription>
      </DialogHeader>
      <label className="grid gap-1.5">
        {t("keys.grace")}
        <NativeSelect disabled={pending} value={hours} onChange={e => setHours(Number(e.currentTarget.value))}>
          <option value={0}>{t("keys.now")}</option>
          <option value={1}>{t("keys.hour")}</option>
          <option value={24}>{t("keys.day")}</option>
        </NativeSelect>
      </label>
      {!!error && <PortalErrorView error={error} />}
      <DialogFooter>
        <Button variant="outline" disabled={pending} onClick={cancel}>{t("keys.cancel")}</Button>
        <Button disabled={pending} onClick={() => submit(hours)}>{t(pending ? "keys.replacing" : "keys.replace_key")}</Button>
      </DialogFooter>
    </>
  )
}

function KeyForm({ suggestedName, pending, error, onCreate }: Omit<Props, "open" | "issued" | "user" | "onClose" | "returnFocus" | "onReplace">) {
  const { t } = useI18n()
  const time = useTime()
  const expiryNote = useId()
  const [renderedAt] = useState(() => Date.now())
  const [name, setName] = useState(suggestedName)
  const [scopeOpen, setScopeOpen] = useState(false)
  const [expiryPreset, setExpiryPreset] = useState<ExpiryPreset>("never")
  const [customDate, setCustomDate] = useState("")
  const [budget, setBudget] = useState("")
  const [allowedModels, setAllowedModels] = useState<string[]>([])
  const [ipCidr, setIpCidr] = useState("")
  const [touched, setTouched] = useState(false)
  const catalog = usePortal<{ models: unknown }>(scopeOpen ? "/portal/api/models" : null, 0, validModelList)
  const available = availableModels(catalog.data?.models) ?? []
  const currency = displayCurrency()
  const budgetMicros = parseUsdMicros(budget)
  const resolvedExpiry = resolveExpiry(expiryPreset, customDate, renderedAt, time.zone)
  const missingName = !name.trim()
  const ipInvalid = !isValidIpAllowlist(ipCidr)
  const invalid = missingName || budgetMicros === "invalid" || resolvedExpiry === "invalid" || ipInvalid

  // The submit button handles the click, which Enter in a field also triggers.
  function submit(e: React.MouseEvent) {
    e.preventDefault()
    setTouched(true)
    if (invalid || pending) return
    const body: KeyCreatePayload = { name: name.trim() }
    if (resolvedExpiry) body.expires_at = resolvedExpiry
    if (budgetMicros !== null) {
      body.sub_budget_micros = budgetMicros
      body.sub_budget_currency = currency
    }
    const models = mergeAllowedModels(allowedModels, "")
    if (models.length > 0) body.allowed_models = models
    if (ipCidr.trim()) body.ip_allowlist_cidr = ipCidr.trim()
    onCreate(body)
  }

  return (
    <form className="grid min-w-0 gap-4" onSubmit={(e) => e.preventDefault()} noValidate>
      <DialogHeader>
        <DialogTitle>{t("keys.dialog_title")}</DialogTitle>
        <p className="text-sm text-muted-foreground">{t("keys.dialog_hint")}</p>
      </DialogHeader>
      <label className="block text-xs font-medium text-foreground">
        {t("keys.name")}
        <Input
          value={name}
          onChange={(e) => setName(e.currentTarget.value)}
          aria-label={t("keys.name")}
          aria-invalid={touched && missingName}
          autoFocus
          disabled={pending}
          className="mt-1 font-normal"
        />
      </label>
      {touched && missingName && <p className="-mt-2 text-xs text-destructive">{t("keys.name_required")}</p>}

      <details open={scopeOpen} onToggle={(e) => setScopeOpen(e.currentTarget.open)} className="group min-w-0">
        <summary className="flex min-h-9 cursor-pointer list-none items-center gap-1.5 text-xs font-medium text-muted-foreground hover:text-foreground max-md:min-h-11">
          <ChevronRight className="size-3.5 shrink-0 transition-transform group-open:rotate-90" />
          <span>{t("keys.scope")}</span>
        </summary>
        {scopeOpen && (
          <div className="mt-2 space-y-4 text-xs">
            <p className="text-muted-foreground">{t("keys.scope_hint")}</p>
            <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
              <div className="space-y-1.5">
                <label className="block font-medium text-foreground">
                  {t("keys.expiry")}
                  <NativeSelect aria-label={t("keys.expiry")} value={expiryPreset} disabled={pending}
                    onChange={(e) => setExpiryPreset(e.currentTarget.value as ExpiryPreset)} className="mt-1 block">
                    <option value="never">{t("keys.expiry_never")}</option>
                    <option value="7">{t("keys.expiry_days", 7)}</option>
                    <option value="30">{t("keys.expiry_days", 30)}</option>
                    <option value="90">{t("keys.expiry_days", 90)}</option>
                    <option value="custom">{t("keys.expiry_custom")}</option>
                  </NativeSelect>
                </label>
                {expiryPreset === "custom" && (
                  <Input type="date" value={customDate} onChange={(e) => setCustomDate(e.currentTarget.value)}
                    aria-label={t("keys.expiry_date")} aria-describedby={expiryNote} />
                )}
                {expiryPreset === "custom" && resolvedExpiry !== "invalid" && resolvedExpiry && (
                  <p id={expiryNote} className="text-muted-foreground tabular-nums">{t("keys.expiry_at")} <Time value={resolvedExpiry} className="block" /></p>
                )}
                {expiryPreset === "custom" && !customDate && (
                  <p id={expiryNote} className="text-muted-foreground">{t("keys.expiry_zone", time.zoneName())}</p>
                )}
                {resolvedExpiry === "invalid" && (customDate || touched) && <p className="text-destructive">{t("keys.expiry_invalid")}</p>}
              </div>
              <div className="space-y-1.5">
                <label className="block font-medium text-foreground">
                  {t("keys.budget", currency)}
                  <Input inputMode="decimal" value={budget} onChange={(e) => setBudget(e.currentTarget.value)} disabled={pending}
                    placeholder={t("keys.budget_placeholder")} aria-label={t("keys.budget", currency)}
                    className="mt-1 font-normal tabular-nums" />
                </label>
                <p className="text-muted-foreground">{t("keys.budget_hint")}</p>
                {budgetMicros === "invalid" && <p role="alert" className="text-destructive">{t("keys.budget_invalid")}</p>}
              </div>
            </div>
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <span className="block font-medium text-foreground">{t("keys.allowed_models")}</span>
                {catalog.loading && <span className="text-muted-foreground">{t("shell.loading")}</span>}
              </div>
              <GroupTagPicker
                testId="key-allowed-models-picker"
                allowCustom
                options={available.map((m) => ({ id: m.id, label: m.id }))}
                value={allowedModels}
                onChange={setAllowedModels}
                disabled={pending}
                placeholder={t("keys.models_placeholder")}
                addLabel={t("keys.models_add")}
                searchPlaceholder={t("keys.models_search")}
                emptyText={t("keys.models_empty")}
                selectAllLabel={t("keys.models_select_all")}
                clearAllLabel={t("keys.models_clear")}
                customLabel={(v) => t("keys.models_custom", v)}
                ariaLabel={t("keys.allowed_models")}
              />
            </div>
            <div className="space-y-1.5">
              <label className="block font-medium text-foreground">
                {t("keys.ip_cidr")}
                <Input value={ipCidr} onChange={(e) => setIpCidr(e.currentTarget.value)} disabled={pending}
                  placeholder={t("keys.ip_placeholder")} aria-label={t("keys.ip_cidr")} aria-invalid={ipInvalid}
                  className="mt-1 font-mono text-xs font-normal" />
              </label>
              {ipInvalid && <p role="alert" className="text-destructive">{t("keys.ip_invalid")}</p>}
            </div>
          </div>
        )}
      </details>

      {!!error && <>
        {error instanceof PortalError && error.status === 400 && <p>{t("keys.unavailable")}</p>}
        <PortalErrorView error={error} />
      </>}
      <DialogFooter>
        <Button type="submit" disabled={pending} onClick={submit}>
          {t(pending ? "keys.creating" : "keys.submit")}
        </Button>
      </DialogFooter>
    </form>
  )
}
