import * as React from "react"
import { ArrowUpRightIcon, DownloadIcon } from "lucide-react"

import { DraftReview, lockOf, useLockFocus } from "../models/draft-review"
import { planAt, planLink } from "./subscription-onboarding"
import { LatestAccount } from "./latest-account"
import { Heading } from "@/components/heading"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { useHeldDraft, useKept } from "@/lib/drafts"
import { demoMessage, originMismatch, usePortal } from "@/lib/portal"
import { cn } from "@/lib/utils"
import { groupLabel, isCredentialErrorState } from "../overview/overview-data"
import {
  accountRates, addressConflict, credentialAllowed, defaultBillingModeForEndpoint, defaultPresetPattern, endpoint, expandEndpoint,
  iamAddress, knownCredential, matchingPreset, matchingPresetRegion, parseBillingPolicy, parsePaste, protocolAddress,
  rateFields, rateInDisplay, rates, regionChoiceValue, sameTerms, serviceAccountAddress, shouldInterceptSmartPaste, priceRequest, validKey, OfficialPricingError, type Draft,
} from "./account"
import { AccountSaveError, BlockedAddress, RateLimited, directoryPost, publish, save, sync, testExplicit, validCard } from "./actions"
import { CatalogPicker } from "./catalog"
import type { Account, BillingMode, Directory, Entitlements, Model, Preset, Rate } from "./contract"
import { presetDisplayName } from "./mainstream"
import { AccountOptions, BaseAddress, EndpointFields, ProviderPicker, SettlementField, type InvalidVendorField } from "./options"
import { Results, SaveFailure, useInviteAvailable, type Report } from "./results"
import { SelectionBar } from "./selection-bar"
import { CONTROL_SCROLL_CLASS, useStickySpace } from "./sticky-space"
import { useVendorWrite } from "./use-vendor-write"

type Props = {
  missing?: boolean
  fullPage?: boolean; directory: Directory; accounts: Account[]; account?: Account; groupNames?: Map<string, string>
  completed: (reports: Report[]) => void; cancel: () => void; changed: () => void; close: () => void
}
type Live = { model_cards: Model[]; truncated: boolean }
type FeedbackKey =
  | "resetOrigin" | "reject" | "pasted" | "invalid" | "imported" | "ambiguous"
  | "refreshKey" | "vertexOnly" | "replacement" | "selectAtLeastOne"
  | "invalidAddress" | "missingKey" | "invalidKey" | "invalidSlug" | "invalidRates" | "suggestionConflict"
  | "invalidCostFactor" | OfficialPricingError["key"] | "officialWait" | "trimmedSuffix" | "priceCurrencyChanged"

const validEntitlements = (e: Entitlements) => Array.isArray(e.groups) && Array.isArray(e.default_groups)

// Only for model and price drafts. An unfinished path may fail endpoint()
// while its origin is still known. Credentials and requests require endpoint().
function draftOrigin(value: string) {
  try {
    const url = new URL(value)
    if (/^https?:$/.test(url.protocol) && !url.username && !url.password) return url.origin
  } catch { /* The origin is incomplete. */ }
}

function nextName(preset: Preset | undefined, accounts: Account[], locale?: string) {
  if (!preset) return ""
  const label = presetDisplayName(preset, locale)
  const count = accounts.filter(a => a.provider === preset.id).length
  return count ? label + " · " + (count + 1) : label
}

class InvalidField extends Error {
  readonly field: InvalidVendorField
  readonly text: FeedbackKey
  constructor(field: InvalidVendorField, text: FeedbackKey) { super(text); this.field = field; this.text = text }
}

const isSearch = (field: HTMLElement) => field.getAttribute("type") === "search" || field.getAttribute("role") === "combobox"

export function AccountEditor(props: Props) {
  const { t } = useI18n()
  const entitlements = usePortal<Entitlements>("/admin/api/entitlements", 0, validEntitlements)
  const page = useHeldDraft()
  const groups = useKept(entitlements.data, true)
  const failure = entitlements.error ? { error: entitlements.error, retry: entitlements.reload } : page
  return <>
    {props.missing && <p role="alert" className="px-4 text-destructive md:px-6">{t("vendors.removed")}</p>}
    {failure.error && <div className={props.fullPage ? undefined : "px-4 md:px-6"}><PortalErrorView error={failure.error} retry={failure.retry} /></div>}
    {groups ? <Editor {...props} entitlements={groups} unread={!!props.missing || !!failure.error || !entitlements.data} />
      : !failure.error && <div className="flex min-h-0 flex-1 flex-col p-6"><PortalLoading /></div>}
  </>
}

