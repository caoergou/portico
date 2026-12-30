import * as React from "react"
import { ArrowRight, Boxes, ChevronDown, FileText, Image, KeyRound, Server, ShieldAlert, ShieldBan, ShieldCheck, ShieldOff, TriangleAlert, UserRound, Wrench, type LucideIcon } from "lucide-react"
import { Heading } from "@/components/heading"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { RadioOption } from "@/components/radio-option"
import { Time, useNow } from "@/components/time"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { useI18n } from "@/i18n"
import { groupName, groupTitle, personalGroups, RULE_SHAPE, ruleName, ruleTitle, validRules, type GuardrailRule, type PersonalRuleGroup } from "@/lib/guardrail-rules"
import { PortalError, portalJSON, usePortal } from "@/lib/portal"
import { cn } from "@/lib/utils"
import { GuardrailRepair } from "./guardrail-repair"
import { SaveBar, type PendingLine } from "./save-bar"

export const guardrailsPath = "/admin/api/guardrails"
export const guardrailsDryRunPath = "/admin/api/guardrails/dry-run"

export type GuardrailAction = "redact_restore" | "block" | "audit" | "off"

export type GuardrailPolicy = {
  action: GuardrailAction
  enable_secrets: boolean
  enable_pii?: boolean
  exempt_private_channel?: boolean
  off_kinds?: string[]
  custom_patterns?: string[]
  rules?: GuardrailRule[]
  revision?: number
}

export type GuardrailDryRunResult = {
  action?: GuardrailAction
  preview?: string
  redacted_text?: string
  redacted_count: number
  rule_categories?: string[]
  blocked?: boolean
}

const ACTIONS: readonly GuardrailAction[] = ["redact_restore", "block", "audit", "off"]

export const GUARDRAIL_BADGE_VARIANT: Record<GuardrailAction, "success" | "secondary" | "warning" | "destructive"> = {
  redact_restore: "success",
  block: "secondary",
  audit: "warning",
  off: "destructive",
}

export function validGuardrailPolicy(data?: GuardrailPolicy): data is GuardrailPolicy {
  return !!data && ACTIONS.includes(data.action) && typeof data.enable_secrets === "boolean" && validRules(data.rules) &&
    (data.revision === undefined || Number.isSafeInteger(data.revision))
}

export function dryRunPreviewText(data: GuardrailDryRunResult): string {
  return typeof data.preview === "string" ? data.preview : typeof data.redacted_text === "string" ? data.redacted_text : ""
}

export function validGuardrailDryRun(data?: GuardrailDryRunResult): data is GuardrailDryRunResult {
  return !!data &&
    (typeof data.preview === "string" || typeof data.redacted_text === "string") &&
    Number.isSafeInteger(data.redacted_count) &&
    data.redacted_count >= 0 &&
    (data.blocked === undefined || typeof data.blocked === "boolean") &&
    (data.rule_categories === undefined ||
      (Array.isArray(data.rule_categories) && data.rule_categories.every(c => typeof c === "string")))
}

export function GuardrailBadge({ action }: { action: GuardrailAction }) {
  const { t } = useI18n()
  return (
    <Badge variant={GUARDRAIL_BADGE_VARIANT[action]} data-guardrail-action={action}>
      {t(`settings.guardrailBadge.${action}`)}
    </Badge>
  )
}

const MODE_ICON = { redact_restore: ShieldCheck, block: ShieldBan, audit: ShieldAlert, off: ShieldOff }
const MODE_TONE: Record<GuardrailAction, [surface: string, ink: string]> = {
  redact_restore: ["bg-success-soft", "text-success"],
  block: ["bg-success-soft", "text-success"],
  audit: ["bg-warning-soft", "text-warning"],
  off: ["bg-destructive-soft", "text-destructive"],
}

type Counted = "settings.countKeys" | "settings.countPersonal" | "settings.rulesCustom"
const count = (t: ReturnType<typeof useI18n>["t"], key: Counted, n: number) => n === 1 ? t(`${key}_one`) : t(key, n)

// An old policy can be on without looking for anything.
const findsNothing = ({ action, rules }: GuardrailPolicy) => action !== "off" && !!rules && !rules.some((r) => r.checked)

