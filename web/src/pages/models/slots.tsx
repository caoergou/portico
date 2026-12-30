import { useLayoutEffect, useRef, useState } from "react"
import { ArrowDown, ArrowRight, ArrowUp, ChevronDown, History, Pencil, Plus, Trash2, X } from "lucide-react"
import { Heading } from "@/components/heading"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { StatusDot } from "@/components/status-dot"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { useI18n } from "@/i18n"
import { useHeldDraft } from "@/lib/drafts"
import { hasPortalKey, PortalError, usePortal } from "@/lib/portal"
import type { Model } from "./data"
import { NameConflict, sameFallbacks, saveSlot, slotsPath, validSlots, type Slot } from "./slot-data"
import { allTargets, buildSlotChangePreview, isModelAvailable, pickDefaultTarget, subscriptionImpact, targetState, usableTargets, type SlotChangePreview } from "./slot-binding"
import { MissingRate } from "./facts"
import { RemovedTargets, SlotTargetReview, SubscriptionImpact, UnpricedTarget } from "./slot-review"
import { ReplacementReview } from "./replacement-review"

export function SlotError({ error, retry }: { error: Error; retry?: () => void }) {
  const { t } = useI18n()
  if (!(error instanceof NameConflict) && !(error instanceof PortalError && error.status === 400)) {
    return <PortalErrorView error={error} retry={retry} />
  }
  return <div role="alert" className="space-y-1 pb-3 wrap-anywhere">
    <p className="text-destructive">{t(error instanceof NameConflict ? "models.slotConflict" : "models.slotInvalid")}</p>
    {error instanceof NameConflict && <p>{error.conflicts.map(key => t(`models.conflict_${key}`)).join(" · ")}</p>}
    {error.requestId && <p className="font-mono text-xs text-muted-foreground">{t("shell.request_id", error.requestId)}</p>}
  </div>
}

function ModelChoice({ label, value, options, off = [], placeholder, disabled, onChange }: {
  label: string; value: string; options: string[]; off?: string[]; placeholder?: string; disabled?: boolean; onChange: (key: string) => void
}) {
  return <Select value={value} onValueChange={onChange} disabled={disabled}>
    <SelectTrigger aria-label={label} className={value ? "font-mono" : undefined}><SelectValue placeholder={placeholder ?? label} /></SelectTrigger>
    <SelectContent>
      {options.map(key => <SelectItem key={key} value={key} disabled={off.includes(key)} className="font-mono">{key}</SelectItem>)}
    </SelectContent>
  </Select>
}

type FallbackControl = { action: "up" | "down" | "remove"; index: number }

// The moved row keeps its direction until the button reaches a disabled edge.
// After removal the following row takes its place, or the preceding row at the end.
export function fallbackFocus(control: FallbackControl, length: number): FallbackControl | null {
  if (!length) return null
  const { action, index } = control
  if (action === "remove") return { action, index: Math.min(index, length - 1) }
  if (index === 0) return { action: "down", index }
  if (index === length - 1) return { action: "up", index }
  return control
}

