import * as React from "react"
import { MoreHorizontal } from "lucide-react"

import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { useI18n } from "@/i18n"
import { inputOnly, listOwner } from "@/lib/model-price"
import { useHeldDraft } from "@/lib/drafts"
import { exactDuration } from "@/lib/time"
import { cn } from "@/lib/utils"
import { RecentFailures } from "../status/verdict"
import type { Changes } from "./changes"
import { amount, type Directory, type Model, type Price as PriceView } from "./data"
import { cacheText, DisplayPriceSource, MissingRate, unpricedEffect } from "./facts"
import { Confirm, ConfirmRemoval } from "./removal-warning"
import { FeatureTests } from "./features"
import { Failures, PassedRecords, protocolName, SupplierDot, SupplierNotes } from "./result"
import { orderPlan, otherRemains, removeRow, saveOrder } from "./rows"
import { rowEditorKey, type PendingBindingAction } from "./binding-editor"
import { SupplierSettings } from "./supplier-settings"
import { rowName, saveSupplier, switchSupplier, testSupplier, works, type Supplier, type TestOutcome } from "./suppliers"
import { completePrice } from "./validation"

function Price({ supplier: { row, status }, d, effect, type }: { supplier: Supplier; d: Directory; effect?: string; type?: string }) {
  const { t } = useI18n()
  const price = d.route_stats[row.routes[0].id]?.price
  if (row.routes.some((r) => JSON.stringify(d.route_stats[r.id]?.price ?? null) !== JSON.stringify(price ?? null))) {
    return <span className="text-warning">{t("models.pricesDiffer")}</span>
  }
  if (!completePrice(price)) {
    const then = status.unpriced ? unpricedEffect(t, effect) : ""
    return <span data-unpriced={effect ?? ""} className="text-warning">{then ? t("models.unpricedLine", then) : t("models.unpriced")}</span>
  }
  return <PriceLines price={price} type={type} />
}

// The amounts with their unit, the cache prices and the source, of a price in
// use and of an offered one.
function PriceLines({ price, type }: { price: PriceView; type?: string }) {
  const { t } = useI18n()
  const input = amount(price.input, price.currency, true)
  const output = amount(price.output, price.currency, true)
  const code = output.match(/ [A-Z]{3}$/)?.[0] ?? ""
  const cache = cacheText(t, price)
  return (
    <>
      {inputOnly(type, price.output) ? t("models.priceLineInput", input) : t("models.priceLine", input.replace(code, ""), output)}
      {cache && <span className="block">{cache}</span>}
      <span data-price-source={price.source} className="block"><DisplayPriceSource price={price} type={type} /></span>
    </>
  )
}

// What an administrator can do about a missing price.
function Unpriced({ supplier: { status, name }, type, busy, accept, edit, setPriceRef }: {
  supplier: Supplier; type?: string; busy: boolean; accept: (model: string) => void; edit: () => void
  setPriceRef?: React.RefObject<HTMLButtonElement | null>
}) {
  const { t, locale } = useI18n()
  const offer = completePrice(status.price_offer?.price) ? status.price_offer : undefined
  const makers = [...new Set(status.official_offers?.map((o) => listOwner(t, locale, o.list)))]
  return (
    <div className="my-2 space-y-2">
      {status.official_price && !completePrice(status.official_price.price) ? <p data-official-gone="" className="text-xs text-warning">{t("models.officialGone")}</p>
        : !status.official_price && makers.length > 0 && <p data-official-available="" className="text-xs text-muted-foreground">{t("models.officialAvailable", makers.join(t("vendors.listSeparator")))}</p>}
      {offer && (
        <p data-price-offer={offer.model} className="text-xs text-muted-foreground tabular-nums">
          <span className="block wrap-anywhere text-foreground">{t("models.offer", offer.model)}</span>
          <PriceLines price={offer.price} type={type} />
        </p>
      )}
      <div className="flex flex-wrap gap-2">
        {offer && <Button variant="outline" size="sm" data-accept-price="" aria-label={t("models.usePriceNamed", name)} disabled={busy} onClick={() => accept(offer.model)}>{t("models.usePrice")}</Button>}
        <Button ref={setPriceRef} variant="outline" size="sm" data-set-price="" aria-label={t("models.setPriceNamed", name)} disabled={busy} onClick={edit}>{t("models.setPrice")}</Button>
      </div>
    </div>
  )
}