// The state in effect, and what it does to one message.
function Protection({ policy, draft }: { policy: GuardrailPolicy; draft: boolean }) {
  const { t } = useI18n()
  const checked = policy.rules?.filter((r) => r.checked)
  const nothing = findsNothing(policy)
  const action = nothing ? "off" : policy.action
  const Icon = MODE_ICON[action]
  const [surface, ink] = MODE_TONE[action]
  // The example is a kind that this policy finds. The Tollarch key is never off.
  const finds = (category: string) => action === "off" || !checked || checked.some((r) => r.category === category)
  const [key, value] = finds("AI_KEY") ? ["AI_KEY", "sk-proj-a1B2c3D4…"] : ["TOLLARCH_KEY", "tla_a1B2c3D4…"]
  const secret = <mark className="rounded-sm bg-destructive-soft px-1 text-destructive">{value}</mark>
  // Names what is really checked, so personal data only when it is on.
  const some = (key: Counted, n = 0) => n ? [count(t, key, n)] : []
  const personalTotal = policy.rules?.filter((r) => r.personal).length ?? 0
  const personalChecked = checked?.filter((r) => r.personal).length ?? 0
  const personalFound = personalChecked === 0 ? []
    : personalChecked < personalTotal
      ? [t("settings.countPersonalOf", personalChecked, personalTotal)]
      : [count(t, "settings.countPersonal", personalChecked)]
  const found = [
    ...some("settings.countKeys", checked?.filter((r) => !r.personal && !custom(r)).length),
    ...personalFound,
    ...some("settings.rulesCustom", checked?.some(custom) ? policy.custom_patterns?.length ?? 1 : 0),
  ]
  const finding = found.length > 1 ? t("settings.countLast", found.slice(0, -1).join(t("guardrail.separator")), found.at(-1)!) : found.join("")
  const pane = "min-w-0 flex-1 rounded-lg bg-background p-3.5"
  return (
    <div data-testid="guardrail-state" data-action={action} className={cn("rounded-lg p-4 md:p-6", surface)}>
      <div className="flex items-start gap-3 md:gap-4">
        <Icon aria-hidden className={cn("size-8 shrink-0 md:size-10", ink)} />
        <div className="min-w-0">
          <p className="text-xs text-foreground">{t(draft ? "settings.guardLiveDraft" : "settings.guardLive")}</p>
          <Heading level={2} className={ink}>{t(nothing ? "settings.guardState.none" : `settings.guardState.${action}`)}</Heading>
          {(finding || action === "off") && <p className="mt-0.5 text-sm text-foreground">{t(`settings.guardSummary.${action}`, finding)}</p>}
        </div>
      </div>
      {finds(key) && <div className="mt-4 flex flex-col gap-2 md:mt-5 lg:flex-row lg:items-center lg:gap-3">
        <div className={pane}>
          <p className="text-xs text-muted-foreground">{t("settings.guardSent")}</p>
          <p className="mt-1.5 font-mono text-xs leading-5 break-words">{t("settings.guardExample")}{secret}</p>
        </div>
        <ArrowRight aria-hidden className={cn("mx-auto size-5 shrink-0 max-lg:rotate-90", ink)} />
        <div className={pane}>
          <p className="text-xs text-muted-foreground">{t("settings.guardReceived")}</p>
          <p className="mt-1.5 font-mono text-xs leading-5 break-words">
            {action === "block" ? t("settings.guardBlocked") : <>{t("settings.guardExample")}{action === "redact_restore"
              ? <mark className="rounded-sm bg-success-soft px-1 break-all text-success">{`<<TOLLARCH_SECRET_${key}_5f2c91d0>>`}</mark> : secret}</>}
          </p>
        </div>
      </div>}
    </div>
  )
}

/** What an administrator chose on the page and has not saved. */
export type GuardrailDraft = { action?: GuardrailAction; kinds: Record<string, boolean> }

/** Draft choices tagged with the policy revision they started from. */
export type GuardrailEdited = GuardrailDraft & { revision: number }

export function hasGuardrailEdits(edited?: GuardrailDraft): boolean {
  return !!edited && (edited.action !== undefined || Object.keys(edited.kinds).length > 0)
}

export function guardrailConflictState(
  data: GuardrailPolicy | undefined,
  edited: GuardrailEdited | undefined,
  conflict409: boolean,
): { conflict: boolean; revisionChanged: boolean } {
  const revisionChanged = !!data && hasGuardrailEdits(edited) && edited!.revision !== (data.revision ?? 0)
  return { conflict: conflict409 || revisionChanged, revisionChanged }
}

export function rebaseGuardrailDraft(
  data: GuardrailPolicy,
  edited: GuardrailEdited,
  t: ReturnType<typeof useI18n>["t"],
): GuardrailEdited | undefined {
  const next: GuardrailDraft = { action: edited.action, kinds: { ...edited.kinds } }
  if (guardrailChanges(data, next, t).count === 0) return undefined
  return { ...next, revision: data.revision ?? 0 }
}

export function guardrailHasUnsaved(
  data: GuardrailPolicy | undefined,
  edited: GuardrailEdited | undefined,
  t: ReturnType<typeof useI18n>["t"],
): boolean {
  if (!hasGuardrailEdits(edited)) return false
  if (!data) return true
  if (edited!.revision !== (data.revision ?? 0)) return true
  return guardrailChanges(data, edited!, t).count > 0
}

const custom = (r: GuardrailRule) => r.category === "CUSTOM"

/** The choice on the screen for each rule. */
const choose = (draft: GuardrailDraft) => (r: GuardrailRule) => draft.kinds[r.category] ?? r.selected

/** The part of the policy that the page changes, for saving and for the trial. */
export function guardrailChoice(rules: GuardrailRule[] | undefined, draft: GuardrailDraft) {
  if (!rules) return {}
  const chosen = choose(draft)
  const secrets = rules.some((r) => !r.personal && !custom(r) && chosen(r))
  const pii = rules.some((r) => r.personal && chosen(r))
  return {
    enable_secrets: secrets,
    enable_pii: pii,
    off_kinds: rules.filter((r) => r.can_turn_off && !chosen(r) && (r.personal ? pii : secrets)).map((r) => r.category),
  }
}

