import * as React from "react"
import { ArrowUpRightIcon, ChartNoAxesColumnIcon, KeyRoundIcon } from "lucide-react"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { demoVersion } from "@/lib/demo-version"
import { usePortal } from "@/lib/portal"
import { selectedPreset, validCatalog, type Catalog } from "../plugin-catalog"
import { useHeldDraft } from "@/lib/drafts"
import { AccountSaveError, saveRoutes, stageSubscription } from "./actions"
import { distributionField } from "./approval-status"
import type { Account, Directory } from "./contract"
import { Choice } from "./options"
import { clearDraft, modelNames, nameConflict, pendingDraft, rejectedDraft, reserveDraft, customPlanURL, planAt, planKey, planLink, planModels, planOptions, readyForReview, type Plan } from "./subscription-onboarding"

const field = "grid min-w-0 gap-1.5 font-medium"
const readers = "/plugins?kind=provider&subtype=subscription"

export function SubscriptionStart({ accounts, directory, cancel, navigation }: {
  accounts: Account[]; directory: Directory; cancel: () => void; navigation: (locked: boolean) => React.ReactNode
}) {
  const { t, locale } = useI18n()
  const { error, retry } = useHeldDraft()
  const choices = planOptions(directory.presets, locale)
  const search = globalThis.location?.search ?? ""
  const params = new URLSearchParams(search)
  const [id, select] = React.useState(() => params.get("plan") ?? "")
  const fromPlugin = params.has("plugin") || params.has("activation")
  const catalog = usePortal<Catalog>(fromPlugin ? "/admin/api/extensions" : null, 0, validCatalog)
  const [locked, lock] = React.useState(false)
  const [prior] = React.useState(() => demoVersion ? undefined : pendingDraft())
  const previous = accounts.find(a => a.id === prior)
  const plan = choices.find(p => p.id === id)
  const custom = id === "custom"
  const preset = fromPlugin && catalog.data ? selectedPreset(catalog.data, search, plan) : undefined
  if (prior && previous) return <div className="max-w-2xl space-y-3 text-sm">
    {navigation(false)}
    <p role="status">{t("vendors.startFound", previous.name)}</p>
    <Button asChild><a href={"/vendors/" + encodeURIComponent(prior) + "?subscriptions=access"} onClick={() => clearDraft(prior)}>
      {t("vendors.startOpen")}
    </a></Button>
  </div>
  if (fromPlugin && !preset) return <div className="max-w-2xl space-y-3 text-sm">
    {navigation(false)}
    {catalog.error ? <PortalErrorView error={catalog.error} retry={catalog.reload} /> :
      catalog.loading ? <PortalLoading /> : <p role="alert" className="text-warning">{t("plugins.blocked")}</p>}
    <a className="inline-flex min-h-11 items-center text-primary underline" href={readers}>{t("nav.plugins")}</a>
  </div>
  return <div className="max-w-2xl space-y-3 text-sm">
    {navigation(locked)}
    {preset && <p className="text-muted-foreground wrap-anywhere">{t("nav.plugins")} · {preset.name} · {preset.version}</p>}
    {prior && <p role="status" className="text-warning">{t("vendors.startPending")}</p>}
    <Choice label={t("vendors.startPlan")} value={plan || custom ? id : ""} change={select} disabled={locked || fromPlugin}
      placeholder={t("vendors.startChoose")} options={[
        ...choices.map(p => ({ value: p.id, label: p.name + (p.restricted ? " · " + t("vendors.startRestricted") : "") })),
        { value: "custom", label: t("vendors.startCustom") },
      ]} />
    {plan?.terms && <a href={plan.terms} rel="noopener noreferrer" target="_blank" className="inline-flex items-center gap-1 text-primary underline">
      {t("vendors.subTerms")}<ArrowUpRightIcon aria-hidden className="size-4" />
    </a>}
    {error && <PortalErrorView error={error} retry={retry} />}
    {plan?.restricted ? <p role="status" className="text-warning">{t("vendors.startBlocked")}</p> :
      (plan || custom) && (demoVersion ? <p role="status">{t("vendors.startReadOnly")}</p> :
        directory.credential_encryption !== true ? <p role="alert" className="text-warning">{t("vendors.encryptionBanner")}</p> :
          <OrganizationKey accounts={accounts} key={id + "/" + (plan?.base ?? "")} directory={directory} plan={plan} preset={preset} cancel={cancel} lock={lock} stale={!!error} />)}
    {!locked && <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-t pt-2 text-muted-foreground">
      <span>{t("vendors.startReports")}</span>
      <a href={readers} className="inline-flex min-h-11 items-center gap-1 text-primary underline">
        <ChartNoAxesColumnIcon aria-hidden className="size-4" />{t("plugins.browse")}
      </a>
    </div>}
  </div>
}