function Fallbacks({ list, choices, change, defaultOpen = false }: {
  list: string[]; choices: string[]; change: (next: string[]) => void; defaultOpen?: boolean
}) {
  const { t } = useI18n()
  const editor = useRef<HTMLDetailsElement>(null)
  const pending = useRef<FallbackControl | null>(null)
  useLayoutEffect(() => {
    const root = editor.current
    if (!root || !pending.current) return
    const next = fallbackFocus(pending.current, list.length)
    pending.current = null
    const button = next && root.querySelectorAll<HTMLButtonElement>(`[data-fallback="${next.action}"]`)[next.index]
    const target = button ?? root.querySelector<HTMLElement>("[role=combobox]:enabled") ?? root.querySelector("summary")
    target?.focus()
  }, [list])

  function move(from: number, to: number) {
    pending.current = { action: from < to ? "down" : "up", index: to }
    const next = list.slice()
    next[from] = list[to]
    next[to] = list[from]
    change(next)
  }
  return <details ref={editor} open={defaultOpen || undefined} className="group min-w-0 max-w-full open:basis-full">
    <summary className="flex min-h-9 w-fit cursor-pointer items-center gap-1 max-md:min-h-11">
      <ChevronDown aria-hidden className="size-4 text-muted-foreground group-open:rotate-180" />
      {t("models.fallbacks")}
      {list.length > 0 && <span className="tabular-nums text-muted-foreground">{list.length}</span>}
    </summary>
    <p className="max-w-2xl text-xs text-muted-foreground">{t("models.fallbackHint")}</p>
    {list.length > 0 && <>
      <p className="mt-1 text-xs text-muted-foreground">{t("models.fallbackTarget")}</p>
      <ol className="mt-2 max-w-md divide-y">
        {list.map((key, i) => <li key={key} className="flex items-center gap-1 py-1">
          <span className="mr-1 text-muted-foreground tabular-nums">{i + 1}</span>
          <code className="mr-auto wrap-anywhere">{key}</code>
          <Button type="button" size="icon-lg" variant="ghost" data-fallback="up" aria-label={t("models.up", key)}
            disabled={i === 0} onClick={() => move(i, i - 1)}><ArrowUp /></Button>
          <Button type="button" size="icon-lg" variant="ghost" data-fallback="down" aria-label={t("models.down", key)}
            disabled={i === list.length - 1} onClick={() => move(i, i + 1)}><ArrowDown /></Button>
          <Button type="button" size="icon-lg" variant="ghost" data-fallback="remove" aria-label={t("models.removeFallback", key)}
            onClick={() => {
              pending.current = { action: "remove", index: i }
              change(list.filter(item => item !== key))
            }}><X /></Button>
        </li>)}
      </ol>
    </>}
    <div className="mt-2">
      <ModelChoice label={t("models.addFallback")} placeholder={t(choices.length ? "models.addFallback" : "models.noFallbacks")}
        disabled={!choices.length} value="" options={choices} onChange={key => {
          if (choices.length === 1) pending.current = { action: "remove", index: list.length }
          change([...list, key])
        }} />
    </div>
  </details>
}

// The saved target stays visible after its model is gone, but cannot be chosen.
const missing = (targets: string[], slot?: Slot) => slot && !targets.includes(slot.primary_model) ? [slot.primary_model] : []
const withCurrent = (targets: string[], slot?: Slot) => [...missing(targets, slot), ...targets]

function sameSlot(a?: Slot, b?: Slot) {
  return !!a && !!b && a.name === b.name && a.revision === b.revision
}