/** What saving would change, first of all what is no longer protected. */
export function guardrailPending(policy: GuardrailPolicy, draft: GuardrailDraft, t: ReturnType<typeof useI18n>["t"]): { count: number; lines: PendingLine[] } {
  const rules = policy.rules ?? []
  const chosen = choose(draft)
  const sep = t("guardrail.separator")
  const action = draft.action ?? policy.action
  const offNames: string[] = []
  const onNames: string[] = []
  let changedControls = 0
  for (const r of rules.filter((item) => !item.personal)) {
    if (r.selected && !chosen(r)) {
      offNames.push(ruleName(r.category, t))
      changedControls++
    } else if (!r.selected && chosen(r)) {
      onNames.push(ruleName(r.category, t))
      changedControls++
    }
  }
  for (const g of personalGroups(rules)) {
    const gOff = g.rules.filter((r) => r.selected && !chosen(r))
    const gOn = g.rules.filter((r) => !r.selected && chosen(r))
    if (!gOff.length && !gOn.length) continue
    changedControls++
    if (gOff.length === g.rules.length) offNames.push(groupName(g.id, t))
    else offNames.push(...gOff.map((r) => ruleName(r.category, t)))
    if (gOn.length === g.rules.length) onNames.push(groupName(g.id, t))
    else onNames.push(...gOn.map((r) => ruleName(r.category, t)))
  }
  const left = rules.filter(chosen)
  const mode = action !== policy.action
  const count = changedControls + (mode ? 1 : 0)
  const lines: PendingLine[] = []
  const say = (text: string, loss = false) => lines.push({ text, loss })
  if (action === "off") {
    // No kind is checked now, whatever is chosen for later.
    if (mode) say(t("settings.guardPending.none"), true)
    if (offNames.length) say(t("settings.guardPending.offLater", offNames.join(sep)), true)
    if (onNames.length) say(t("settings.guardPending.onLater", onNames.join(sep)))
    return { count, lines }
  }
  if (offNames.length) say(t("settings.guardPending.sent", offNames.join(sep)), true)
  if (offNames.length && !left.length) say(t("settings.guardPending.none"), true)
  else if (offNames.length && left.every((r) => !r.can_turn_off)) say(t("settings.guardPending.left", left.map((r) => ruleName(r.category, t)).join(sep)), true)
  if (onNames.length) say(t("settings.guardPending.on", onNames.join(sep)))
  // Recording is less than redacting or blocking, and more than nothing.
  if (mode && action === "audit") say(t("settings.guardPending.audit"), policy.action !== "off")
  else if (mode) say(t("settings.guardPending.mode", t(`settings.guardrailBadge.${action}`)))
  return { count, lines }
}

export function guardrailChanges(...args: Parameters<typeof guardrailPending>) {
  const { count, lines } = guardrailPending(...args)
  return { count, lines: lines.map((line) => line.text) }
}

// Marks where the time goes in a translated sentence.
const timeSlot = "\u0000"

function Kind({ rule, on, guardOff, now, onChange }: { rule: GuardrailRule; on: boolean; guardOff: boolean; now: number; onChange: (on: boolean) => void }) {
  const { t } = useI18n()
  const id = React.useId()
  const shape = RULE_SHAPE[rule.category]
  const changed = on !== rule.selected
  // What happens to this kind: now, after saving, or once the guardrail is on.
  const note = guardOff ? (on ? changed && "settings.kind.onWhenOn" : "settings.kind.offWhenOn")
    : on ? changed && "settings.kind.onLater" : changed && "settings.kind.offLater"
  return (
    <div className="flex min-h-12 items-start justify-between gap-4 border-t py-2.5" data-kind={rule.category}>
      <div className="min-w-0 flex-1">
        <div className="grid items-start gap-x-4 gap-y-1 lg:grid-cols-2">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <label htmlFor={id} id={`${id}-name`} className="text-sm font-semibold">{ruleTitle(rule.category, t)}</label>
            {changed && <Badge variant="warning">{t("settings.kind.unsaved")}</Badge>}
          </div>
          {shape && <p id={`${id}-shape`} className="flex flex-wrap gap-1.5 text-xs text-muted-foreground">{shape.split("  ").map((part) => <code key={part} className="rounded-sm bg-muted px-1.5 py-0.5 font-mono break-all">{part}</code>)}</p>}
        </div>
        <div id={`${id}-info`} className="text-xs text-muted-foreground">
          {!rule.can_turn_off && on && <p className="mt-1">{t("settings.kindRequired")}</p>}
          {note && <p className="mt-1">{t(note)}</p>}
          {!on && !rule.selected && rule.turned_off_by && rule.turned_off_at && <p className="mt-0.5">
            {t("settings.kindTurnedOff", rule.turned_off_by, timeSlot).split(timeSlot).map((part, i) => <React.Fragment key={i}>
              {i > 0 && <Time form="relative" value={rule.turned_off_at!} now={now} />}{part}
            </React.Fragment>)}
          </p>}
        </div>
      </div>
      <Switch id={id} className="mt-0.5" checked={on} disabled={!rule.can_turn_off && rule.selected} onCheckedChange={onChange}
        aria-labelledby={`${id}-name`} aria-describedby={shape ? `${id}-shape ${id}-info` : `${id}-info`} />
    </div>
  )
}