type Props = { preset?: ReturnType<typeof selectedPreset>; accounts: Account[]; directory: Directory; plan?: Plan; cancel: () => void; lock: (value: boolean) => void; stale: boolean }

function OrganizationKey({ preset, accounts, directory, plan, cancel, lock, stale }: Props) {
  const { t } = useI18n()
  const key = React.useRef<HTMLInputElement>(null)
  const pending = React.useRef(false)
  const [address, setAddress] = React.useState("")
  const [storageError, setStorageError] = React.useState(false)
  const [protocol, setProtocol] = React.useState("openai-chat")
  const [aliases, setAliases] = React.useState(new Map<string, string>())
  const [models, edit] = React.useState("")
  const [valid, setValid] = React.useState<boolean>()
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const [saved, setSaved] = React.useState<Account>()
  const base = plan?.base ?? address.trim()
  const target = !!plan || customPlanURL(directory.presets, base, protocol)
  const chosen = planModels(models)
  const conflict = nameConflict(error)
  const { rename, targets } = modelNames(chosen, accounts, aliases, conflict)
  const unconfirmed = !!error && (!(error instanceof AccountSaveError) || !error.rejected || error.status === 409 && !conflict)
  const disabled = stale || !target || !valid || !chosen.length || targets.size !== chosen.length || busy || !!saved || unconfirmed

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending.current || disabled || !key.current || !planKey(key.current.value.trim())) return
    const form = new FormData(event.currentTarget)
    const name = String(form.get("name") ?? "").trim() || plan?.name || new URL(base).hostname
    const ticket = reserveDraft()
    if (!ticket) { setStorageError(true); return }
    const { id } = ticket
    setStorageError(false)
    pending.current = true
    setBusy(true)
    lock(true)
    setError(undefined)
    let staged: Account | undefined
    try {
      // Stage disabled, then prepare the exact revision for the normal
      // subscription review. No discovery, publish, probes or group grants.
      staged = await stageSubscription(id, {
        name, provider: plan?.provider, base_url: base, credential_env: "", proxy: "system", icon: "",
        default_groups: [], auto_sync: false, weight: 1, billing_mode: "subscription_quota",
      }, key.current.value.trim(), targets, protocol, preset)
      if (!key.current) return
      key.current.value = ""
      setSaved(staged)
      if (!readyForReview(staged, targets, protocol) || staged.base_url.replace(/\/+$/, "") !== base.replace(/\/+$/, "")) return
      const account = await saveRoutes(staged, staged.deployments.map(d => ({ ...d, enabled: true })), true)
      if (!key.current) return
      if (account.subscription?.state !== "none" || account.subscription.restricted || !account.deployments.every(d => d.enabled)) return
      const params = new URLSearchParams({ subscriptions: "access", account: account.id, [distributionField(account.id)]: "review" })
      clearDraft(id)
      window.location.replace("/vendors?" + params)
    } catch (err) {
      setError(err)
      if (!staged && rejectedDraft(ticket, err)) lock(false)
    } finally {
      pending.current = false
      setBusy(false)
    }
  }

  return <form onSubmit={submit} className="space-y-4" autoComplete="off" data-testid="subscription-start">
    <fieldset disabled={busy || !!saved || unconfirmed} className="min-w-0 space-y-4">
      {!plan && <Choice label={t("vendors.protocol")} value={protocol} change={next => {
        setProtocol(next)
        if (key.current) key.current.value = ""
        setValid(undefined)
      }} options={directory.protocols.map(p => ({ value: p.id, label: p.name }))} />}
      {plan ? <p className="text-muted-foreground wrap-anywhere">{t("vendors.startEndpoint")} · {base}</p> :
        <label className={field}>{t("vendors.startEndpoint")}
          <Input type="url" value={address} placeholder="https://…" onChange={e => {
            setAddress(e.target.value)
            if (key.current) key.current.value = ""
            setValid(undefined)
          }} />
        </label>}
      {!target && base && (planAt(directory.presets, base) ?
        <a href={planLink(directory.presets, base)} className="text-primary underline">{t("vendors.startMatched")}</a> :
        <p role="alert" className="text-warning">{t("vendors.startAddress")}</p>)}
      <label className={field}>
        <span className="inline-flex items-center gap-1"><KeyRoundIcon className="size-4" aria-hidden />{t("vendors.startKey")}</span>
        <Input ref={key} disabled={!target} type="password" required autoComplete="new-password" placeholder={t("vendors.startKeyHint")}
          onChange={e => setValid(planKey(e.target.value.trim()))} />
      </label>
      {valid === false && <p role="alert" className="text-warning">{t("vendors.startKeyHint")}</p>}
      <label className={field}>{t("vendors.startModels")}{plan && " · OpenAI Chat"}
        <Input required value={models} placeholder={t("vendors.startModelHint")} onChange={e => edit(e.target.value)} />
      </label>
      {models && !chosen.length && <p role="alert" className="text-warning">{t("vendors.startModelHint")}</p>}
      {rename.length > 0 && <p className="text-warning">{t("vendors.startConflict")}</p>}
      {rename.map(model => <label key={model} className={field + " wrap-anywhere"}>{t("vendors.startAlias", model)}
        <Input value={aliases.get(model) ?? ""} maxLength={128} required aria-invalid={aliases.has(model) && !targets.has(model)}
          placeholder={t("vendors.startAliasHint")} onChange={e => setAliases(new Map(aliases).set(model, e.target.value))} />
      </label>)}
      <details>
        <summary className="cursor-pointer py-2 text-muted-foreground">{t("vendors.startName")}</summary>
        <Input name="name" aria-label={t("vendors.startName")} maxLength={120} placeholder={plan?.name} />
      </details>
    </fieldset>
    <p className="text-muted-foreground">{t("vendors.startReview")}</p>
    {storageError && <p role="alert">{t("vendors.startStorage")}</p>}
    {error != null && !conflict && <PortalErrorView error={error} message={error instanceof AccountSaveError ? t(error.messageKey) : undefined} />}
    {saved && !busy && <p role="status">{t("vendors.startPartial")}</p>}
    <div className="flex flex-wrap gap-2">
      {saved && !busy ? <Button asChild><a href={"/vendors/" + encodeURIComponent(saved.id) + "?subscriptions=access"}
        onClick={() => clearDraft(saved.id)}>{t("vendors.startOpen")}</a></Button> :
        unconfirmed ? <Button type="button" onClick={() => window.location.reload()}>{t("vendors.startCheck")}</Button> :
        <Button type="submit" disabled={disabled}>{t(busy ? "shell.loading" : "vendors.startSave")}</Button>}
      <Button type="button" variant="outline" onClick={cancel} disabled={busy}>{t("vendors.cancel")}</Button>
    </div>
  </form>
}