export function SlotsPanel({
  models,
  slots,
  subscriptionModels,
  loading,
  error,
  reload,
  hideHeading = false,
  highlightedSlot,
  turn,
}: {
  models: Model[]
  slots?: Slot[]
  subscriptionModels?: string[]
  loading: boolean
  error: unknown
  reload: () => void
  hideHeading?: boolean
  highlightedSlot?: string | null
  turn?: number
}) {
  const { t } = useI18n()
  const [adding, setAdding] = useState<{ name: string; target: string; fallbacks: string[] }>()
  const [editing, setEditing] = useState<{ slot: Slot; target: string; fallbacks: string[] }>()
  const [reviewing, setReviewing] = useState<{ slot: Slot; preview: SlotChangePreview; reopen?: true; receipts?: Slot[] }>()
  const [draft, setDraft] = useState<{ name: string; target: string; fallbacks: string[] }>()
  const latest = slots?.find(slot => slot.name === draft?.name)
  const active = draft && latest && !loading && !error && latest.primary_model === draft.target && sameFallbacks(draft.fallbacks, latest.fallback_models)
  const [removing, setRemoving] = useState<Slot>()
  const [busy, setBusy] = useState(false)
  const [feedback, setFeedback] = useState<Error | Slot>()
  const page = useHeldDraft(!!(adding || editing || reviewing || removing || draft))
  const locked = loading || !!error || !!page.error

  const usesPlan = (name: string) => subscriptionModels?.includes(name)
  const slotNames = new Set(slots?.map(s => s.name))
  const targets = allTargets(models, slotNames)
  const readyTargets = usableTargets(models, slotNames)
  const disabledTargets = targets.filter(key => !isModelAvailable(models.find(m => m.key === key)))
  const listRef = useRef<HTMLUListElement>(null)
  const hasHighlighted = Boolean(highlightedSlot && slots?.some(s => s.name === highlightedSlot))
  useLayoutEffect(() => {
    if (!hasHighlighted || !highlightedSlot || !listRef.current) return
    const target = listRef.current.querySelector<HTMLElement>(`[data-slot-name="${CSS.escape(highlightedSlot)}"]`)
    target?.scrollIntoView?.({ block: "center" })
  }, [hasHighlighted, highlightedSlot])

  if (editing && !busy && !locked) {
    const live = slots?.find(s => s.name === editing.slot.name)
    if (!sameSlot(editing.slot, live)) {
      const { slot, target, fallbacks } = editing
      if (!reviewing && slot.review_supported && (target !== slot.primary_model || !sameFallbacks(fallbacks, slot.fallback_models))) {
        setDraft({ name: slot.name, target, fallbacks })
      }
      setEditing(undefined)
    }
  }
  if (reviewing && !busy && !locked) {
    // A successful write refreshes the list and returns a receipt independently.
    const live = slots?.find(s => s.name === reviewing.slot.name)
    if (!sameSlot(reviewing.slot, live) && !reviewing.receipts?.some(s => sameSlot(s, live))) {
      if (reviewing.slot.review_supported && !reviewing.receipts && !reviewing.reopen) {
        const { name, nextPrimary: target, preservedFallbacks: fallbacks } = reviewing.preview
        setDraft({ name, target, fallbacks })
      }
      setReviewing(undefined)
    }
  }
  if (removing) {
    const live = slots?.find(s => s.name === removing.name)
    if (!sameSlot(removing, live)) setRemoving(undefined)
  }

  function reset() {
    setAdding(undefined)
    setDraft(undefined)
    setEditing(undefined)
    setReviewing(undefined)
    setRemoving(undefined)
    setFeedback(undefined)
  }

  function compare(slot: Slot, target: string, fallbacks: string[]) {
    const preview = buildSlotChangePreview({
      name: slot.name, existing: slot, nextPrimary: target, fallbacks, subscriptionModels,
      ...targetState(models.find(m => m.key === target)?.s),
    })
    setReviewing({ slot, preview })
  }

  function keepDraft(name: string, target: string, fallbacks: string[]) {
    reset()
    setDraft({ name, target, fallbacks })
    reload()
  }

  function startAdd() {
    reset()
    setAdding({
      name: slots?.length ? "" : "tollarch/coding",
      target: pickDefaultTarget(models, slotNames),
      fallbacks: [],
    })
  }

  async function submitSave(slot: Slot | undefined, slotName: string, target: string | null, fallbacks?: string[]) {
    const id = slot?.name ?? slotName.trim()
    if (busy || locked || !id || (!slot && target === null)) return
    setBusy(true)
    setFeedback(undefined)
    try {
      const editedChain = !sameFallbacks(fallbacks ?? [], slot?.fallback_models)
      const chain = target === null ? undefined : (editedChain || (fallbacks?.length ?? 0) > 0 ? fallbacks : undefined)
      const receipt = await saveSlot(id, slot?.revision ?? 0, target, chain)
      reset()
      reload()
      setFeedback(receipt)
    } catch (err) {
      if (err instanceof PortalError && err.status === 409 && !(err instanceof NameConflict)) {
        if (slot?.review_supported && target !== null) keepDraft(id, target, fallbacks ?? [])
        else { reset(); reload() }
      }
      setFeedback(err instanceof Error ? err : new PortalError(0, ""))
    } finally {
      setBusy(false)
    }
  }

  const savedSlot = feedback && !(feedback instanceof Error) ? feedback : undefined
  const empty = slots?.length === 0 && !adding
  const reviewingChange = reviewing?.slot.review_supported

  return (
    <section className="space-y-3" data-testid="slots-panel">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 space-y-1">
          {!hideHeading && (
            <div className="flex flex-wrap items-baseline gap-2">
              <Heading level={2}>{t("models.slots")}</Heading>
              {slots && <span className="text-xs font-semibold tabular-nums text-muted-foreground">{slots.length}</span>}
              {(busy || savedSlot) && (
                <span role="status" className="text-xs text-muted-foreground">
                  {t(busy ? "models.saving" : "models.saved")}
                </span>
              )}
            </div>
          )}
          {hideHeading && (busy || savedSlot) && (
            <span role="status" className="block text-xs text-muted-foreground">
              {t(busy ? "models.saving" : "models.saved")}
            </span>
          )}
          {!empty && !reviewingChange && <p className="text-xs text-muted-foreground">{t("models.slotsDesc")}</p>}
        </div>
        {slots && !empty && !reviewingChange && readyTargets.length > 0 && (
          <Button type="button" variant="outline" disabled={busy || !!adding} onClick={startAdd}>
            <Plus />{t("models.addSlot")}
          </Button>
        )}
      </div>

      {slots && targets.length > 0 && readyTargets.length === 0 && (
        <p role="status" className="rounded-md border border-warning/40 bg-warning/10 p-3 text-xs text-warning">
          {t("vendors.slotNoAvailableTargets")}
        </p>
      )}

      {loading && !slots && <PortalLoading />}
      {!!error && <PortalErrorView error={error} retry={reload} />}
      {feedback instanceof Error && <SlotError error={feedback} retry={draft ? undefined : () => { reset(); reload() }} />}
      {draft && <div data-testid="slot-draft" className="flex flex-wrap items-center gap-2 text-xs wrap-anywhere">
        <span>{t(active ? "replacement.active" : "replacement.draft", draft.name)}</span>
        <code>{[draft.target, ...draft.fallbacks].join(" → ")}</code>
        {latest?.review_supported && !active && <Button type="button" variant="outline" disabled={locked || busy}
          onClick={() => { reset(); compare(latest, draft.target, draft.fallbacks) }}>
          {t("replacement.review")}
        </Button>}
        <Button type="button" variant="ghost" disabled={busy} onClick={reset}>{t(active ? "models.close" : "models.cancel")}</Button>
      </div>}

      {adding && (
        <form
          className="space-y-3 border-y py-4"
          onSubmit={e => {
            e.preventDefault()
            const chosen = models.find(m => m.key === adding.target)
            if (adding.name.trim() && adding.target && isModelAvailable(chosen)) {
              void submitSave(undefined, adding.name, adding.target, adding.fallbacks)
            }
          }}
        >
          <fieldset disabled={busy} className="space-y-3">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <Input
                required
                aria-label={t("models.slotName")}
                autoFocus
                className="font-mono md:max-w-56"
                placeholder="tollarch/coding"
                value={adding.name}
                onChange={e => { setAdding({ ...adding, name: e.target.value }); setFeedback(undefined) }}
              />
              <ArrowRight aria-hidden className="hidden size-4 text-muted-foreground md:block" />
              <ModelChoice label={t("models.target")} value={adding.target} options={targets} off={[...adding.fallbacks, ...disabledTargets]}
                onChange={target => { setAdding({ ...adding, target }); setFeedback(undefined) }} />
              <Button type="submit" disabled={locked || !adding.name.trim() || !adding.target || !isModelAvailable(models.find(m => m.key === adding.target))}>
                {t("models.bind")}
              </Button>
              <Button type="button" variant="ghost" onClick={reset}>
                {t("models.cancel")}
              </Button>
            </div>
            <SubscriptionImpact impact={[adding.target, ...adding.fallbacks].some(usesPlan) ? "review" : undefined} />
            <UnpricedTarget effect={models.find(m => m.key === adding.target)?.s?.unpriced_effect} />
            <MissingRate currency={models.find(m => m.key === adding.target)?.s?.missing_rate} />
            {adding.target && (
              <Fallbacks
                list={adding.fallbacks}
                choices={targets.filter(key => key !== adding.target && !adding.fallbacks.includes(key))}
                change={next => { setAdding({ ...adding, fallbacks: next }); setFeedback(undefined) }}
              />
            )}
            <p className="text-xs text-muted-foreground">{t("models.slotHint")}</p>
          </fieldset>
        </form>
      )}

      {empty && (
        <div className="border-y py-5">
          <p className="font-semibold">{t("models.slotsEmptyTitle")}</p>
          <p className="mt-1 max-w-2xl text-xs text-muted-foreground">{t("models.slotsEmptyHint")}</p>
          {readyTargets.length > 0 && (
            <Button type="button" variant="outline" className="mt-3" disabled={busy} onClick={startAdd}>
              <Plus />{t("models.addSlot")}
            </Button>
          )}
        </div>
      )}

      {slots && slots.length > 0 && (
        <ul ref={listRef} className="divide-y border-y">
          {slots.map(slot => {
            const isEditing = editing && sameSlot(editing.slot, slot)
            const isReviewing = reviewing?.slot.name === slot.name
            const isRemoving = removing && sameSlot(removing, slot)
            if (isRemoving) {
              return (
                <li key={slot.name} className="flex flex-wrap items-center justify-between gap-3 py-4">
                  <p className="wrap-anywhere text-sm">{t("models.confirmRemove", slot.name)}</p>
                  <SubscriptionImpact impact={[slot.primary_model, ...slot.fallback_models ?? []].some(usesPlan) ? "remove" : undefined} />
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      type="button"
                      variant="destructive"
                      disabled={busy || locked}
                      onClick={() => void submitSave(slot, slot.name, null)}
                    >
                      {t("models.removeSlot")}
                    </Button>
                    <Button type="button" variant="outline" disabled={busy} onClick={reset}>
                      {t("models.cancel")}
                    </Button>
                  </div>
                </li>
              )
            }
            if (isReviewing && reviewing) {
              return (
                <li key={slot.name} className="py-4">
                  {reviewing.slot.review_supported ? <ReplacementReview
                    subscriptionModels={subscriptionModels} original={reviewing.slot} preview={reviewing.preview} reopen={reviewing.reopen} turn={turn}
                    busy={busy} locked={locked} setBusy={setBusy}
                    saved={receipt => { setReviewing({ ...reviewing, receipts: [...reviewing.receipts ?? [], receipt] }); reload() }}
                    close={stale => {
                      if (stale) { reset(); reload() }
                      else if (reviewing.receipts) reset()
                      else setReviewing(undefined)
                    }} reload={() => {
                      if (reviewing.receipts || reviewing.reopen) { reset(); reload() }
                      else keepDraft(slot.name, reviewing.preview.nextPrimary, reviewing.preview.preservedFallbacks)
                    }}
                  /> : <SlotTargetReview
                    preview={reviewing.preview}
                    busy={busy || locked}
                    onConfirm={() => void submitSave(slot, slot.name, reviewing.preview.nextPrimary, reviewing.preview.preservedFallbacks)}
                    onCancel={reset}
                  />}
                </li>
              )
            }
            if (isEditing) {
              const fallbackEdited = !sameFallbacks(editing.fallbacks, slot.fallback_models)
              const targetReplaced = editing.target !== slot.primary_model
              const hasChanged = fallbackEdited || targetReplaced
              return (
                <li key={slot.name} className="py-4">
                  <form
                    className="space-y-3"
                    onSubmit={e => {
                      e.preventDefault()
                      if (locked || !hasChanged || !editing.target) return
                      const preview = buildSlotChangePreview({
                        name: slot.name,
                        existing: slot,
                        nextPrimary: editing.target,
                        fallbacks: editing.fallbacks,
                        subscriptionModels,
                        ...targetState(models.find(m => m.key === editing.target)?.s),
                      })
                      if (slot.review_supported || targetReplaced || preview.subscriptionImpact) {
                        setReviewing({ slot, preview })
                        return
                      }
                      void submitSave(slot, slot.name, editing.target, editing.fallbacks)
                    }}
                  >
                    <fieldset disabled={busy} className="space-y-3">
                      <div className="flex min-w-0 flex-wrap items-center gap-2">
                        <code className="font-mono font-semibold">{slot.name}</code>
                        <ArrowRight aria-hidden className="size-4 shrink-0 text-muted-foreground" />
                        <ModelChoice label={t("models.target")} value={editing.target} options={withCurrent(targets, slot)}
                          off={[...editing.fallbacks, ...missing(targets, slot)]}
                          onChange={target => { setEditing({ ...editing, target }); setFeedback(undefined) }} />
                        <Button type="submit" variant="outline" data-testid={`slot-review-submit-${slot.name}`} disabled={locked || !hasChanged || !editing.target}>
                          {t(slot.review_supported ? "replacement.review" : fallbackEdited ? "models.saveSlot" : "models.switch")}
                        </Button>
                        <Button type="button" variant="ghost" onClick={reset}>
                          {t("models.cancel")}
                        </Button>
                      </div>
                      <Fallbacks
                        defaultOpen={!!editing.fallbacks.length}
                        list={editing.fallbacks}
                        choices={targets.filter(key => key !== editing.target && !editing.fallbacks.includes(key))}
                        change={next => { setEditing({ ...editing, fallbacks: next }); setFeedback(undefined) }}
                      />
                      {hasChanged && <p className="text-xs text-muted-foreground">{t("models.slotHint")}</p>}
                      {hasChanged && slot.review_supported && <details key={JSON.stringify([editing.target, ...editing.fallbacks])}
                        className="group space-y-2 text-xs">
                        <summary className="flex min-h-9 w-fit cursor-pointer items-center gap-1 text-muted-foreground max-md:min-h-11">
                          <ChevronDown aria-hidden className="size-4 group-open:rotate-180" />
                          {t("replacement.skip")}
                        </summary>
                        <p className="text-warning">{t("replacement.risk")}</p>
                        <SubscriptionImpact impact={subscriptionImpact(
                          [slot.primary_model, ...slot.fallback_models ?? []], [editing.target, ...editing.fallbacks], subscriptionModels,
                        )} />
                        <RemovedTargets current={[slot.primary_model, ...(slot.fallback_models ?? [])]} proposed={[editing.target, ...editing.fallbacks]} />
                        <UnpricedTarget effect={models.find(m => m.key === editing.target)?.s?.unpriced_effect} />
                        <MissingRate currency={models.find(m => m.key === editing.target)?.s?.missing_rate} />
                        <Button type="button" variant="outline" data-testid="slot-direct-save" disabled={busy || locked || !editing.target}
                          onClick={() => void submitSave(slot, slot.name, editing.target, editing.fallbacks)}>
                          {t(busy ? "models.saving" : "replacement.saveDirect")}
                        </Button>
                      </details>}
                    </fieldset>
                  </form>
                </li>
              )
            }
            const chain = slot.fallback_models ?? []
            const previous = slot.review_supported && slot.previous
            const primary = models.find(m => m.key === slot.primary_model)
            const primaryUnavailable = !primary || primary.s?.status === "disabled"
            const hasReadyFallback = primaryUnavailable && chain.some(fb => {
              const m = models.find(x => x.key === fb)
              return !!m && m.s?.status !== "disabled"
            })
            const successor = primary?.s?.retired || slot.review_supported && (primary?.s?.sunset_date || primary?.s?.deprecation_date)
              ? primary.s.successor_model : undefined
            const canUpgradeNow = Boolean(successor && targets.includes(successor))
            const highlighted = !!highlightedSlot && slot.name === highlightedSlot
            return (
              <li key={slot.name} data-slot-name={slot.name} data-slot-highlighted={highlighted || undefined} className={highlighted ? "flex flex-col gap-3 rounded-md bg-accent/50 px-3 py-4 lg:flex-row lg:items-center lg:justify-between" : "flex flex-col gap-3 py-4 lg:flex-row lg:items-center lg:justify-between"}>
                <div className="min-w-0 space-y-1.5 wrap-anywhere">
                  <div className="flex flex-wrap items-center gap-2">
                    <code className="font-mono font-semibold">{slot.name}</code>
                    <ArrowRight aria-hidden className="size-4 shrink-0 text-muted-foreground" />
                    <code className="font-mono text-xs text-foreground">{slot.primary_model}</code>
                    {primaryUnavailable && (
                      <StatusDot
                        tone={hasReadyFallback ? "warn" : "danger"}
                        className={hasReadyFallback ? "text-xs text-warning" : "text-xs text-destructive"}
                        label={t(hasReadyFallback ? "models.slotPrimaryUnavailable" : "models.slotTargetUnavailable")}
                      />
                    )}
                    {successor && (
                      <StatusDot
                        tone="warn"
                        className="text-xs text-warning"
                        label={t(primary?.s?.retired ? "models.slotRetiredNotice" : "models.recommendedSuccessor", successor)}
                      />
                    )}
                  </div>
                  <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">
                    <span>{t("models.fallbacksLabel")}</span>
                    {chain.length > 0 ? (
                      chain.map((fb, idx) => (
                        <code key={fb} className="font-mono text-foreground">
                          {idx > 0 ? "· " : ""}{idx + 1}. {fb}
                        </code>
                      ))
                    ) : (
                      <span>{t("models.noFallbackChain")}</span>
                    )}
                  </div>
                </div>
                <div className="flex shrink-0 flex-wrap items-center gap-2">
                  {canUpgradeNow && successor && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      data-testid="slot-upgrade-successor"
                      className="h-auto min-h-7 max-w-full whitespace-normal wrap-anywhere"
                      disabled={busy}
                      onClick={() => {
                        const preview = buildSlotChangePreview({
                          name: slot.name,
                          existing: slot,
                          nextPrimary: successor,
                          subscriptionModels,
                          ...targetState(models.find(m => m.key === successor)?.s),
                        })
                        reset()
                        setReviewing({ slot, preview })
                      }}
                    >
                      {t(slot.review_supported ? "replacement.reviewTarget" : "models.slotUpgradeNow", successor)}
                    </Button>
                  )}
                  {previous && <Button type="button" size="sm" variant="ghost" disabled={busy}
                    data-testid={`slot-last-change-${slot.name}`} onClick={() => {
                      reset()
                      const preview = buildSlotChangePreview({ name: slot.name, existing: slot,
                        nextPrimary: previous.primary_model, fallbacks: previous.fallback_models, subscriptionModels })
                      setReviewing({ slot, preview, reopen: true })
                    }}>
                    <History />{t("replacement.lastChange")}
                  </Button>}
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    data-testid={`slot-edit-${slot.name}`}
                    disabled={busy}
                    onClick={() => {
                      reset()
                      setEditing({ slot, target: slot.primary_model, fallbacks: slot.fallback_models ?? [] })
                    }}
                  >
                    <Pencil />{t("models.edit")}
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="-me-2.5"
                    disabled={busy}
                    aria-label={t("models.removeSlot")}
                    onClick={() => { reset(); setRemoving(slot) }}
                  >
                    <Trash2 />
                  </Button>
                </div>
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}

export function useModelSlots() {
  const query = usePortal(hasPortalKey() ? null : slotsPath, 0, validSlots)
  return {
    reload: query.reload,
    list: query.data?.slots,
    subscriptionModels: query.data?.subscription_models,
    loading: query.loading || !!query.refreshing,
    error: query.error,
  }
}