/** 合并规则草稿改动，值为 undefined 时移除对应键以恢复已保存状态。 */
export function applyGuardrailKindsPatch(
  kinds: Record<string, boolean>,
  patch: Record<string, boolean | undefined>,
): Record<string, boolean> {
  const next = { ...kinds }
  for (const [k, v] of Object.entries(patch)) {
    if (v === undefined) delete next[k]
    else next[k] = v
  }
  return next
}

/** 个人信息分组开关的下一次草稿改动：已保存为部分开启时按“部分开启 → 全开 → 全关 → 部分开启”循环。 */
export function nextPersonalGroupPatch(
  group: PersonalRuleGroup,
  chosen: (r: GuardrailRule) => boolean,
  on: boolean,
): Record<string, boolean | undefined> {
  const savedPartial = group.rules.some((r) => r.selected) && !group.rules.every((r) => r.selected)
  const anyOn = group.rules.some(chosen)
  if (savedPartial && !anyOn && on) {
    return Object.fromEntries(group.rules.map((r) => [r.category, undefined]))
  }
  return Object.fromEntries(group.rules.filter((r) => r.can_turn_off || on).map((r) => [r.category, on]))
}

function PersonalGroup({ group, chosen, guardOff, now, onChange }: {
  group: PersonalRuleGroup
  chosen: (r: GuardrailRule) => boolean
  guardOff: boolean
  now: number
  onChange: (patch: Record<string, boolean | undefined>) => void
}) {
  const { t } = useI18n()
  const id = React.useId()
  const multi = group.rules.length > 1
  const allOn = group.rules.every(chosen)
  const anyOn = group.rules.some(chosen)
  const partial = anyOn && !allOn
  const savedPartial = group.rules.some((r) => r.selected) && !group.rules.every((r) => r.selected)
  const changed = group.rules.some((r) => chosen(r) !== r.selected)
  const sep = t("guardrail.separator")
  const onRules = group.rules.filter(chosen)
  const offRules = group.rules.filter((r) => !chosen(r))
  // 示例芯片顺序与说明中列出的格式顺序保持一致；未检查的格式芯片置淡，并由文字说明承载语义。
  const orderedRules = [...onRules, ...offRules]
  const seenChip = new Set<string>()
  const chips: { text: string; active: boolean }[] = []
  for (const r of orderedRules) {
    for (const part of RULE_SHAPE[r.category]?.split("  ") ?? []) {
      if (seenChip.has(part)) continue
      seenChip.add(part)
      chips.push({ text: part, active: chosen(r) })
    }
  }
  const onNames = onRules.map((r) => ruleName(r.category, t)).join(sep)
  const offNames = offRules.map((r) => ruleName(r.category, t)).join(sep)
  const savedOnNames = group.rules.filter((r) => r.selected).map((r) => ruleName(r.category, t)).join(sep)
  // 多格式分组的说明只把正在生效的检查（r.checked）写成现在时：保存后才会不同的，写保存后的情况；
  // 草稿里护栏为关闭时，写护栏开启后的情况。处理方式的改动没保存时也按这条规则，不与顶部“保存之前仍然生效”矛盾。
  // 单格式分组（邮箱）不重复说明。
  const pending = !guardOff && group.rules.some((r) => chosen(r) !== r.checked)
  const caption = !multi ? ""
    : guardOff ? (partial ? t("settings.kind.groupPartialWhenOn", onNames, offNames)
      : allOn ? t("settings.kind.groupChecksWhenOn", onNames) : t("settings.kind.groupDoesNotCheckWhenOn", offNames))
      : pending ? (partial ? t("settings.kind.groupPartialLater", onNames, offNames) : allOn ? t("settings.kind.groupChecksLater", onNames) : "")
        : partial ? t("settings.kind.groupPartial", onNames, offNames)
          : allOn ? t("settings.kind.groupChecks", onNames) : t("settings.kind.groupDoesNotCheck", offNames)
  const noteText = multi ? (pending && !anyOn ? t("settings.kind.groupOffLater", offNames) : "")
    : guardOff ? (!allOn ? t("settings.kind.offWhenOn") : changed ? t("settings.kind.onWhenOn") : "")
      : !changed ? ""
        : allOn ? t("settings.kind.onLater") : t("settings.kind.offLater")
  const nextClickHint = partial ? t("settings.kind.partialNext")
    : (savedPartial && !anyOn ? t("settings.kind.partialBack", savedOnNames) : "")
  // 仅当组内全部格式均由同一人同一时间关闭时才归因给整组，其余情况逐格式展示关闭人，不归因升级规则默认关闭项。
  const offAttributed = group.rules.filter((r) => !chosen(r) && !r.selected && r.turned_off_by && r.turned_off_at)
  const sameGroupActor = !anyOn && offAttributed.length === group.rules.length
    && offAttributed.every((r) => r.turned_off_by === offAttributed[0].turned_off_by && r.turned_off_at === offAttributed[0].turned_off_at)
  const disabled = group.rules.every((r) => !r.can_turn_off && r.selected)
  return (
    <div className="flex min-h-12 items-start justify-between gap-4 border-t py-2.5" data-kind={group.id} data-partial={partial ? "true" : undefined}>
      <div className="min-w-0 flex-1">
        <div className="grid items-start gap-x-4 gap-y-1 lg:grid-cols-2">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <label htmlFor={id} id={`${id}-name`} className="text-sm font-semibold">{groupTitle(group.id, t)}</label>
            {partial && <Badge variant="secondary">{t("settings.kind.partial")}</Badge>}
            {changed && <Badge variant="warning">{t("settings.kind.unsaved")}</Badge>}
          </div>
          {chips.length > 0 && <p id={`${id}-shape`} className="flex flex-wrap gap-1.5 text-xs text-muted-foreground">{chips.map((chip) => (
            <code
              key={chip.text}
              data-dimmed={chip.active ? undefined : "true"}
              className={cn(
                "rounded-sm px-1.5 py-0.5 font-mono break-all",
                chip.active ? "bg-muted text-foreground" : "border border-border bg-background text-muted-foreground",
              )}
            >{chip.text}</code>
          ))}</p>}
        </div>
        <div id={`${id}-info`} className="text-xs text-muted-foreground">
          {caption && <p className="mt-1">{caption}</p>}
          {noteText && <p className="mt-0.5">{noteText}</p>}
          {nextClickHint && <p className="mt-0.5">{nextClickHint}</p>}
          {sameGroupActor ? <p className="mt-0.5">
            {t("settings.kindTurnedOff", offAttributed[0].turned_off_by!, timeSlot).split(timeSlot).map((part, i) => <React.Fragment key={i}>
              {i > 0 && <Time form="relative" value={offAttributed[0].turned_off_at!} now={now} />}{part}
            </React.Fragment>)}
          </p> : offAttributed.map((r) => <p key={r.category} className="mt-0.5">
            {t("settings.kindFormatTurnedOff", ruleTitle(r.category, t), r.turned_off_by!, timeSlot).split(timeSlot).map((part, i) => <React.Fragment key={i}>
              {i > 0 && <Time form="relative" value={r.turned_off_at!} now={now} />}{part}
            </React.Fragment>)}
          </p>)}
        </div>
      </div>
      {/* 部分开启时开关使用居中第三视觉态且 aria-checked 保持 false；已保存为部分开启时按“部分开启 → 全开 → 全关 → 部分开启”循环。 */}
      <Switch id={id} className="mt-0.5" checked={allOn} partial={partial} disabled={disabled}
        onCheckedChange={(on) => onChange(nextPersonalGroupPatch(group, chosen, on))}
        aria-labelledby={`${id}-name`} aria-describedby={chips.length ? `${id}-shape ${id}-info` : `${id}-info`} />
    </div>
  )
}