function Editor({ missing, fullPage, account: current, accounts, directory, groupNames, completed, cancel, changed, close, entitlements, unread: readFailed }: Props & { entitlements: Entitlements; unread: boolean }) {
  const { t, locale } = useI18n()
  // Keep the revision and original values together through every retry.
  const [account, setAccount] = React.useState(current)
  const [restoreDestination, setRestoreDestination] = React.useState(false)
  const [refused, setRefused] = React.useState<Draft>()
  const [options, setOptions] = React.useState<Account>()
  const held = useHeldDraft(false)
  const lock = refused && lockOf(readFailed, current?.revision !== account?.revision, true)
  const { form: editor, message } = useLockFocus<HTMLFormElement>(lock)
  const footerRef = React.useRef<HTMLElement>(null)
  useStickySpace(!!fullPage, editor, footerRef)
  const unread = readFailed || !!lock
  const { presets } = directory
  const [pid, setPid] = React.useState(() => account ? account.provider ?? "" : presets.find(p => !accounts.some(a => a.provider === p.id))?.id ?? "")
  const preset = presets.find(p => p.id === pid)
  const rules = preset?.form
  const savedForm = presets.find(p => p.id === account?.provider)?.form
  const [pattern, setPattern] = React.useState(() => defaultPresetPattern(preset))
  const [workspace, setWorkspace] = React.useState("")
  const [project, setProject] = React.useState("")
  const [base, setBase] = React.useState(account?.base_url ?? pattern)
  const [name, setName] = React.useState(account?.name ?? nextName(preset, accounts, locale))
  const [proxy, setProxy] = React.useState(account?.proxy ?? "system")
  const [env, setEnv] = React.useState(account?.credential_env ?? "")
  const [protocol, setProtocol] = React.useState("openai-chat")

  const defaultGroups = React.useMemo(
    () => (account ? account.default_groups ?? [] : entitlements.default_groups),
    [account, entitlements.default_groups],
  )
  const adminLabel = t("overview.flow.admin_group")
  const groupLabels = React.useMemo(() => new Map(entitlements.groups.map(g => {
    const label = groupNames?.get(g.name) || (g as { label?: string }).label || groupLabel(g.name, adminLabel)
    return [g.name, label] as const
  })), [entitlements.groups, groupNames, adminLabel])
  const groupChoiceList = React.useMemo(() => {
    const choices = new Set(entitlements.groups.filter(g => !g.admin && g.name !== "selfhost").map(g => g.name))
    defaultGroups.forEach(groupName => { choices.add(groupName) })
    return [...choices]
  }, [entitlements.groups, defaultGroups])

  const [chosen, setChosen] = React.useState<string[]>()
  const [narrowest, setNarrowestGroups] = React.useState<string[]>()
  const groups = groupChoiceList.filter(g => (chosen ?? defaultGroups).includes(g))
  const [billingMode, setBillingModeState] = React.useState<BillingMode>(() =>
    defaultBillingModeForEndpoint(presets, pid, base, account),
  )
  const [billingTouched, setBillingTouched] = React.useState(false)
  const [prices, setPrices] = React.useState(new Map<string, Rate>())
  // Keep reviewed prices with their draft, including a draft restored by Undo.
  const reviewedPrices = React.useRef(new WeakSet<Rate>())
  const billing = React.useMemo(() => ({ ...account, billing_mode: billingMode }), [account, billingMode])
  const [baseModels, setBaseModels] = React.useState(new Map<string, string>())
  const [selected, setSelected] = React.useState<string[]>([])
  const [names, setNames] = React.useState<ReadonlyMap<string, string>>()
  const [live, setLive] = React.useState<Live>()
  const [hasDefaultPrice, setHasDefaultPrice] = React.useState(false)
  const [feedback, setFeedback] = React.useState<FeedbackKey>()
  const [invalidField, setInvalidField] = React.useState<InvalidVendorField>()
  const [error, setError] = React.useState<unknown>()
  const [uploading, setUploading] = React.useState(false)
  const [reading, setReading] = React.useState(false)
  const [busy, setBusy] = React.useState(false)
  const [interrupted, setInterrupted] = React.useState<Report[]>()
  const invite = useInviteAvailable(directory, !!interrupted)
  const begin = useVendorWrite("/admin/api/entitlements")
  const [confirm, setConfirm] = React.useState(false)
  const [impact, setImpact] = React.useState({ routes: false, id: false })
  const confirmPanelRef = React.useRef<HTMLDivElement>(null)
  const submitButtonRef = React.useRef<HTMLButtonElement>(null)
  const backToSubmit = React.useRef(false)
  React.useEffect(() => {
    if (confirm) confirmPanelRef.current?.focus()
    else if (backToSubmit.current) submitButtonRef.current?.focus()
    backToSubmit.current = false
  }, [confirm])
  const [count, setCount] = React.useState(1)
  const [reseal, setReseal] = React.useState(false)
  const [moreOpen, setMoreOpen] = React.useState(false)
  // Undo restores what a paste changes, without the password. A paste never
  // changes the groups: restoring them could give back access removed since.
  const [undo, setUndo] = React.useState<{
    pid: string; name: string; pattern: string; workspace: string; project: string
    base: string; env: string; protocol: string; selected: string[]
    prices: Map<string, Rate>; baseModels: Map<string, string>
    billingMode: BillingMode; billingTouched: boolean
  }>()
  const password = React.useRef<HTMLInputElement>(null)
  const extras = React.useRef<string[]>([])
  const pending = React.useRef<string[] | null>(null)
  const request = React.useRef<AbortController | undefined>(undefined)
  const region = matchingPresetRegion(preset, base || pattern)
  const keysURL = region?.keys_url || preset?.keys_url
  const conflict = addressConflict(base, account, preset?.id, preset ? undefined : protocol)
  const inferredBillingMode = defaultBillingModeForEndpoint(presets, pid, base || pattern)
  const planAddress = !account && (billingMode === "subscription_quota" || !!planAt(presets, base || pattern))
  const billingMismatch = !planAddress && billingTouched && billingMode !== inferredBillingMode
  const expandedGroups = groups.filter(g => !defaultGroups.includes(g) || (narrowest && !narrowest.includes(g)))
  const hasCredErr = !!account?.deployments.some(d => d.enabled && isCredentialErrorState(directory.channel_status[d.id]?.state))
  const keyHintId = React.useId()
  const credentialFormatHint = preset?.id === "amazon-bedrock"
    ? t("vendors.keyHintBedrock")
    : preset?.id === "google-vertex"
      ? t("vendors.keyHintVertex")
      : undefined
  const keyHint = hasCredErr
    ? t("vendors.credentialErrorEditHint")
    : account?.has_secret
      ? t("vendors.keyRetain")
      : !preset && !account
        ? t("vendors.keyHintOptional")
        : credentialFormatHint ?? t("vendors.keyHint")
  // Keep the provider's credential format visible next to a saved-key or error instruction.
  const keyHints = credentialFormatHint && credentialFormatHint !== keyHint
    ? [keyHint, credentialFormatHint]
    : [keyHint]

  function updateGroups(next: string[]) {
    const nextSet = new Set(next)
    const ordered = groupChoiceList.filter(item => nextSet.has(item))
    setChosen(ordered)
    setNarrowestGroups(prev => (prev ?? defaultGroups).filter(item => nextSet.has(item)))
    setConfirm(false)
  }
  function updatePrices(next: Map<string, Rate>, reviewed: Rate[] = []) {
    for (const rate of reviewed) reviewedPrices.current.add(rate)
    // Editing a reviewed price replaces its object. Keep checking the new cache
    // amounts against account defaults until the model price is removed.
    for (const [id, rate] of next) {
      const previous = prices.get(id)
      if (previous && previous !== rate && reviewedPrices.current.has(previous)) reviewedPrices.current.add(rate)
    }
    if (feedback === "suggestionConflict") clearFieldError()
    setPrices(next)
  }
  function pick(next: string[]) {
    if (feedback === "suggestionConflict") clearFieldError()
    setSelected(next)
    if (feedback === "selectAtLeastOne" && next.length) setFeedback(undefined)
  }
  function clearKeys() {
    if (password.current) password.current.value = ""
    extras.current = []
    setCount(1)
    setUndo(undefined)
  }
  function clearFieldError() {
    setInvalidField(undefined)
    setFeedback(undefined)
  }
  React.useEffect(() => {
    const input = password.current
    function abandon() {
      if (pending.current) pending.current.length = 0
      pending.current = null
      if (input) input.value = ""
      extras.current = []
      request.current?.abort()
    }
    function wipe() {
      abandon()
      setCount(1)
      setUndo(undefined)
      setReading(false)
    }
    window.addEventListener("pagehide", wipe)
    return () => {
      window.removeEventListener("pagehide", wipe)
      abandon()
    }
  }, [])

  function clearLive() {
    request.current?.abort()
    setLive(undefined)
    setReading(false)
    setError(undefined)
    setConfirm(false)
  }
  function address(value: string, opts?: { pidOverride?: string; preserveBilling?: boolean }) {
    clearLive()
    const origin = draftOrigin(value)
    if (!origin || origin !== draftOrigin(base) || (opts?.pidOverride !== undefined && opts.pidOverride !== pid)) {
      setPrices(new Map())
      setBaseModels(new Map())
    }
    if (invalidField === "base") clearFieldError()
    if (endpoint(value)?.origin !== endpoint(base)?.origin) {
      if (password.current?.value || env || account?.has_secret) setFeedback("resetOrigin")
      clearKeys()
      setEnv("")
      setReseal(false)
    }
    setBase(value)
    if (!account && !opts?.preserveBilling && !billingTouched) {
      setBillingModeState(defaultBillingModeForEndpoint(presets, opts?.pidOverride ?? pid, value))
    }
  }
  function changeProtocol(value: string) {
    if (account || preset) return
    setProtocol(value)
    const next = protocolAddress(base, value)
    if (next !== base) address(next)
  }
  function changeProvider(id: string) {
    const p = presets.find(p => p.id === id)
    const url = defaultPresetPattern(p)
    setPid(id)
    setUploading(false)
    setName(nextName(p, accounts, locale))
    setProtocol("openai-chat")
    setPattern(url)
    setProject("")
    setWorkspace("")
    address(url, { pidOverride: id, preserveBilling: true })
    clearKeys()
    setEnv("")
    if (!billingTouched) {
      setBillingModeState(defaultBillingModeForEndpoint(presets, id, url))
    }
    setFeedback(undefined)
    setInvalidField(undefined)
    setSelected([])
    setMoreOpen(false)
  }
  function revert() {
    if (!undo) return
    clearLive()
    clearKeys()
    setPrices(undo.prices)
    setBaseModels(undo.baseModels)
    setPid(undo.pid)
    setName(undo.name)
    setPattern(undo.pattern)
    setWorkspace(undo.workspace)
    setProject(undo.project)
    setBase(undo.base)
    setEnv(undo.env)
    setProtocol(undo.protocol)
    setSelected(undo.selected)
    setBillingModeState(undo.billingMode)
    setBillingTouched(undo.billingTouched)
    setFeedback(undefined)
    setInvalidField(undefined)
    setReseal(false)
  }

  // Catch commands even when the drawer's close button or model search
  // has focus. In particular, never paste a command into a catalog query.
  const paste = React.useEffectEvent((event: ClipboardEvent) => {
    const input = password.current
    const raw = event.clipboardData?.getData("text")
    if (!input || !raw || !shouldInterceptSmartPaste(raw)) return
    event.preventDefault()
    if (busy || unread) return
    const fields = parsePaste(raw)
    if (!fields || (account && fields.keys.length !== 1)) {
      clearKeys()
      setFeedback("reject")
      return
    }
    const targetPreset = fields.base && !account ? matchingPreset(presets, fields.base) : preset
    const targetRules = targetPreset?.form ?? rules
    if ((fields.kind === "service_account" && !serviceAccountAddress(targetRules, fields.base ?? base)) ||
      (fields.kind === "aws_iam" && !iamAddress(targetRules, fields.base ?? base)) ||
      fields.keys.some(key => !credentialAllowed(key, targetRules, fields.base ?? base))) {
      clearKeys()
      setFeedback("vertexOnly")
      return
    }
    const snapshot = {
      pid, name, pattern, workspace, project, base, env, protocol, selected, prices, baseModels,
      billingMode, billingTouched,
    }
    clearLive()
    setReseal(false)
    if (fields.base) {
      const url = fields.base
      let finalPid = pid
      if (!account) {
        const found = matchingPreset(presets, url)
        finalPid = found?.id ?? ""
        const matchedRegion = matchingPresetRegion(found, url)
        const nextPattern = matchedRegion ? regionChoiceValue(matchedRegion) : url
        if (finalPid !== pid) {
          setPid(finalPid)
          setUploading(false)
          setName(nextName(found, accounts, locale))
          setProject("")
          setWorkspace("")
          setSelected([])
          setMoreOpen(false)
        }
        setPattern(nextPattern)
        setProtocol(fields.protocol || "openai-chat")
        if (fields.model) setSelected([fields.model])
        if (!snapshot.billingTouched) {
          setBillingModeState(defaultBillingModeForEndpoint(presets, finalPid, url))
        }
      }
      address(url, { pidOverride: finalPid, preserveBilling: true })
      setEnv("")
    }
    setUndo(snapshot)
    input.value = fields.keys[0]
    input.focus()
    extras.current = fields.keys.slice(1)
    setCount(fields.keys.length)
    setInvalidField(undefined)
    setFeedback(fields.base ? "pasted" : "imported")
  })
  React.useEffect(() => {
    const scope = password.current?.closest<HTMLElement>('[role="dialog"]') ?? password.current?.closest("form")
    const read = (event: ClipboardEvent) => paste(event)
    scope?.addEventListener("paste", read, true)
    return () => scope?.removeEventListener("paste", read, true)
  }, [])

  // Default prices are uncontrolled and remount when the provider changes.
  // Re-read them on discovery as well as when a price is typed or cleared.
  function readDefaultPrice() {
    if (!editor.current) return
    const data = new FormData(editor.current)
    setHasDefaultPrice(rateFields.some(([key]) => !!String(data.get(key) ?? "").trim()))
  }

  async function discover() {
    if (unread || conflict || planAddress) return
    const key = password.current?.value.trim()
    if (key && !credentialAllowed(key, rules, base)) { setFeedback("vertexOnly"); return }
    const knownEnv = knownCredential(preset, base)
    if (key && env) { setFeedback("ambiguous"); return }
    if (!endpoint(base)) {
      setInvalidField("base")
      if (preset) setMoreOpen(true)
      setFeedback("invalidAddress")
      return
    }
    if (preset && !key && (!env || knownEnv !== env || !directory.preset_credentials?.[env])) {
      setInvalidField("key")
      setFeedback("missingKey")
      return
    }
    clearLive()
    setInvalidField(undefined)
    setFeedback(undefined)
    const controller = new AbortController()
    request.current = controller
    setReading(true)
    try {
      const list = await directoryPost<Live>("/admin/api/provider-models/" + encodeURIComponent(preset?.id || "custom"), {
        body: { base_url: base, proxy, api_key: key || undefined }, signal: controller.signal,
        validate: r => Array.isArray(r.model_cards) && r.model_cards.every(validCard),
      })
      if (controller.signal.aborted) return
      readDefaultPrice()
      setLive(list)
      const retired = new Set(list.model_cards.filter(m => m.retired).map(m => m.id))
      setSelected(current => current.filter(id => !retired.has(id)))
    } catch (err) {
      if (!controller.signal.aborted) setError(err)
    } finally {
      if (!controller.signal.aborted) setReading(false)
    }
  }

  /** What the form says now. A save sends it, and the prices are asked for with it. */
  function draftOf(form: FormData): Draft {
    form.set("billing_mode", billingMode)
    const origin = endpoint(base)
    if (!origin) throw new InvalidField("base", "invalidAddress")
    let card
    try {
      // Absent when the account charges official prices.
      if (form.has("rate_currency")) card = rates(form, account?.rate_card)
    } catch {
      throw new InvalidField("rates", "invalidRates")
    }
    if (!account && card) {
      // Defaults entered after review can replace or remove cache prices at save time.
      const reviewed = new Map([...prices].filter(([id, rate]) => selected.includes(id) && reviewedPrices.current.has(rate)))
      for (const [id, effective] of accountRates(reviewed, card)) {
        const price = reviewed.get(id)
        if (rateFields.some(([key]) => price?.[key] !== effective[key])) throw new InvalidField("rates", "suggestionConflict")
      }
    }
    let policy
    try {
      policy = parseBillingPolicy(form, account)
    } catch (err) {
      throw err instanceof OfficialPricingError ? new InvalidField("official", err.key) : new InvalidField("costFactor", "invalidCostFactor")
    }
    return {
      name: name.trim() || origin.hostname, provider: preset?.id || String(form.get("provider") || "").trim() || undefined, base_url: base,
      credential_env: env, proxy, default_groups: groups, auto_sync: form.has("auto"),
      weight: Number(form.get("weight")), icon: String(form.get("icon") ?? ""), rate_card: card,
      ...policy,
    }
  }

  function askedPrices() {
    if (!account || !editor.current) return ""
    try {
      const draft = draftOf(new FormData(editor.current))
      return draft.official_pricing ? priceRequest(account, draft) : ""
    } catch {
      return "" // the form is not complete
    }
  }

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (unread || pending.current || busy || interrupted || reading || uploading || conflict || planAddress) return
    const form = new FormData(event.currentTarget)
    const origin = endpoint(base)
    const keys = [password.current?.value.trim() || "", ...extras.current]
    const slug = String(form.get("provider") || "").trim()
    if (keys.some(key => !credentialAllowed(key, rules, base)) ||
      (savedForm?.service_account_addresses && account?.has_secret && !serviceAccountAddress(savedForm, base)) ||
      (savedForm?.iam_addresses && account?.has_secret && !iamAddress(savedForm, base))) {
      setFeedback("vertexOnly")
      return
    }
    if (keys[0] && env && !(account?.has_secret && account.credential_env === env)) { setFeedback("ambiguous"); return }
    if (account?.credential_env && !account.has_secret && !keys[0] && !env) {
      setInvalidField("key")
      setFeedback("replacement")
      return
    }
    if (account?.has_secret && !keys[0] && origin?.origin !== endpoint(account.base_url)?.origin) {
      setInvalidField("key")
      setFeedback("refreshKey")
      return
    }
    if (!origin) {
      setInvalidField("base")
      if (preset) setMoreOpen(true)
      setFeedback("invalidAddress")
      return
    }
    if (!account && !selected.length) {
      setFeedback("selectAtLeastOne")
      return
    }
    if (!account && preset && !keys[0] && !env) {
      setInvalidField("key")
      setFeedback("missingKey")
      return
    }
    if (keys.some(key => key && !validKey(key))) {
      setInvalidField("key")
      setFeedback("invalidKey")
      return
    }
    if (slug && (!/^[a-z0-9-]{2,32}$/.test(slug) || presets.some(p => p.id === slug))) {
      setMoreOpen(true)
      setInvalidField("slug")
      setFeedback("invalidSlug")
      return
    }
    let draft: Draft
    try {
      draft = draftOf(form)
    } catch (err) {
      if (!(err instanceof InvalidField)) throw err
      setMoreOpen(true)
      setInvalidField(err.field)
      setFeedback(err.text)
      return
    }
    if (account && draft.official_pricing && form.get("official_previewed") !== priceRequest(account, draft)) {
      setMoreOpen(true)
      setFeedback("officialWait")
      return
    }
    const asks = {
      routes: !!account && (base !== account.base_url || proxy !== (account.proxy ?? "system") || env !== (account.credential_env ?? "")),
      id: !!account && !!slug && slug !== account.provider,
    }
    if (!confirm && (asks.routes || asks.id || expandedGroups.length > 0 || billingMismatch)) {
      setImpact(asks)
      setConfirm(true)
      return
    }
    const explicit = (!preset && protocol !== "openai-chat") || !!rules?.stage_each_model
    const reports: Report[] = []
    const write = begin(() => {
      keys.length = 0
      pending.current = null
      clearKeys()
      setBusy(false)
      // Snapshot confirmed saves without carrying interactive grant controls
      // or allowing a delayed reply to change the interrupted receipt.
      setInterrupted(reports.map(({ name, account, error }, i) => ({
        name, account, error: i === reports.length - 1 ? new AccountSaveError(0, "") : error,
      })))
      changed?.()
    })
    if (!write) return
    pending.current = keys
    const active = () => write.current() && pending.current === keys && !!password.current?.isConnected
    setBusy(true)
    setError(undefined)
    setFeedback(undefined)
    setInvalidField(undefined)
    // One account at a time. The server bounds concurrent paid probes per account.
    for (const [i, key] of keys.entries()) {
      if (!active()) return
      const label = keys.length > 1 ? draft.name + " · " + (i + 1) : draft.name
      const report: Report = { name: label }
      reports.push(report)
      try {
        const saved = await save(account, { ...draft, name: label }, key, reseal, explicit ? { protocol, models: selected, prices, baseModels } : undefined, rules ?? savedForm)
        if (!active()) return
        clearKeys()
        report.account = saved
        if (account) continue
        const result = explicit ? await testExplicit(saved, active) : await publish(saved, selected, prices, active, baseModels)
        report.results = result.results
        report.account = result.connection
        if (result.activationError) {
          report.error = result.activationError
          continue
        }
        const probeEgressBlocked = result.results.some(r => r.deployments.some(d => d.error?.type === "egress_address_blocked"))
        if (saved.auto_sync && !probeEgressBlocked && preset?.model_catalog !== false && active()) {
          try { await sync(saved) } catch (err) { report.syncError = err }
        }
      } catch (err) {
        if (!active()) return
        report.error = err
        if (originMismatch(err) || (err instanceof AccountSaveError && (err.status === 401 || err.status === 403))) break
      } finally {
        if (active()) keys[i] = ""
      }
    }
    if (!active()) return
    write.finish()
    const first = reports[0]?.error
    if (account && first instanceof AccountSaveError && first.status === 404) {
      pending.current = null
      setBusy(false)
      setError(first)
      held.retry()
      return
    }
    // Only a batch of explicit refusals is safe to resubmit. A lost receipt
    // or a failure after creation must go to review, never back to create.
    if (reports.every(r => !r.account && (originMismatch(r.error) || (r.error instanceof AccountSaveError && r.error.rejected)))) {
      pending.current = null
      const rejection = reports[0].error
      if (account && rejection instanceof AccountSaveError && rejection.status === 409 && rejection.messageKey === "portal.conflict") {
        setRefused(draft)
        held.retry()
      }
      setError(rejection)
      setBusy(false)
      return
    }
    keys.length = 0
    clearKeys()
    completed(reports)
  }

  if (interrupted) return <Results fullPage={fullPage} reports={interrupted} directory={directory} added={!account} done={close} invite={invite} />

  function keep() {
    if (!current || !account || !refused) return
    // Rebuild only the optional controls. The password field stays mounted
    // and a typed credential never follows a changed destination silently.
    const next = { ...current }
    if (refused.weight !== (account.weight ?? 1)) next.weight = refused.weight
    if (refused.auto_sync !== account.auto_sync) next.auto_sync = refused.auto_sync
    if (refused.icon !== (account.icon ?? "")) next.icon = refused.icon
    if (refused.provider !== account.provider) next.provider = refused.provider
    else setPid(current.provider ?? "")
    if (refused.rate_card) {
      const original = account.rate_card && rateInDisplay(account.rate_card)
      const latest = current.rate_card && rateInDisplay(current.rate_card)
      // Without a rate, rateInDisplay preserves the original currency.
      if (latest && (latest.currency?.trim().toUpperCase() || "USD") !== refused.rate_card.currency) {
        setFeedback("priceCurrencyChanged")
        setMoreOpen(true)
      } else {
        const merged = { ...refused.rate_card }
        for (const [key] of rateFields) {
          if (merged[key] === original?.[key]) merged[key] = latest?.[key]
        }
        next.rate_card = merged
      }
    }
    if (refused.cost_factor_bps !== undefined && refused.cost_factor_bps !== account.cost_factor_bps) next.cost_factor_bps = refused.cost_factor_bps
    if (refused.preferred_currency !== undefined && refused.preferred_currency !== account.preferred_currency) next.preferred_currency = refused.preferred_currency
    if (refused.official_pricing !== undefined && !sameTerms(refused.official_pricing, account.official_pricing)) {
      next.official_pricing = refused.official_pricing ?? undefined
      if (refused.cost_factor_bps !== undefined) next.cost_factor_bps = refused.cost_factor_bps // stated together
    }
    if (name === account.name) setName(current.name)
    setRestoreDestination(!!(password.current?.value || reseal) &&
      (current.base_url !== account.base_url || current.proxy !== account.proxy || current.credential_env !== account.credential_env))
    if (!password.current?.value && !reseal) {
      if (base === account.base_url) setBase(current.base_url)
      if (proxy === (account.proxy ?? "system")) setProxy(current.proxy ?? "system")
      if (env === (account.credential_env ?? "")) setEnv(current.credential_env ?? "")
    }
    if (!billingTouched) setBillingModeState(current.billing_mode || "paygo")
    setOptions(next)
    setAccount(current)
    setConfirm(false)
    setError(undefined)
    setRefused(undefined)
  }

  const submitLabel = busy ? "shell.loading" : error instanceof AccountSaveError && !demoMessage(error.code) ? "shell.retry" :
    account ? "vendors.save" : "vendors.submit"
  const sep = t("vendors.listSeparator")
  const audienceSummary = groups.length > 0
    ? groups.map(g => groupLabels.get(g) || g).join(sep)
    : t("vendors.adminsOnlyShort")
  const billingSummary = t(`vendors.billingShort.${billingMode}`)
  const expandedSummary = expandedGroups.map(g => groupLabels.get(g) || g).join(sep)

  const buttons = <>
    <Button type="button" variant="outline" onClick={cancel}>{t("vendors.cancel")}</Button>
    <Button ref={submitButtonRef} variant={confirm ? "outline" : "default"} data-testid="vendor-submit" type="submit" disabled={unread || busy || uploading || reading || conflict || planAddress || confirm || (!account && !selected.length)}>
      {t(submitLabel)}
    </Button>
  </>
  const configSection = (
    <>
      {account && directory.credential_encryption === false && (
        <div role="status" data-testid="vendor-encryption-warning" className="rounded-md border border-warning/40 bg-warning/10 px-3 py-2 text-xs leading-snug text-warning">
          {t("vendors.encryptionBanner")}
        </div>
      )}
      {hasCredErr && (
        <div role="alert" className="rounded-md border border-destructive/40 bg-destructive/10 p-3 text-xs text-destructive">
          {t("vendors.credentialErrorBanner")}
        </div>
      )}
      {!account && <ProviderPicker accounts={accounts} presets={presets} current={preset?.id ?? ""} change={changeProvider} />}
      {!account && preset && <EndpointFields preset={{ ...preset, regions: preset.regions?.filter(r => r.default_billing_mode !== "subscription_quota") }} pattern={pattern} workspace={workspace} project={project}
        choose={(p, w, id) => {
          const nextBase = expandEndpoint(p, w, id)
          setPattern(p)
          setWorkspace(w)
          setProject(id)
          if (!billingTouched) setBillingModeState(defaultBillingModeForEndpoint(presets, pid, nextBase || p))
          address(nextBase, { preserveBilling: true })
        }} />}
      {!preset && <BaseAddress base={base} address={value => address(value)} invalid={invalidField === "base"} onTrimmedSuffix={() => setFeedback("trimmedSuffix")} />}
      {planAddress ? <a href={planLink(presets, base)} data-testid="vendor-subscription-link" className="inline-flex min-h-11 items-center text-primary underline">
        {t("vendors.startMatched")}
      </a> : <SettlementField editing={!!account} mode={billingMode} change={next => { setBillingTouched(true); setBillingModeState(next); setConfirm(false) }} />}
      <div className="space-y-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <label className="font-semibold" htmlFor="provider-key">{account?.has_secret ? t("vendors.newKey") : t("vendors.credential")}</label>
          {!planAddress && keysURL?.startsWith("https://") && <a href={keysURL} target="_blank" rel="noreferrer"
            className="inline-flex items-center gap-1 text-xs text-primary underline">{t("vendors.getKey")}<ArrowUpRightIcon className="size-3" /></a>}
        </div>
        <Input id="provider-key" type="password" ref={password} disabled={reseal} maxLength={4096}
          autoComplete="new-password" placeholder={t("vendors.keyPlaceholder")} spellCheck={false}
          aria-invalid={hasCredErr || invalidField === "key" || undefined}
          aria-describedby={keyHints.map((_, i) => `${keyHintId}-${i}`).join(" ")}
          className={hasCredErr || invalidField === "key" ? "border-destructive" : undo ? "border-primary" : ""}
          onInput={() => { clearLive(); extras.current = []; setCount(1); setUndo(undefined); clearFieldError() }} />
        {keyHints.map((hint, i) => <p key={i} id={`${keyHintId}-${i}`} className="text-xs text-muted-foreground">{hint}</p>)}
        {preset && (account || base !== endpoint(base)?.origin) && <p className="text-xs wrap-anywhere text-muted-foreground">{base}</p>}
        {account?.subscription?.state === "approved" &&
          <p className="text-sm text-warning">{t("vendors.subRotate")}</p>}
        {account?.has_secret && <label className="flex min-h-9 items-center gap-2 max-md:min-h-11">
          <input type="checkbox" checked={reseal} onChange={e => { clearKeys(); setReseal(e.target.checked) }} />{t("vendors.reseal")}
        </label>}
        {!account && endpoint(base) && (
          <p data-testid="vendor-egress-notice" className="text-xs text-muted-foreground">
            {t("vendors.egressNotice", endpoint(base)!.origin, directory.proxy_labels?.[proxy] ?? (!proxy || proxy === "system" ? t("vendors.system") : proxy === "direct" ? t("vendors.direct") : proxy))}
          </p>
        )}
      </div>
      <AccountOptions key={pid + ":" + account?.revision} account={options ?? account} directory={directory} preset={preset} entitlements={entitlements} groupNames={groupNames}
        base={base} address={value => address(value)} proxy={proxy} setProxy={value => { clearLive(); setProxy(value) }}
        protocol={protocol} setProtocol={changeProtocol} setUploading={setUploading} name={name} setName={setName}
        env={env} setEnv={value => { clearLive(); setEnv(value); if (invalidField === "key") clearFieldError() }}
        groups={groups} onGroupsChange={updateGroups}
        billingMode={billingMode}
        onTrimmedSuffix={() => setFeedback("trimmedSuffix")}
        moreOpen={moreOpen} onMoreOpenChange={setMoreOpen}
        invalidField={invalidField} clearInvalidField={clearFieldError} askedPrices={askedPrices} />
    </>
  )

  return <form ref={editor} tabIndex={-1} onSubmit={submit} className={fullPage ? "space-y-6 py-4" : "flex min-h-0 flex-1 flex-col"} autoComplete="off"
    // What was confirmed is what is sent, so any edit asks again.
    // A search only looks for something: it changes nothing that is sent.
    onInput={e => {
      const field = e.target as HTMLInputElement
      if (confirm && !isSearch(field)) setConfirm(false)
      if (live && rateFields.some(([key]) => key === field.name)) readDefaultPrice()
    }}
    onKeyDown={e => { if (e.key === "Enter" && e.target instanceof HTMLInputElement) e.preventDefault() }}
    onInvalidCapture={e => { const target = e.target as HTMLElement; const d = target.closest("details"); if (d) { setMoreOpen(true); d.open = true } }}>
    {!missing && refused && current && account && <div className={fullPage ? undefined : "px-4 md:px-6"}>
      <PortalErrorView error={error} message={t("portal.draftConflict")} />
      <DraftReview ref={message} lock={lock} held={held} refresh={held.retry} keep={keep} discard={close}>
        <LatestAccount before={account} current={current} directory={directory} groupNames={groupNames} />
      </DraftReview>
    </div>}
    <fieldset className={fullPage ? cn("min-w-0 space-y-6", CONTROL_SCROLL_CLASS) : "min-h-0 flex-1 overflow-y-auto px-4 py-4 md:px-6"} disabled={unread || busy}>
      {account ? (
        <div className={fullPage ? "max-w-180 space-y-4" : "mx-auto max-w-2xl space-y-4"}>{configSection}</div>
      ) : (
        <div className="space-y-4">
          {directory.credential_encryption === false && (
            <div role="status" data-testid="vendor-encryption-warning" className="rounded-md border border-warning/40 bg-warning/10 px-3 py-2 text-xs leading-snug text-warning">
              {t("vendors.encryptionBanner")}
            </div>
          )}
          <div className="grid grid-cols-1 gap-6 lg:grid-cols-12">
            <div className="max-w-180 space-y-4 lg:col-span-5">{configSection}</div>
            {!planAddress && <section className="space-y-3 border-t pt-4 lg:col-span-7 lg:border-t-0 lg:border-s lg:pt-0 lg:ps-6">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <Heading level={3}>{t("vendors.models")}</Heading>
                {preset?.model_catalog !== false && <Button type="button" variant="outline" disabled={!endpoint(base) || conflict || reading || count > 1}
                data-testid="vendor-discover" onClick={discover}><DownloadIcon />{reading ? t("shell.loading") : t("vendors.fetch")}</Button>}
              </div>
              {preset?.model_catalog !== false && !endpoint(base) && <p className="text-xs text-muted-foreground">{t("vendors.fetchAddress")}</p>}
              <CatalogPicker billing={billing} draft hasDefaultPrice={hasDefaultPrice} prices={prices} setPrices={updatePrices} baseModels={baseModels} setBaseModels={setBaseModels} key={pid + ":" + (draftOrigin(base) ?? "")} preset={preset} base={base} snapshot={live?.model_cards} truncated={live?.truncated} selected={selected} change={pick} onNames={setNames} scrollWithPage={!!fullPage} />
            </section>}
          </div>
        </div>
      )}
    </fieldset>
    <footer ref={footerRef} className={fullPage ? "sticky bottom-0 z-10 mt-auto space-y-2 border-t bg-background/95 py-3 backdrop-blur" : "space-y-2 border-t bg-popover p-4"}>
      {conflict && <p role="alert" className="text-warning">{t("models.wrongAPI")}</p>}
      {error instanceof BlockedAddress && <p className="text-xs text-warning">{t("vendors.egress")}</p>}
      {refused || missing ? null : error instanceof AccountSaveError ? <SaveFailure error={error} /> :
        !!error && <PortalErrorView error={error} retry={originMismatch(error) ? undefined : discover}
          message={error instanceof RateLimited ? t("vendors.rateLimited") : undefined} />}
      {count > 1 && <p role="status">{t("vendors.multi", count)}</p>}
      {feedback && <div role="status" className="flex flex-wrap items-center justify-between gap-1">
        <p className={feedback === "pasted" || feedback === "imported" || feedback === "trimmedSuffix" ? "text-success" : "text-warning"}>{t(`vendors.${feedback}`)}</p>
        {undo && <Button type="button" variant="link" onClick={revert}>{t("vendors.undo")}</Button>}
      </div>}
      {billingMismatch && !confirm && (
        <p role="status" className="text-xs text-warning">
          {t("vendors.confirmBillingMismatch", billingSummary, t(`vendors.billingShort.${inferredBillingMode}`))}
        </p>
      )}
      {confirm && (
        <div ref={confirmPanelRef} tabIndex={-1} role="alert" data-testid="vendor-confirm-panel" className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-warning/40 bg-warning/10 p-3 text-xs outline-none">
          <div className="min-w-0 flex-1 space-y-1 text-warning">
            {billingMismatch && (
              <p>{t("vendors.confirmBillingMismatch", billingSummary, t(`vendors.billingShort.${inferredBillingMode}`))}</p>
            )}
            {expandedGroups.length > 0 && (
              <p>{t("vendors.confirmExpandGroups", expandedSummary)}</p>
            )}
            {impact.routes && account && <p>{t("vendors.impact", account.deployments.length)}</p>}
            {impact.routes && restoreDestination && <p>{t("vendors.restoreDestination")}</p>}
            {impact.id && <p>{t("vendors.impactId")}</p>}
          </div>
          <div className="flex shrink-0 items-center gap-2">
            <Button type="button" variant="outline" size="sm" data-testid="vendor-confirm-cancel" onClick={() => { backToSubmit.current = true; setConfirm(false) }}>
              {t("vendors.keepEditing")}
            </Button>
            <Button type="submit" size="sm" data-testid="vendor-confirm-submit" disabled={unread || busy || uploading || reading || conflict || planAddress || (!account && !selected.length)}>
              {t("vendors.confirm")}
            </Button>
          </div>
        </div>
      )}
      {account ? <div className="flex flex-wrap items-center justify-end gap-2">{buttons}</div> : <>
        <p data-testid="vendor-draft-summary" className={planAddress || selected.length ? "text-xs text-muted-foreground" : "hidden text-xs text-muted-foreground md:block"}>
          {planAddress ? t("vendors.startPaste") : t("vendors.draftSummary", audienceSummary, billingSummary)}
        </p>
        {busy ? <div className="flex flex-wrap items-center justify-between gap-2">
          <p role="status">{t("vendors.checking", selected.length)}</p><span className="flex gap-2">{buttons}</span>
        </div> : <SelectionBar selected={selected} names={names} baseModels={baseModels} change={pick} disabled={unread}>{buttons}</SelectionBar>}
        <p className="text-xs text-muted-foreground">{t("vendors.risk")}</p>
      </>}
    </footer>
  </form>
}
