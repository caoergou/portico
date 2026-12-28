import { Heading } from "@/components/heading"
import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { ruleName } from "@/lib/guardrail-rules"
import type { PortalErrorDetail } from "@/lib/portal"
import type { GuardrailAction } from "./guardrails"

type Translate = ReturnType<typeof useI18n>["t"]

/** What the gateway can still read of a damaged policy. A missing field cannot be read. */
export type GuardrailRemains = {
  action?: GuardrailAction | "redact_only"
  enable_secrets?: boolean
  enable_pii?: boolean
  off_kinds?: string[]
  exempt_private_channel?: boolean
  /** Set through the API. 0 counts every match. */
  min_score?: number
  patterns_kept?: number
  /** Places in the list of custom patterns, from 1. */
  patterns_damaged?: number[]
}

/** Names what the damaged policy did, and what a replacement keeps and loses. */
export function remainsLines(saved: GuardrailRemains | undefined, t: Translate): { read: string[]; lost: string[] } {
  if (!saved) return { read: [], lost: [t("settings.guardRemains.none")] }
  const list = (items: string[]) => items.join(t("guardrail.separator"))
  const read: string[] = [], lost: string[] = [], unknown: string[] = []
  if (saved.action) read.push(t("settings.guardPending.mode", t(`settings.guardrailBadge.${saved.action}`)))
  else unknown.push(t("settings.guardRemains.unknownMode"))
  if (saved.enable_secrets === undefined || saved.enable_pii === undefined || !saved.off_kinds) unknown.push(t("settings.guardRemains.unknownKinds"))
  else {
    const off = [...(saved.enable_secrets ? [] : [t("settings.guardRemains.keys")]), ...saved.off_kinds.map((kind) => ruleName(kind, t)), ...(saved.enable_pii ? [] : [t("settings.guardRemains.personal")])]
    read.push(off.length ? t("settings.guardRemains.off", list(off)) : t("settings.guardRemains.all"))
  }
  if (saved.exempt_private_channel) read.push(t("settings.guardRemains.internal"))
  else if (saved.exempt_private_channel === undefined) unknown.push(t("settings.guardRemains.unknownInternal"))
  if (saved.patterns_kept) read.push(saved.patterns_kept === 1 ? t("settings.guardRemains.kept_one") : t("settings.guardRemains.kept", saved.patterns_kept))
  if (saved.min_score === undefined) unknown.push(t("settings.guardRemains.unknownScore"))
  else if (saved.min_score > 0) lost.push(t("settings.guardRemains.score", saved.min_score))
  if (saved.patterns_damaged?.length) lost.push(t(saved.patterns_damaged.length === 1 ? "settings.guardRemains.damaged_one" : "settings.guardRemains.damaged", list(saved.patterns_damaged.map(String))))
  if (saved.patterns_kept === undefined) lost.push(t("settings.guardRemains.unknownPatterns"))
  if (unknown.length) read.push(t("settings.guardRemains.unknown", list(unknown)))
  return { read, lost }
}

/** Replaces a damaged policy, after naming what goes with it. */
export function GuardrailRepair({ detail, saving, error, retry, replace }: {
  detail: PortalErrorDetail
  saving: boolean
  error?: Error
  retry: () => void
  replace: (action: "block" | "redact_restore") => void
}) {
  const { t } = useI18n()
  const { read, lost } = remainsLines(detail.saved as GuardrailRemains | undefined, t)
  return (
    <div className="max-w-180 space-y-4 rounded-lg border border-destructive bg-destructive-soft p-4 text-sm text-foreground md:p-5" data-testid="guardrail-repair">
      <div className="space-y-1">
        <Heading level={2} className="text-destructive">{t("settings.guardRepairTitle")}</Heading>
        <p>{t(detail.enforced === "blocked" ? "settings.guardDamagedBlocked" : "settings.guardDamagedPrevious")}</p>
      </div>
      <div className="space-y-1.5">
        <Heading level={3}>{t("settings.guardRemains")}</Heading>
        <ul className="list-disc space-y-1 ps-5">
          {read.map((line) => <li key={line}>{line}</li>)}
          {lost.map((line) => <li key={line} className="font-semibold text-destructive">{line}</li>)}
        </ul>
      </div>
      <p>{t("settings.guardRepairNew")}</p>
      {error && <PortalErrorView error={error} retry={retry} />}
      {detail.revision !== undefined && (
        <div className="flex flex-wrap gap-3">
          <Button type="button" className="h-auto min-h-9 max-w-full py-2 whitespace-normal" disabled={saving} onClick={() => replace("block")}>{t("settings.guardRepairStrict")}</Button>
          <Button type="button" variant="outline" className="h-auto min-h-9 max-w-full py-2 whitespace-normal" disabled={saving} onClick={() => replace("redact_restore")}>{t("settings.guardRepairRedact")}</Button>
        </div>
      )}
    </div>
  )
}
