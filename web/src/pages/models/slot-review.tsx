import * as React from "react"
import { ArrowRight, Plus } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { MissingRate, unpricedEffect } from "./facts"
import type { Slot } from "./slot-data"
import { filterFullSlotNames, type SlotChangePreview } from "./slot-binding"

export function SlotNamePicker({
  slots,
  targetModel,
  loading,
  error,
  onSelect,
  onCancel,
}: {
  slots: Slot[]
  targetModel: string
  loading?: boolean
  error?: boolean
  onSelect: (name: string) => void
  onCancel: () => void
}) {
  const { t } = useI18n()
  const [query, setQuery] = React.useState("")
  const [creating, setCreating] = React.useState(false)
  const [newName, setNewName] = React.useState("")

  const visible = React.useMemo(
    () => filterFullSlotNames(slots, query).filter(s => s.name !== targetModel),
    [slots, query, targetModel],
  )

  return (
    <div className="space-y-2 rounded-md border bg-muted/30 p-3 text-xs" data-testid="slot-name-picker">
      {loading ? (
        <p className="text-muted-foreground">{t("vendors.slotLoadingList")}</p>
      ) : error ? (
        <p role="alert" className="text-warning">{t("vendors.slotLoadFailed")}</p>
      ) : (
        <>
          <Input
            type="search"
            aria-label={t("vendors.slotSearchPlaceholder")}
            placeholder={t("vendors.slotSearchPlaceholder")}
            value={query}
            data-testid="slot-name-search"
            onChange={e => setQuery(e.target.value)}
          />
          {visible.length > 0 ? (
            <ul className="max-h-48 divide-y overflow-y-auto rounded-md border bg-background">
              {visible.map(slot => (
                <li key={slot.name}>
                  <button
                    type="button"
                    data-testid={`slot-option-${slot.name}`}
                    className="flex w-full items-center justify-between gap-2 px-2.5 py-2 text-left hover:bg-muted/50"
                    onClick={() => onSelect(slot.name)}
                  >
                    <code className="font-mono font-semibold text-foreground">{slot.name}</code>
                    <span className="truncate font-mono text-muted-foreground">{slot.primary_model}</span>
                  </button>
                </li>
              ))}
            </ul>
          ) : (
            <p className="text-muted-foreground">{t("vendors.slotNoMatches")}</p>
          )}
          <div className="space-y-2 border-t pt-2">
            {!creating ? (
              <Button
                type="button"
                size="xs"
                variant="outline"
                data-testid="slot-create-new-toggle"
                onClick={() => setCreating(true)}
              >
                <Plus />
                {t("vendors.slotCreateNew")}
              </Button>
            ) : (
              <form
                className="flex flex-wrap items-center gap-2"
                onSubmit={e => {
                  e.preventDefault()
                  const trimmed = newName.trim()
                  if (trimmed) onSelect(trimmed)
                }}
              >
                <Input
                  autoFocus
                  required
                  aria-label={t("vendors.slotCreateNew")}
                  placeholder={t("vendors.slotCreatePlaceholder")}
                  className="font-mono md:max-w-56"
                  value={newName}
                  data-testid="slot-create-name-input"
                  onChange={e => setNewName(e.target.value)}
                />
                <Button
                  type="button"
                  size="xs"
                  disabled={!newName.trim()}
                  data-testid="slot-create-name-submit"
                  onClick={() => {
                    const trimmed = newName.trim()
                    if (trimmed) onSelect(trimmed)
                  }}
                >
                  {t("vendors.slotCreateContinue")}
                </Button>
              </form>
            )}
          </div>
        </>
      )}
      <div className="flex items-center justify-end">
        <Button type="button" size="xs" variant="ghost" data-testid="slot-picker-cancel" onClick={onCancel}>
          {t("vendors.slotReviewCancel")}
        </Button>
      </div>
    </div>
  )
}