// The list shows the choice on the screen, and says so while it is not in force.
function Rules({ policy, rules, draft, onChange }: { policy: GuardrailPolicy; rules: GuardrailRule[]; draft: GuardrailDraft; onChange: (patch: Record<string, boolean | undefined>) => void }) {
  const { t } = useI18n()
  const now = useNow()
  const off = (draft.action ?? policy.action) === "off"
  const checked = choose(draft)
  const later = (draft.action ?? policy.action) !== policy.action || rules.some((r) => checked(r) !== r.selected)
  const keys = rules.filter((r) => !r.personal && !custom(r))
  const groups = personalGroups(rules)
  const sep = t("guardrail.separator")
  const openKeys = keys.filter((r) => !checked(r)).map((r) => ruleName(r.category, t)).join(sep)
  const openPersonal = groups.flatMap((g) => {
    const offRules = g.rules.filter((r) => !checked(r))
    if (!offRules.length) return []
    return offRules.length === g.rules.length ? [groupName(g.id, t)] : offRules.map((r) => ruleName(r.category, t))
  }).join(sep)
  const missed: [LucideIcon, string][] = [
    ...(off ? [[ShieldOff, t("settings.notChecked.all")] as [LucideIcon, string]] : []),
    ...(openKeys && !off ? [[KeyRound, openKeys] as [LucideIcon, string]] : []),
    [KeyRound, t("settings.notChecked.secrets")],
    [FileText, t("settings.notChecked.content")],
    ...(openPersonal && !off ? [[UserRound, t("settings.notChecked.personal", openPersonal)] as [LucideIcon, string]] : []),
    [UserRound, t("settings.notChecked.otherPersonal")],
    [Image, t("settings.notChecked.media")],
    [Wrench, t("settings.notChecked.fields")],
    [Boxes, t("settings.notChecked.requests")],
    ...(policy.exempt_private_channel ? [[Server, t("settings.notChecked.internal")] as [LucideIcon, string]] : []),
  ]
  return (
    <div className="grid items-start gap-4 lg:grid-cols-5" data-testid="guardrail-rules">
      <div className="rounded-lg border p-4 md:p-5 lg:col-span-3">
        <Heading level={2} className="flex items-center gap-2">
          {off || !keys.some(checked) ? <ShieldOff aria-hidden className="size-5 text-muted-foreground" /> : <ShieldCheck aria-hidden className="size-5 text-success" />}
          {t(off ? "settings.rulesTitleOff" : later ? "settings.rulesTitleLater" : "settings.rulesTitle", keys.filter(checked).length, keys.length)}
        </Heading>
        <p className="mt-1 text-sm text-muted-foreground">{t("settings.rulesHint")}</p>
        <div className="mt-3">{keys.map((r) => <Kind key={r.category} rule={r} on={checked(r)} guardOff={off} now={now} onChange={(on) => onChange({ [r.category]: on })} />)}</div>
        {rules.some(custom) && <p className="border-t py-2.5 text-sm font-semibold">{count(t, "settings.rulesCustom", policy.custom_patterns?.length ?? 0)}</p>}
        {groups.length > 0 && <>
          <Heading level={3} className="mt-4">{t("settings.rulesPersonal")}</Heading>
          <div className="mt-3">{groups.map((g) => <PersonalGroup key={g.id} group={g} chosen={checked} guardOff={off} now={now} onChange={onChange} />)}</div>
        </>}
      </div>
      <div className="rounded-lg bg-warning-soft p-4 md:p-5 lg:col-span-2" data-testid="guardrail-not-checked">
        <Heading level={2} className="flex items-center gap-2 text-warning"><TriangleAlert aria-hidden className="size-5" />{t(later ? "settings.notCheckedTitleLater" : "settings.notCheckedTitle")}</Heading>
        <p className="mt-1 text-sm text-foreground">{t(later ? "settings.notCheckedHintLater" : "settings.notCheckedHint")}</p>
        <ul className="mt-4 space-y-3.5 text-sm text-foreground">
          {missed.map(([Icon, text]) => <li key={text} className="flex gap-2.5"><Icon aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" /><span className="min-w-0 first-letter:uppercase">{text}</span></li>)}
        </ul>
      </div>
    </div>
  )
}

/** Tracks an unresolved HTTP 409 conflict returned when saving guardrails. */
export type GuardrailConflict = { requestId?: string }

/** Authoritative policy shown on screen without flashing back to an older read on 409. */
export function resolveGuardrailData(
  liveData: GuardrailPolicy | undefined,
  liveError: unknown,
  written: GuardrailPolicy | undefined,
  staleAfter?: { baseline: GuardrailPolicy | undefined },
): GuardrailPolicy | undefined {
  if (liveError) return undefined
  const rev = (p?: GuardrailPolicy) => p?.revision ?? 0
  if (!written) return liveData
  if (rev(written) <= rev(liveData)) return liveData
  if (staleAfter && liveData !== staleAfter.baseline) return liveData
  return written
}

export type GuardrailsSectionProps = {
  policyState?: ReturnType<typeof usePortal<GuardrailPolicy>>
  defaultOpen?: boolean
  collapsible?: boolean
  edited?: GuardrailEdited
  onEditedChange?: (next: GuardrailEdited | undefined) => void
  conflict?: GuardrailConflict | null
  onConflictChange?: (next: GuardrailConflict | undefined) => void
}

export function GuardrailsSection({
  policyState,
  defaultOpen = true,
  collapsible = true,
  edited: editedProp,
  onEditedChange,
  conflict: conflictProp,
  onConflictChange,
}: GuardrailsSectionProps) {
  const { t } = useI18n()
  const [open, setOpen] = React.useState(defaultOpen)
  const isOpen = collapsible ? open : true
  const internalPolicy = usePortal<GuardrailPolicy>(policyState ? null : guardrailsPath, 0, validGuardrailPolicy)
  const policy = policyState ?? internalPolicy
  const [written, setWritten] = React.useState<{ policy: GuardrailPolicy; staleAfter?: { baseline: GuardrailPolicy | undefined } }>()
  const revision = (p?: GuardrailPolicy) => p?.revision ?? 0
  // The answer to a save is shown until a read is at least as new. On 409 keep
  // showing it until the post-409 reload delivers a fresh read (no flash back).
  const data = resolveGuardrailData(policy.data, policy.error, written?.policy, written?.staleAfter)
  const [internalEdited, setInternalEdited] = React.useState<GuardrailEdited>()
  const edited = editedProp !== undefined || onEditedChange !== undefined ? editedProp : internalEdited
  const setEdited = onEditedChange ?? setInternalEdited
  // Preserve unsaved choices when the live policy moves to a newer revision.
  const draft: GuardrailDraft = edited ?? { kinds: {} }
  const [internalConflict, setInternalConflict] = React.useState<GuardrailConflict>()
  const conflict409 = conflictProp !== undefined || onConflictChange !== undefined ? (conflictProp ?? undefined) : internalConflict
  const setConflict409 = onConflictChange ?? setInternalConflict
  const { conflict, revisionChanged } = guardrailConflictState(data, edited, !!conflict409)
  const [saving, setSaving] = React.useState(false)
  const [savedMsg, setSavedMsg] = React.useState(false)
  const [writeErr, setWriteErr] = React.useState<Error>()
  const [dryRunErr, setDryRunErr] = React.useState<Error>()
  const [sample, setSample] = React.useState("")
  const [testing, setTesting] = React.useState(false)
  const [preview, setPreview] = React.useState<GuardrailDryRunResult>()

  const active = draft.action ?? data?.action ?? "redact_restore"
  const changes = data ? guardrailPending(data, draft, t) : undefined
  const modeName = React.useId()
  const showSaveBar = conflict || !!changes?.count
  const conflictRequestId = conflict409?.requestId
    ?? (writeErr instanceof PortalError && writeErr.status === 409 ? writeErr.requestId : "")

  function edit(next: GuardrailDraft) {
    // Keep the original base revision while a conflict is unresolved.
    const baseRev = edited && hasGuardrailEdits(edited) ? edited.revision : revision(data)
    if (!conflict && data && guardrailChanges(data, next, t).count === 0) {
      setEdited(undefined)
    } else {
      setEdited({ ...next, revision: baseRev })
    }
    setSavedMsg(false)
    setPreview(undefined)
    setDryRunErr(undefined)
  }

  function discardDraft() {
    setEdited(undefined)
    setConflict409(undefined)
    setWriteErr(undefined)
    setSavedMsg(false)
    setPreview(undefined)
    setDryRunErr(undefined)
  }

  function keepChanges() {
    if (!data || !edited || !revisionChanged) return
    setConflict409(undefined)
    setWriteErr(undefined)
    setPreview(undefined)
    setDryRunErr(undefined)
    setEdited(rebaseGuardrailDraft(data, edited, t))
  }

  const damagedError = policy.error instanceof PortalError && policy.error.status === 503 && policy.error.code === "guardrail_policy_unusable"
    ? policy.error
    : undefined

  async function repairDamagedPolicy(action: "block" | "redact_restore") {
    const rev = damagedError?.detail?.revision
    if (rev === undefined) return
    setSaving(true)
    setSavedMsg(false)
    setWriteErr(undefined)
    try {
      setWritten({ policy: await portalJSON<GuardrailPolicy>(guardrailsPath, {
        method: "PUT",
        body: {
          action,
          enable_secrets: true,
          enable_pii: true,
          off_kinds: [],
          exempt_private_channel: false,
          replace_damaged: true, // keeps the custom patterns that still work
          revision: rev,
        },
        validate: validGuardrailPolicy,
      }) })
      setEdited(undefined)
      setConflict409(undefined)
      setSavedMsg(true)
      policy.reload()
    } catch (err) {
      setWriteErr(err instanceof Error ? err : new Error(String(err)))
    } finally {
      setSaving(false)
    }
  }

  async function savePolicy() {
    if (!data || conflict) return
    setSaving(true)
    setSavedMsg(false)
    setWriteErr(undefined)
    try {
      setWritten({ policy: await portalJSON<GuardrailPolicy>(guardrailsPath, {
        method: "PUT",
        body: {
          action: active,
          ...guardrailChoice(data.rules, draft),
          exempt_private_channel: data.exempt_private_channel ?? false,
          revision: data.revision,
        },
        validate: validGuardrailPolicy,
      }) })
      setEdited(undefined)
      setConflict409(undefined)
      setSavedMsg(true)
      policy.reload()
    } catch (err) {
      if (err instanceof PortalError && err.status === 409) {
        setConflict409({ requestId: err.requestId || undefined })
        setWritten((prev) => prev ? { policy: prev.policy, staleAfter: prev.staleAfter ?? { baseline: policy.data } } : undefined)
        policy.reload()
      }
      setWriteErr(err instanceof Error ? err : new Error(String(err)))
    } finally {
      setSaving(false)
    }
  }

  async function runDryRun() {
    if (!sample.trim()) return
    setTesting(true)
    setDryRunErr(undefined)
    const previewAction: GuardrailAction = active === "off" ? "redact_restore" : active
    try {
      const res = await portalJSON<GuardrailDryRunResult>(guardrailsDryRunPath, {
        method: "POST",
        body: {
          text: sample,
          policy: {
            action: previewAction,
            ...guardrailChoice(data?.rules, draft),
          },
        },
        validate: validGuardrailDryRun,
      })
      setPreview(res)
    } catch (err) {
      setDryRunErr(err instanceof Error ? err : new Error(String(err)))
    } finally {
      setTesting(false)
    }
  }

  return (
    <section>
      {collapsible ? (
        <button
          type="button"
          data-testid="guardrails-toggle"
          aria-expanded={open}
          onClick={() => { setOpen(!open); setSavedMsg(false) }}
          className="flex min-h-11 w-full cursor-pointer items-center justify-between gap-3 rounded-lg py-2 text-start hover:bg-muted"
        >
          <div className="min-w-0">
            <div className="flex flex-wrap items-center gap-2">
              <Heading level={2}>{t("settings.guardrails")}</Heading>
              {data && <GuardrailBadge action={data.action} />}
            </div>
            <p className="mt-0.5 text-sm text-muted-foreground">{t("settings.guardrailsHint")}</p>
          </div>
          <ChevronDown className={cn("size-4 shrink-0 transition-transform duration-150", open && "rotate-180")} />
        </button>
      ) : (
        !data && <Heading level={2} className="py-1">{t("settings.guardrails")}</Heading>
      )}
      {isOpen && (
        <div className={cn("space-y-6", collapsible && "mt-4")}>
          {policy.loading && !data && <PortalLoading />}
          {policy.error && <PortalErrorView error={policy.error} retry={policy.reload}
            message={damagedError
              ? t("settings.guardDamaged")
              : policy.error instanceof PortalError && policy.error.status === 503 ? t("settings.guardUnknown") : undefined} />}
          {damagedError && (
            <GuardrailRepair detail={damagedError.detail ?? {}} saving={saving} error={writeErr} replace={repairDamagedPolicy}
              retry={() => { setWriteErr(undefined); policy.reload() }} />
          )}
          {data && (
            <>
              <Protection policy={data} draft={showSaveBar} />
              <div className="grid gap-3 md:grid-cols-2 lg:grid-cols-4" role="radiogroup" aria-label={t("settings.guardrails")}>
                {ACTIONS.map(mode => (
                  <RadioOption key={mode} name={modeName} value={mode} chosen={active} choose={action => edit({ ...draft, action })}
                    title={<span className="flex flex-wrap items-center gap-x-2 gap-y-1">
                      {t(`settings.guardrail.${mode}`)}
                      {/* Only while the choice differs from the mode in effect. A mode that finds nothing protects nobody. */}
                      {active !== data.action && mode === data.action && !findsNothing(data) && <Badge variant="outline">{t("settings.guardLive")}</Badge>}
                      {active !== data.action && mode === active && <Badge variant="warning">{t("settings.kind.unsaved")}</Badge>}
                    </span>}
                    note={t(`settings.guardrailDesc.${mode}`)} />
                ))}
              </div>
              {data.rules && <Rules policy={data} rules={data.rules} draft={draft}
                onChange={(patch) => edit({ ...draft, kinds: applyGuardrailKindsPatch(draft.kinds, patch) })} />}
              {conflict && (
                <div role="alert" className="space-y-2 rounded-lg bg-warning-soft p-3 text-sm" data-testid="guardrail-conflict">
                  <p>{t("settings.guardConflict")}</p>
                  <p className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                    <span>{t("settings.guardConflictLatest")}</span>
                    <GuardrailBadge action={data.action} />
                  </p>
                  {conflictRequestId && <p className="font-mono text-xs wrap-anywhere text-muted-foreground">{t("shell.request_id", conflictRequestId)}</p>}
                  {conflict409 && !revisionChanged && (
                    <Button type="button" variant="outline" disabled={saving || policy.loading} onClick={policy.reload}>
                      {t("settings.guardConflictReload")}
                    </Button>
                  )}
                </div>
              )}
              {writeErr && !(conflict && writeErr instanceof PortalError && writeErr.status === 409) && (
                <PortalErrorView error={writeErr} retry={() => { setWriteErr(undefined); policy.reload() }} />
              )}
              <SaveBar testId="guardrail-save" count={changes?.count ?? 0} lines={changes?.lines ?? []} open={showSaveBar} busy={saving}
                disabled={conflict || !changes?.count} label={t("settings.saveGuardrails")} saved={savedMsg ? t("settings.guardrailsSaved") : undefined}
                onSave={savePolicy} onDiscard={discardDraft}>
                {conflict && (
                  <Button type="button" variant="outline" disabled={saving || !revisionChanged || !edited} onClick={keepChanges}>
                    {t("settings.guardKeepChanges")}
                  </Button>
                )}
              </SaveBar>
              <div className="max-w-180 space-y-3">
                <Heading level={2}>{t("settings.sandboxTitle")}</Heading>
                <p className="text-xs text-muted-foreground">{t(active === "off" ? "settings.sandboxOff" : "settings.sandboxHint")}</p>
                <div className="flex flex-col gap-2 md:flex-row md:items-start">
                  <Textarea
                    rows={3}
                    value={sample}
                    aria-label={t("settings.sandboxInput")}
                    placeholder={t("settings.sandboxPlaceholder")}
                    onChange={e => setSample(e.target.value)}
                  />
                  <Button type="button" variant="outline" className="shrink-0" disabled={testing || !sample.trim()} onClick={runDryRun}>
                    {t("settings.sandboxRun")}
                  </Button>
                </div>
                {dryRunErr && <PortalErrorView error={dryRunErr} retry={runDryRun} />}
                {preview && (
                  <div className="space-y-1 rounded-lg border p-3 text-xs" data-testid="guardrails-preview">
                    <p className="font-medium">
                      {t("settings.sandboxMatches", preview.redacted_count)}
                      {preview.rule_categories?.length ? ` · ${preview.rule_categories.map(c => ruleName(c, t)).join(t("guardrail.separator"))}` : ""}
                    </p>
                    {preview.blocked ? (
                      <p className="text-destructive">{t("settings.sandboxBlocked")}</p>
                    ) : (
                      <code className="block whitespace-pre-wrap break-all text-muted-foreground">{dryRunPreviewText(preview)}</code>
                    )}
                  </div>
                )}
              </div>
            </>
          )}
        </div>
      )}
    </section>
  )
}