type Props = {
  notice?: React.ReactNode
  d: Directory; model: Model; suppliers: Supplier[]; index: number; changes: Changes; focused?: boolean; refresh: () => void
  editorPanel?: "settings" | "price"
  focusEditorOnMount?: boolean
  onRequestEdit?: (mode: "settings" | "price") => void
  onCloseEdit?: (key: string) => boolean
  onDirtyChange?: (dirty: boolean) => void
  pendingSwitchFrom?: string
  pendingAction?: PendingBindingAction["mode"]
  hasPendingSwitch?: boolean
  onConfirmSwitch?: () => void
  onCancelSwitch?: () => void
}

export function SupplierRow({
  d, model, suppliers, index, changes, focused, refresh, notice,
  editorPanel, focusEditorOnMount, onRequestEdit, onCloseEdit, onDirtyChange,
  pendingSwitchFrom, pendingAction, hasPendingSwitch, onConfirmSwitch, onCancelSwitch,
}: Props) {
  const { t, locale } = useI18n()
  const unread = !!useHeldDraft(false).error
  const supplier = suppliers[index]
  const { row, status, name, place, detail } = supplier
  const rowKey = rowEditorKey(row)
  const [localPanel, setLocalPanel] = React.useState<"settings" | "price" | "features" | "disable" | "remove">()
  const controlled = onRequestEdit !== undefined
  const panel = controlled ? (editorPanel ?? localPanel) : localPanel
  function setPanel(next: "settings" | "price" | "features" | "disable" | "remove" | undefined) {
    if (!controlled) {
      setLocalPanel(next)
      return
    }
    if (next === "settings" || next === "price") {
      if (changes.busy) return
      setLocalPanel(undefined)
      onRequestEdit(next)
    } else {
      if (hasPendingSwitch) onCancelSwitch?.()
      if (editorPanel) onCloseEdit?.(rowKey)
      setLocalPanel(next)
    }
  }
  const [testing, setTesting] = React.useState(false)
  const [outcome, setOutcome] = React.useState<TestOutcome>()
  const [error, setError] = React.useState<unknown>()
  const section = React.useRef<HTMLLIElement>(null)
  const settingsButton = React.useRef<HTMLButtonElement>(null)
  const setPriceButton = React.useRef<HTMLButtonElement>(null)
  const moreButton = React.useRef<HTMLButtonElement>(null)
  const mounted = React.useRef(true)
  React.useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])
  // A button cannot take the focus while a save disables it, so it waits for the end of the save.
  const refocus = React.useRef(false)
  React.useEffect(() => {
    if (changes.busy || !refocus.current) return
    refocus.current = false
    // Someone who moved on during the save keeps their place.
    const at = document.activeElement
    if (at?.isConnected && at !== document.body && !section.current?.contains(at)) return
    settingsButton.current?.focus()
  }, [changes.busy])
  function focusSettings() {
    if (settingsButton.current?.disabled) refocus.current = true
    else settingsButton.current?.focus()
  }
  const flight = React.useRef<AbortController | null>(null)
  React.useEffect(() => () => flight.current?.abort(), [])
  React.useEffect(() => { if (focused) section.current?.focus() }, [focused])
  const rows = suppliers.map((s) => s.row)
  const last = suppliers.length - 1
  const off = status.status === "disabled"
  const backups = new Set(suppliers.map((s) => s.place)).size - 1
  const others = suppliers.filter((s) => s !== supplier && s.status.status !== "disabled")
  const shown = status.formats.filter((f) => off || f.enabled)
  const failures = shown.flatMap((f) => f.status === "failing" && f.failure ? [f.failure] : [])
  const working = shown.filter((f) => f.status === "working").map((f) => f.protocol)
  const editing = panel === "settings" || panel === "price"

  async function test() {
    if (testing) return
    const control = new AbortController()
    flight.current = control
    setTesting(true)
    setOutcome(undefined)
    setError(undefined)
    try {
      const result = await testSupplier(row, undefined, control.signal)
      if (control.signal.aborted) return
      setOutcome(result)
      refresh()
    } catch (e) {
      if (!control.signal.aborted) setError(e)
    } finally {
      if (!control.signal.aborted) setTesting(false)
    }
  }
  function move(to: number) {
    const plan = orderPlan(rows, index, to)
    if (plan.length) changes.save(() => saveOrder(model.key, plan))
  }
  // Closing a panel returns the focus to the control that opened it, unless
  // another row already took over the editor while a save was in flight.
  function closePanel() {
    if (controlled && editorPanel) {
      const closed = onCloseEdit?.(rowKey)
      if (closed !== false && mounted.current) focusSettings()
      return
    }
    setLocalPanel(undefined)
    if (!mounted.current) return
    if (editing) focusSettings()
    else moreButton.current?.focus()
  }
  function cancelSwitch() {
    const target = pendingAction === "price" ? setPriceButton.current : settingsButton.current
    onCancelSwitch?.()
    target?.focus()
  }
  function turn(on: boolean) {
    setPanel(undefined)
    changes.save(() => switchSupplier(row, on))
  }
  const note = t(status.test_requests === 1 ? "models.testNoteOne" : "models.testNote", status.test_requests)
  // The gateway refused these before any call, so no request record keeps them.
  const unrecorded = outcome?.results.filter((r) => !r.ok && !failures.some((f) => f.request_id === r.request_id)) ?? []
  return (
    <li ref={section} tabIndex={-1} data-supplier={row.key} data-status={status.status} className="py-4 outline-none">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 space-y-0.5">
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <a href={"/vendors/" + encodeURIComponent(row.connection)} className="inline-flex items-center font-semibold wrap-anywhere hover:underline">{name}</a>
            {last > 0 && (
              <span data-place={place} className="text-xs text-muted-foreground">
                {place === 0 ? t("models.primary") : backups > 1 ? t("models.backupN", place) : t("models.backup")}
              </span>
            )}
            <SupplierDot status={status.status} testing={testing} />
          </div>
          {detail && <p className="font-mono text-xs wrap-anywhere text-muted-foreground">{detail}</p>}
          <p data-price="" className="text-xs text-muted-foreground tabular-nums"><Price supplier={supplier} d={d} type={model.s.model_type} effect={off ? undefined : model.s.unpriced_effect} /></p>
          {notice}
          <MissingRate currency={status.missing_rate} link />
          {status.unpriced && !editing && (
            <Unpriced supplier={supplier} type={model.s.model_type} busy={changes.busy} setPriceRef={setPriceButton} edit={() => setPanel("price")}
              accept={(base_model) => changes.save(() => saveSupplier(row, { base_model }).then(focusSettings))} />
          )}
          <SupplierNotes status={status} />
          {!off && <RecentFailures period={d.health_verdict} figures={status.recent} account={row.connection} model={row.upstream} />}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {!editing && (
            <Tooltip>
              <TooltipTrigger asChild>
                <Button variant="outline" size="sm" data-test-supplier="" aria-label={t("models.testNamed", name)} aria-description={note}
                  disabled={testing} onClick={test}>{t("models.test")}</Button>
              </TooltipTrigger>
              <TooltipContent>{note}</TooltipContent>
            </Tooltip>
          )}
          <Button ref={settingsButton} variant="outline" size="sm" className={cn(editing && "border-primary bg-accent")} data-edit-supplier="" disabled={changes.busy || (unread && !editing)}
            aria-expanded={editing} aria-label={t("models.settingsNamed", name)}
            onClick={() => controlled ? setPanel("settings") : editing ? closePanel() : setPanel("settings")}>{t("models.settings")}</Button>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button ref={moreButton} variant="outline" size="icon-sm" disabled={changes.busy} aria-label={t("models.moreNamed", name)}><MoreHorizontal /></Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-auto" onCloseAutoFocus={(e) => {
              const next = section.current?.querySelector<HTMLElement>("[data-cancel], [data-feature-tests] button")
              if (!next) return
              e.preventDefault()
              next.focus()
            }}>
              {index > 0 && <DropdownMenuItem data-move="first" onSelect={() => move(0)}>{t("models.makeFirst")}</DropdownMenuItem>}
              {index > 1 && <DropdownMenuItem data-move="up" onSelect={() => move(index - 1)}>{t("models.moveUp")}</DropdownMenuItem>}
              {index < last - 1 && <DropdownMenuItem data-move="down" onSelect={() => move(index + 1)}>{t("models.moveDown")}</DropdownMenuItem>}
              {index < last && <DropdownMenuItem data-move="last" onSelect={() => move(last)}>{t("models.moveLast")}</DropdownMenuItem>}
              {/* These take the place of the open settings, and their draft would be gone. */}
              <DropdownMenuItem data-switch={off ? "on" : "off"} disabled={editing}
                onSelect={() => off ? turn(true) : others.some((s) => works(s.status.status) && !s.status.skipped) ? turn(false) : setPanel("disable")}>
                {t(off ? "models.enable" : "models.disable")}
              </DropdownMenuItem>
              <DropdownMenuItem data-features="" disabled={editing} onSelect={() => setPanel("features")}>{t("models.testFeatures")}</DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem variant="destructive" data-remove="" disabled={editing} onSelect={() => setPanel("remove")}>{t("models.remove")}</DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      </div>
      {!testing && <Failures results={failures} d={d} others={off ? [] : working} />}
      {!testing && unrecorded.length > 0 && <Failures results={unrecorded} d={d} others={[]} />}
      {!!error && <PortalErrorView error={error} />}
      <p role="status" className="text-xs text-success">
        {outcome?.passed && !testing && <span className="mt-2 block">{t("models.testPassed", exactDuration(Math.max(...outcome.results.map((r) => r.elapsed_ms)), locale, t))}</span>}
      </p>
      {!testing && outcome?.works && <p className="flex flex-wrap gap-x-3"><PassedRecords outcome={outcome} d={d} /></p>}
      {pendingSwitchFrom && onConfirmSwitch && onCancelSwitch && (
        <Confirm
          label={t(pendingAction === "close" ? "models.discardAndClose" : "models.discardAndSwitch")}
          busy={changes.busy}
          run={() => {
            onConfirmSwitch()
            if (pendingAction === "close") focusSettings()
          }}
          cancel={cancelSwitch}
          testId="confirm-switch-editor"
        >
          {pendingAction === "close"
            ? t("models.closeDiscardPrompt", pendingSwitchFrom)
            : t("models.switchDiscardPrompt", pendingSwitchFrom, rowName(supplier))}
        </Confirm>
      )}
      {editing && (
        <SupplierSettings refresh={refresh} d={d} supplier={supplier} changes={changes} close={closePanel} toPrice={panel === "price"} focusOnMount={focusEditorOnMount} onDirtyChange={onDirtyChange} />
      )}
      {panel === "features" && <FeatureTests routes={row.routes.filter((r) => off || r.enabled)} name={(id) => protocolName(d, id)} close={closePanel} />}
      {!hasPendingSwitch && panel === "disable" && (
        <Confirm label={t("models.disable")} busy={changes.busy} run={() => turn(false)} cancel={closePanel}>
          {t(others.length ? "models.disableLastWorking" : "models.disableLast", model.key)}
        </Confirm>
      )}
      {!hasPendingSwitch && panel === "remove" && (
        <ConfirmRemoval model={model.key} provider={name} groups={model.s.removal_groups} others={otherRemains(rows, row.connection, row.upstream)} busy={changes.busy} cancel={closePanel}
          run={() => { setPanel(undefined); changes.save(() => removeRow(row, model.s.removal_groups), last ? {} : { next: { tab: "catalog" } }) }} />
      )}
    </li>
  )
}
