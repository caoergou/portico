import { editableRate, microInput } from "../models/validation"
import * as React from "react"
import { Heading } from "@/components/heading"
import { GroupTagPicker, type GroupTagOption } from "@/components/group-tag-picker"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { useI18n } from "@/i18n"
import { displayCurrency } from "@/lib/currency"
import { groupLabel } from "../overview/overview-data"
import { formatCostFactorInput, knownCredential, officialTerms, rateFields, rateInDisplay, sanitizePastedBaseURL } from "./account"
import { IconPicker, Mark } from "./artwork"
import type { Account, BillingMode, Directory, Entitlements, Preset } from "./contract"
import { Missing, OfficialPricingFields } from "./official-pricing"
import { localizeRegionLabel, matchesProviderQuery, presetDisplayName, regionDisplayName } from "./mainstream"

const field = "block min-w-0 space-y-1"
const check = "flex min-h-9 items-center gap-2 max-md:min-h-11"

/** A labelled dropdown. `name` submits the value with the form. */
export function Choice({ label, value, change, options, name, placeholder, disabled }: {
  placeholder?: string; disabled?: boolean
  label: string; value: string; change: (value: string) => void; options: { value: string; label: string }[]; name?: string
}) {
  const id = React.useId()
  return <div className={field}><label id={id} htmlFor={id + "-control"} className="block">{label}</label>
    <Select name={name} value={value} disabled={disabled} onValueChange={next => { if (next) change(next) }}>
      <SelectTrigger id={id + "-control"} className="w-full"><SelectValue placeholder={placeholder}>{options.find(o => o.value === value)?.label}</SelectValue></SelectTrigger>
      <SelectContent>{options.map(o => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}</SelectContent>
    </Select>
  </div>
}

const tiles = "flex min-w-0 flex-wrap gap-1"
const categories = ["vendor", "cloud", "aggregator"] as const

export type InvalidVendorField = "base" | "key" | "slug" | "rates" | "costFactor" | "official"

type ProviderProps = { accounts?: Account[]; presets: Preset[]; current: string; change: (id: string) => void }
export function ProviderPicker({ accounts, presets, current, change }: ProviderProps) {
  const { t, locale } = useI18n()
  const [filter, setFilter] = React.useState("")
  const [lastPreset, setLastPreset] = React.useState("")
  const hint = React.useId()
  const selected = presets.find(p => p.id === current)
  const hasQuery = filter.trim().length > 0
  const featured = presets.slice(0, 6)
  if (selected && !featured.includes(selected)) featured.push(selected)
  const more = presets.filter(p => hasQuery ? matchesProviderQuery(p, filter, locale) : !featured.includes(p))
  function tile(p: Preset) {
    const label = presetDisplayName(p, locale)
    return <label key={p.id} className={"flex min-h-9 min-w-0 cursor-pointer items-center gap-1 rounded-lg border px-2 has-focus-visible:ring-2 has-focus-visible:ring-ring max-md:min-h-11 " +
      (p.id === current ? "border-foreground" : "border-transparent hover:bg-muted")}>
      <input className="sr-only" type="radio" name="preset" value={p.id} checked={p.id === current} onChange={() => change(p.id)} />
      <Mark provider={p.id} /><span className="wrap-anywhere">{label}</span>
    </label>
  }
  return <fieldset className="min-w-0 space-y-1">
    <legend className="flex min-h-9 items-center font-semibold">{t("vendors.provider")}</legend>
    {presets.length > 0 && <div className="grid grid-cols-2 gap-2 pb-2">
      <div className="space-y-1">
        <Button type="button" data-testid="vendor-official" variant="outline" aria-pressed={!!selected} aria-describedby={hint + "-official"}
          className="w-full aria-pressed:border-foreground aria-pressed:bg-muted"
          onClick={() => { if (!selected) change(presets.find(p => p.id === lastPreset)?.id ?? presets[0].id) }}>
          {t("vendors.official")}
        </Button>
        <p id={hint + "-official"} className="text-xs text-muted-foreground">{t("vendors.officialHint")}</p>
      </div>
      <div className="space-y-1">
        <Button type="button" data-testid="vendor-custom" variant="outline" aria-pressed={!selected} aria-describedby={hint + "-custom"}
          className="w-full aria-pressed:border-foreground aria-pressed:bg-muted"
          onClick={() => { if (selected) { setLastPreset(current); change("") } }}>
          {t("vendors.custom")}
        </Button>
        <p id={hint + "-custom"} className="text-xs text-muted-foreground">{t("vendors.customHint")}</p>
      </div>
    </div>}
    {selected && <>
      <div className={tiles}>{featured.map(tile)}</div>
      <details className="space-y-2">
        <summary className="cursor-pointer py-2 text-primary max-md:min-h-11">{t("vendors.more")}</summary>
        <Input type="search" value={filter} onChange={e => setFilter(e.target.value)}
          placeholder={t("vendors.findProvider")} aria-label={t("vendors.findProvider")} />
        {categories.map(group => {
          const rows = more.filter(p => p.group === group || (group === "vendor" && !["cloud", "aggregator"].includes(p.group)))
          return !!rows.length && <div key={group}><Heading level={4}>{t(`vendors.${group}`)}</Heading>
            <div className={tiles}>{rows.map(tile)}</div>
          </div>
        })}
        {!more.length && <p role="status">{t("vendors.noMatch")}</p>}
      </details>
    </>}
    {accounts && hasQuery && !more.length && <a className="inline-flex min-h-11 items-center text-primary underline"
      href="/plugins?kind=provider&subtype=subscription" target="_blank" rel="noopener noreferrer">{t("vendors.plugReportOnly")}</a>}
  </fieldset>
}

type EndpointProps = { preset?: Preset; pattern: string; workspace: string; project: string; choose: (pattern: string, workspace: string, project: string) => void }

export function EndpointFields({ preset, pattern, workspace, project, choose }: EndpointProps) {
  const { t, locale } = useI18n()
  const regions = preset?.regions?.map(region => ({
    label: regionDisplayName(region, locale),
    value: region.endpoints["openai-chat"] || Object.values(region.endpoints)[0],
  })) ?? []
  const workspaceChoices = Array.from(new Set(preset?.deployments.map(d => d.base_url).filter(url => url.includes("{workspace}"))))
    .filter(url => preset?.deployments.some(d => d.base_url === url && d.protocol === "openai-chat"))
    .map(value => ({
      value,
      label: localizeRegionLabel(value.replace("https://{workspace}.", "").split("/")[0], locale),
    }))
  const choices = [...regions, ...workspaceChoices.filter(w => !regions.some(r => r.value === w.value))]
  return <>
    {choices.length > 1 && <Choice label={t("vendors.region")} value={pattern} change={value => choose(value, workspace, project)}
      options={pattern && !choices.some(x => x.value === pattern) ? [{ value: pattern, label: pattern }, ...choices] : choices} />}
    {pattern.includes("{workspace}") && <label className={field}><span>{t("vendors.workspace")}</span>
      <Input value={workspace} required pattern="[A-Za-z0-9\-]+" onChange={e => choose(pattern, e.target.value, project)} />
    </label>}
    {pattern.includes("{project}") && <label className={field}><span>{t("vendors.project")}</span>
      <Input value={project} required pattern="[A-Za-z0-9\-]+" onChange={e => choose(pattern, workspace, e.target.value)} />
    </label>}
  </>
}

type OptionsProps = {
  preset?: Preset; directory: Directory; entitlements: Entitlements; account?: Account; groupNames?: Map<string, string>
  base: string; address: (base: string) => void; proxy: string; setProxy: (id: string) => void
  protocol: string; setProtocol: (name: string) => void; setUploading: (busy: boolean) => void
  env: string; setEnv: (env: string) => void; name: string; setName: (name: string) => void
  groups?: string[]; onGroupsChange?: (groups: string[]) => void
  billingMode?: BillingMode
  onTrimmedSuffix?: () => void
  moreOpen?: boolean; onMoreOpenChange?: (open: boolean) => void
  invalidField?: InvalidVendorField; clearInvalidField?: () => void
  /** The prices to ask the gateway for, as the form is now. Empty while it is not complete. */
  askedPrices?: () => string
}

export function BaseAddress({ base, address, invalid, onTrimmedSuffix }: Pick<OptionsProps, "base" | "address" | "onTrimmedSuffix"> & { invalid?: boolean }) {
  const { t } = useI18n()
  return <label className={field}><span>{t("vendors.base")}</span>
    <Input type="url" required value={base} autoComplete="off" spellCheck={false} placeholder="https://api.example.com/v1"
      aria-invalid={invalid || undefined} className={invalid ? "border-destructive" : undefined}
      onChange={e => address(e.target.value)}
      onBlur={() => {
        const clean = sanitizePastedBaseURL(base)
        if (clean.trimmed && clean.url !== base) {
          address(clean.url)
          onTrimmedSuffix?.()
        }
      }} />
  </label>
}

export function AccountOptions(props: OptionsProps) {
  const { t } = useI18n()
  const {
    directory, preset, entitlements, account, groupNames, base, proxy, protocol, name, env,
    groups: controlledGroups, onGroupsChange,
    billingMode, onTrimmedSuffix, moreOpen, onMoreOpenChange, invalidField, clearInvalidField, askedPrices,
  } = props
  const [official, setOfficial] = React.useState(!!account?.official_pricing)
  const [icon, setIcon] = React.useState(account?.icon ?? "")
  const defaults = React.useMemo(
    () => (account ? account.default_groups ?? [] : entitlements.default_groups),
    [account, entitlements.default_groups],
  )
  const adminLabel = t("overview.flow.admin_group")
  const groupLabels = new Map(entitlements.groups.map((g) => {
    const label = groupNames?.get(g.name) || (g as { label?: string }).label || groupLabel(g.name, adminLabel)
    return [g.name, label] as const
  }))
  const choices = new Set(entitlements.groups.filter((g) => !g.admin && g.name !== "selfhost").map((g) => g.name))
  defaults.forEach((groupName) => { choices.add(groupName) })
  const choiceList = [...choices]
  const [internalGroups, setInternalGroups] = React.useState<string[]>(() => [...defaults])
  const selectedGroups = controlledGroups ?? internalGroups
  function applyGroups(next: Iterable<string>) {
    const nextSet = new Set(next)
    const ordered = choiceList.filter((item) => nextSet.has(item))
    setInternalGroups(ordered)
    onGroupsChange?.(ordered)
  }
  function toggleGroup(groupName: string, checked?: boolean) {
    const next = new Set(selectedGroups)
    const shouldAdd = checked ?? !next.has(groupName)
    if (shouldAdd) next.add(groupName)
    else next.delete(groupName)
    applyGroups(next)
  }
  const groupOptions: GroupTagOption[] = choiceList.map((groupName) => ({
    id: groupName,
    label: groupLabels.get(groupName) || groupName,
  }))
  const groupPicker = choiceList.length > 0 ? (
    <GroupTagPicker
      options={groupOptions}
      value={selectedGroups}
      onChange={(next) => applyGroups(next)}
      placeholder={t("vendors.groupPlaceholder")}
      addLabel={t("vendors.groupAdd")}
      searchPlaceholder={t("vendors.groupSearch")}
      emptyText={t("vendors.groupNoMatch")}
      selectAllLabel={t("vendors.allGroupsShort")}
      clearAllLabel={t("vendors.adminsOnlyShort")}
      removeLabel={(label) => t("vendors.removeGroup", label)}
      testId="vendor-groups-picker"
    />
  ) : (
    <p className="text-xs text-muted-foreground">{t("vendors.noGroups")}</p>
  )
  const profiles = [...new Set([proxy, ...directory.proxy_profiles])]
  const knownEnv = knownCredential(preset, base)
  const accountName = <label className={field}><span>{t("vendors.name")}</span>
    <Input value={name} maxLength={120} onChange={e => props.setName(e.target.value)} />
  </label>
  return <>
    {account && accountName}
    {!account && (
      <div className="space-y-1.5">
        <span className="block text-xs font-medium text-muted-foreground">{t(billingMode === "subscription_quota" ? "vendors.subModelGroups" : "vendors.openToGroups")}</span>
        {groupPicker}
      </div>
    )}
    <details className="space-y-3" open={moreOpen} onToggle={e => onMoreOpenChange?.(e.currentTarget.open)}>
      <summary className="cursor-pointer py-2 font-medium max-md:min-h-11">{t("vendors.advanced")}</summary>
      {!account && accountName}
      {preset && <BaseAddress base={base} address={props.address} invalid={invalidField === "base"} onTrimmedSuffix={onTrimmedSuffix} />}
      {!preset && <label className={field}><span>{t("vendors.identifier")}</span>
        <Input name="provider" defaultValue={account?.provider} pattern="[a-z0-9\-]{2,32}" maxLength={32}
          aria-invalid={invalidField === "slug" || undefined}
          className={invalidField === "slug" ? "border-destructive" : undefined}
          onInput={() => { if (invalidField === "slug") clearInvalidField?.() }} />
        <span className="text-xs text-muted-foreground">{t("vendors.slugHint")}</span>
      </label>}
      {!preset && !account && <Choice label={t("vendors.protocol")} value={protocol} change={props.setProtocol}
        options={directory.protocols.map(p => ({ value: p.id, label: p.name }))} />}
      <Choice label={t("vendors.proxy")} value={proxy || "system"} change={props.setProxy}
        options={[...new Set(profiles.map(p => p || "system"))].map(p => ({ value: p, label: directory.proxy_labels?.[p] ??
          (p === "system" ? t("vendors.system") : p === "direct" ? t("vendors.direct") : p) }))} />
      <label className={field}><span>{t("vendors.env")}</span>
        <Input value={env} pattern="PORTICO_CHANNEL_KEY_[A-Z0-9_]+" maxLength={128} placeholder={t("vendors.envPlaceholder")} spellCheck={false}
          onChange={e => props.setEnv(e.target.value)} />
      </label>
      {account?.has_secret && env && <p className="text-xs text-muted-foreground">{t("vendors.sealedEnv")}</p>}
      {knownEnv && directory.preset_credentials?.[knownEnv] && <Button type="button" variant="outline"
        className="max-w-full truncate" onClick={() => props.setEnv(knownEnv)}>{knownEnv}</Button>}
      <label className={field}><span>{t("vendors.weight")}</span>
        <Input type="number" min="1" name="weight" required defaultValue={account?.weight ?? 1} />
      </label>
      <label className={check}><input type="checkbox" name="auto" defaultChecked={account?.auto_sync ?? preset?.model_catalog ?? true} />{t("vendors.daily")}</label>
      <fieldset className={!account ? "sr-only" : "space-y-1.5"}>
        <legend className="font-medium">{t("vendors.groups")}</legend>
        <p className="text-xs text-muted-foreground">{t("vendors.groupHint")}</p>
        {account && groupPicker}
        {/* 保留表单原生隐藏复选框以提交 FormData("groups") 并兼容测试契约。 */}
        <div className="sr-only">
          {choiceList.map((groupName) => <label key={groupName} className={check}>
            <input type="checkbox" name="groups" value={groupName} checked={selectedGroups.includes(groupName)}
              onChange={(e) => toggleGroup(groupName, e.currentTarget.checked)} />{groupLabels.get(groupName) || groupName}
          </label>)}
          {!choiceList.length && <p>{t("vendors.noGroups")}</p>}
        </div>
      </fieldset>
      <BillingPolicyFields
        account={account} protocols={directory.protocols}
        mode={billingMode}
        invalidFactor={invalidField === "costFactor"}
        invalidOfficial={invalidField === "official"}
        clearInvalid={clearInvalidField}
        official={official} setOfficial={setOfficial} askedPrices={askedPrices}
      />
      {official ? <p data-default-rates-off="" className="border-t pt-3 text-xs text-muted-foreground">
        {t("vendors.officialNoDefault")}{account?.rate_card && t("vendors.sentenceSeparator") + t("vendors.officialKeepsDefault")}
      </p> : <DefaultRateFields account={account} invalid={invalidField === "rates"} clearInvalid={clearInvalidField} />}
      <input type="hidden" name="icon" value={icon} />
      <IconPicker presets={directory.presets} provider={preset?.id} icon={icon} choose={setIcon} busy={props.setUploading} />
    </details>
  </>
}

export function SettlementField({ mode, change, editing }: { mode: BillingMode; editing: boolean; change: (mode: BillingMode) => void }) {
  const { t } = useI18n()
  const modes: BillingMode[] = editing ? ["paygo", "subscription_quota", "free_pool"] : ["paygo", "free_pool"]
  return <div data-testid="vendor-billing-policy">
    <Choice name="billing_mode" label={t("vendors.billingMode")} value={mode}
      options={modes.map(m => ({ value: m, label: t(`vendors.billingMode.${m}`) }))}
      change={value => change(value as BillingMode)} />
  </div>
}

function BillingPolicyFields({ account, protocols, mode = account?.billing_mode, invalidFactor, invalidOfficial, clearInvalid, official, setOfficial, askedPrices }: {
  account?: Account
  protocols: Directory["protocols"]
  official: boolean
  setOfficial: (on: boolean) => void
  askedPrices?: () => string
  mode?: BillingMode
  invalidFactor: boolean
  invalidOfficial: boolean
  clearInvalid?: () => void
}) {
  const { t } = useI18n()
  const [preferredCurrency, setPreferredCurrency] = React.useState(() => (account?.preferred_currency ?? "").trim().toUpperCase())
  const hint = React.useId()
  const saved = account?.official_pricing
  // The multiplier has no default here, so the saved one shows, also when it is 1.
  const [factor, setFactor] = React.useState(() => saved ? String((account?.cost_factor_bps ?? 0) / 10000) : formatCostFactorInput(account?.cost_factor_bps))
  if (mode && mode !== "paygo") return null
  const missing = official && !officialTerms(factor, "USD", "")
  const invalid = invalidFactor || (invalidOfficial && missing)
  return (
    <div className="space-y-2 border-t pt-3">
      <p className="font-medium">{t("vendors.billingHeading")}</p>
      {account && <>
        <input type="hidden" name="official_pricing_shown" value="1" />
        <label className={check}><input type="checkbox" name="official_pricing" checked={official} aria-describedby={hint}
          onChange={e => { setOfficial(e.target.checked); if (invalidOfficial) clearInvalid?.() }} />{t("vendors.officialPricing")}</label>
        <p id={hint} className="text-xs text-muted-foreground">{t("vendors.officialPricingHint")}</p>
      </>}
      <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
        <label className={field}><span>{t(official ? "vendors.officialMultiplier" : "vendors.costFactor")}</span>
          <Input
            name="cost_factor"
            inputMode="decimal"
            placeholder={official ? undefined : "1.00"}
            defaultValue={factor}
            aria-invalid={invalid || undefined}
            aria-describedby={missing ? hint + "-factor" : undefined}
            className={invalid ? "border-destructive" : undefined}
            onInput={e => { setFactor(e.currentTarget.value); if (invalidFactor || invalidOfficial) clearInvalid?.() }}
          />
          {missing && <Missing id={hint + "-factor"}>{t("vendors.officialMultiplierMissing")}</Missing>}
        </label>
        <input type="hidden" name="preferred_currency" value={preferredCurrency} />
        {!official && <Choice label={t("vendors.preferredCurrency")} value={preferredCurrency || "auto"} change={value => setPreferredCurrency(value === "auto" ? "" : value)}
          options={[{ value: "auto", label: t("vendors.preferredCurrencyAuto") }, { value: "CNY", label: "CNY" }, { value: "USD", label: "USD" }]} />}
      </div>
      {official && account && <OfficialPricingFields account={account} protocols={protocols} askedPrices={askedPrices} factor={factor} invalid={invalidOfficial} clearInvalid={clearInvalid} />}
    </div>
  )
}

function DefaultRateFields({ account, invalid, clearInvalid }: { account?: Account; invalid: boolean; clearInvalid?: () => void }) {
  const { t } = useI18n()
  // Entered in the display currency; a saved card in another currency is prefilled at the configured rate.
  const card = account?.rate_card ? rateInDisplay(account.rate_card) : undefined
  const currency = card?.currency?.trim().toUpperCase() || displayCurrency()
  const editable = editableRate(account?.rate_card)
  return (
    <div className="space-y-2 border-t pt-3">
      <p className="font-medium">{t("vendors.defaultRatesHeading")}</p>
      {!editable && <p className="text-warning">{t("models.readOnlyRate")}</p>}
      <input type="hidden" name="rate_currency" value={currency} />
      <div className="grid grid-cols-2 gap-2">{rateFields.map(([key, message]) => {
        const value = card?.[key]
        return <label key={key} className={field}><span>{t(message)} · {currency}</span>
          <Input inputMode="decimal" pattern="[0-9]+(\.[0-9]{1,6})?" name={key}
            aria-invalid={invalid || undefined}
            className={invalid ? "border-destructive" : undefined}
            onInput={() => { if (invalid) clearInvalid?.() }}
            disabled={!editable} defaultValue={microInput(value)} />
        </label>
      })}</div>
    </div>
  )
}