// What the missing price of a target means, in the words of the model pages.
// Only some providers lack one when requests skip them, so the model has a price.
export function UnpricedTarget({ effect }: { effect?: string }) {
  const { t } = useI18n()
  if (!effect) return null
  const then = unpricedEffect(t, effect)
  return (
    <p data-unpriced={effect} className="text-xs text-warning">
      {effect === "skipped" ? then : then ? t("models.unpricedLine", then) : t("models.unpriced")}
    </p>
  )
}

export function RemovedTargets({ current, proposed }: { current: string[]; proposed: string[] }) {
  const { t, locale } = useI18n()
  const removed = current.filter(name => !proposed.includes(name))
  return removed.length ? <p className="text-warning wrap-anywhere">
    {t("replacement.pinned", new Intl.ListFormat(locale).format(removed))}
  </p> : null
}

export function SubscriptionImpact({ impact }: { impact: SlotChangePreview["subscriptionImpact"] }) {
  const { t } = useI18n()
  if (!impact) return null
  return <p role="status" className="text-xs font-medium text-warning">
    {t(impact === "review" ? "vendors.slotReviewSubscription" : "vendors.slotRemoveSubscription")}
  </p>
}

export function SlotTargetReview({
  preview,
  busy,
  onConfirm,
  onCancel,
}: {
  preview: SlotChangePreview
  busy?: boolean
  onConfirm: () => void
  onCancel: () => void
}) {
  const { t } = useI18n()
  const title = preview.isCreate
    ? t("vendors.slotReviewCreateTitle", preview.name)
    : t("vendors.slotReviewReplaceTitle", preview.name)
  const fallbackText = preview.preservedFallbacks.length > 0
    ? t("vendors.slotReviewFallbacks", preview.preservedFallbacks.join(" → "))
    : t("vendors.slotReviewNoFallbacks")

  return (
    <div
      role="region"
      aria-label={title}
      data-testid="slot-binding-review"
      className="space-y-2 rounded-md border bg-muted/30 p-3 text-xs"
    >
      <p className="font-semibold text-foreground">{title}</p>
      <div className="flex flex-wrap items-center gap-2 font-mono">
        <code className="font-semibold text-foreground">{preview.name}</code>
        <ArrowRight aria-hidden className="size-3.5 text-muted-foreground" />
        {preview.previousPrimary && (
          <>
            <span className="text-muted-foreground line-through">{preview.previousPrimary}</span>
            <ArrowRight aria-hidden className="size-3.5 text-muted-foreground" />
          </>
        )}
        <code className="font-semibold text-foreground">{preview.nextPrimary}</code>
      </div>
      {preview.previousPrimary && (
        <p className="text-muted-foreground">{t("vendors.slotReviewPrevious", preview.previousPrimary)}</p>
      )}
      <p className="text-muted-foreground">{t("vendors.slotReviewNext", preview.nextPrimary)}</p>
      <p className="text-muted-foreground">{fallbackText}</p>
      <SubscriptionImpact impact={preview.subscriptionImpact} />
      {!preview.subscriptionImpact && preview.unpricedEffect !== "refused" && !preview.missingRate && (
        <p className={preview.targetAvailable ? "text-success" : "text-warning"}>
          {t(preview.targetAvailable === undefined ? "vendors.slotReviewUnchecked"
            : preview.targetAvailable ? "vendors.slotReviewAvailable" : "vendors.slotReviewUnavailable")}
        </p>
      )}
      <UnpricedTarget effect={preview.unpricedEffect} />
      <MissingRate currency={preview.missingRate} />
      <div className="flex flex-wrap items-center gap-2 pt-1">
        <Button
          type="button"
          size="xs"
          disabled={busy}
          data-testid="slot-confirm-bind"
          onClick={onConfirm}
        >
          {t("vendors.slotReviewConfirm")}
        </Button>
        <Button
          type="button"
          size="xs"
          variant="ghost"
          disabled={busy}
          data-testid="slot-cancel-bind"
          onClick={onCancel}
        >
          {t("vendors.slotReviewCancel")}
        </Button>
      </div>
    </div>
  )
}
