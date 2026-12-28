import { Heading } from "@/components/heading"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { useI18n } from "@/i18n"
import { hasPortalKey } from "@/lib/portal"
import type { Slot } from "./slot-data"

export type ReferencingSlotsProps = {
  modelKey: string
  slots?: Slot[]
  loading: boolean
  error: unknown
  reload: () => void
  keyOnly?: boolean
}

/** Lists fixed model names referencing the current model with links to their slot configuration. */
export function ReferencingSlots({
  modelKey,
  slots,
  loading,
  error,
  reload,
  keyOnly = hasPortalKey(),
}: ReferencingSlotsProps) {
  const { t } = useI18n()
  const refs = slots
    ? slots.flatMap((slot) => {
        if (slot.primary_model === modelKey) return [{ slot, role: t("models.rolePrimary") }]
        const fallbackIndex = slot.fallback_models?.indexOf(modelKey) ?? -1
        if (fallbackIndex >= 0) return [{ slot, role: t("models.roleFallback", fallbackIndex + 1) }]
        return []
      })
    : []

  return (
    <section data-referencing-slots="" className="space-y-2">
      <Heading level={2}>{t("models.referencingSlots")}</Heading>
      {keyOnly ? (
        <p data-slots-key-only="" className="text-xs text-muted-foreground">{t("models.referencingSlotsKey")}</p>
      ) : loading && !slots ? (
        <PortalLoading />
      ) : error ? (
        <PortalErrorView error={error} retry={reload} />
      ) : refs.length === 0 ? (
        <p data-slots-empty="" className="text-xs text-muted-foreground">{t("models.referencingSlotsEmpty")}</p>
      ) : (
        <ul className="divide-y border-y">
          {refs.map(({ slot, role }) => (
            <li key={slot.name} className="flex flex-wrap items-center justify-between gap-2 py-2.5 text-sm">
              <a
                href={`/models?tab=aliases&slot=${encodeURIComponent(slot.name)}`}
                className="inline-flex items-center font-mono font-semibold text-primary underline-offset-4 hover:underline max-md:min-h-11"
              >
                {slot.name}
              </a>
              <span className="text-xs text-muted-foreground">{role}</span>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}
