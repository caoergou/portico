import * as React from "react"
import { FolderOpen, PencilIcon, Plus, TriangleAlert } from "lucide-react"

import { PortalEmpty, PortalErrorView, PortalLoading, SearchBox } from "@/components/portal"
import { PanelFooter, SidePanel, usePanelAddress } from "@/components/side-panel"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { PortalError, portalJSON, useLastGood, usePortal } from "@/lib/portal"
import { Confirm } from "../models/removal-warning"
import { NativeSelect } from "@/components/ui/native-select"
import { providerStates } from "../status/health"
import { stateText } from "../status/verdict"
import { approvalStatus, subscriptionStates } from "./approval-status"
import { AccountDot, accountHealth } from "./account-state"
import type { Account, Directory } from "./contract"
import { Credential } from "./detail"
import { SubscriptionProviders } from "./subscription-providers"

const path = "/admin/api/account-pools"
type Pool = { id: string; name: string; account_ids: string[]; missing: number }
type Index = { revision: number; pools: Pool[] }
type Props = { accounts: Account[]; directory: Directory; refresh: () => void }

function validIndex(data: Index) {
  return Number.isSafeInteger(data.revision) && data.revision >= 0 && Array.isArray(data.pools) &&
    data.pools.every(pool => typeof pool.id === "string" && !!pool.id && typeof pool.name === "string" &&
      Array.isArray(pool.account_ids) && pool.account_ids.every(id => typeof id === "string") &&
      Number.isSafeInteger(pool.missing) && pool.missing >= 0)
}

export function usePoolFilter(id: string | null) {
  const read = usePortal<Index>(id ? path : null, 0, validIndex)
  const { error, reload } = read
  const pool = useLastGood(read)?.pools.find(p => p.id === id)
  // The last answer can be older than the pool, so only a new one says that it is gone.
  return { loading: !!id && !pool && read.loading, busy: read.loading, error, reload, pool }
}

export function AccountPools(props: Props & { onMembershipChange?: () => void }) {
  const { t } = useI18n()
  const opener = React.useRef<HTMLButtonElement>(null)
  const [dirty, setDirty] = React.useState(false)
  const [notice, setNotice] = React.useState("")
  const panel = usePanelAddress("pool", { discard: dirty ? t("vendors.poolDiscard") : undefined })
  const { data, error, reload } = usePortal<Index>(panel.id ? path : null, 0, validIndex)
  const list = panel.id === "list"
  const pool = data?.pools.find(p => p.id === panel.id)
  if (dirty && (!panel.id || list)) setDirty(false)
  const title = list ? t("vendors.pools") : panel.id === "new" ? t("vendors.poolNew") : t("vendors.poolEdit")
  return <>
    <Button variant="outline" ref={opener} aria-haspopup="dialog" aria-expanded={!!panel.id}
      onClick={() => { setNotice(""); panel.select("list") }}>
      <FolderOpen />{t("vendors.pools")}
    </Button>
    {notice && <span role="status" className="text-sm text-muted-foreground">{notice}</span>}
    <SidePanel panel={panel} kind="task" title={title} description={t("vendors.poolScope")} returnFocus={() => opener.current}>
      <div className="space-y-4 text-sm">
        <p><strong>{t("vendors.poolMode")}</strong> · {t("vendors.poolScope")}</p>
        <div className="flex items-start gap-2 rounded-lg border p-3">
          <TriangleAlert aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
          <p><strong>{t("vendors.poolRiskTitle")}</strong> {t("vendors.poolRisk")}</p>
        </div>
        {error ? <PortalErrorView error={error} retry={reload} /> : !data ? <PortalLoading /> : list ? <>
          {!data.pools.length ? <PortalEmpty title={t("vendors.poolEmpty")} description={t("vendors.poolStart")} /> :
            <ul className="divide-y">
              {data.pools.map(p => <li key={p.id} className="flex items-center gap-2">
                <a className="flex min-h-11 min-w-0 flex-1 items-center gap-3 py-3 font-medium hover:underline"
                  href={"/vendors?inPool=" + encodeURIComponent(p.id)}>
                  <span className="min-w-0 flex-1 wrap-anywhere">{p.name}</span>
                  <span className="text-xs font-normal text-muted-foreground">{t("vendors.poolCount", p.account_ids.length)}
                    {p.missing > 0 && <span className="block text-warning">{t("vendors.poolMissing", p.missing)}</span>}
                  </span>
                </a>
                <Button variant="ghost" size="icon" aria-label={t("vendors.poolEdit") + " · " + p.name}
                  title={t("vendors.poolEdit")} onClick={() => panel.select(p.id)}><PencilIcon aria-hidden /></Button>
              </li>)}
            </ul>}
          <PanelFooter><Button className="w-full" onClick={() => panel.select("new")}><Plus />{t("vendors.poolNew")}</Button></PanelFooter>
        </> : !pool && panel.id !== "new" ? <PortalEmpty title={t("vendors.poolGone")}>
          <Button variant="outline" onClick={() => panel.select("list")}>{t("vendors.pools")}</Button>
        </PortalEmpty> : <PoolEditor {...props} index={data} pool={pool} markDirty={() => setDirty(true)}
          cancel={() => panel.select("list")} reload={() => { setDirty(false); reload(); props.refresh() }}
          done={message => { setNotice(message); panel.close(); props.onMembershipChange?.() }} />}
      </div>
    </SidePanel>
  </>
}

type EditorProps = Pick<Props, "accounts" | "directory"> & {
  pool?: Pool; index: Index; markDirty: () => void; cancel: () => void; reload: () => void; done: (message: string) => void
}

function PoolEditor({ accounts, directory, pool, index, markDirty, cancel, reload, done }: EditorProps) {
  const { t } = useI18n()
  const [name, setName] = React.useState(pool?.name ?? "")
  const [selected, setSelected] = React.useState(() => new Set(pool?.account_ids))
  const [query, setQuery] = React.useState("")
  const [status, setStatus] = React.useState("")
  const [onlySelected, setOnlySelected] = React.useState(false)
  const [deleting, setDeleting] = React.useState(false)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<Error>()
  const duplicate = index.pools.some(p => p.id !== pool?.id && p.name.toLowerCase() === name.trim().toLowerCase())
  const term = query.trim().toLowerCase()
  const matching = accounts.filter(a => (!onlySelected || selected.has(a.id)) &&
    (!status || status === (accountHealth(a, directory)?.state ?? "unknown") || (a.subscription && status === "plan-" + approvalStatus(a.subscription))) &&
    [a.name, a.provider, a.id].some(value => value?.toLowerCase().includes(term)))
  const all = matching.every(a => selected.has(a.id))
  const chosen = accounts.filter(a => selected.has(a.id))
  const conflict = selected.size !== chosen.length || (error instanceof PortalError && error.status === 409)

  function choose(rows: Account[], on: boolean) {
    const next = new Set(selected)
    for (const a of rows) {
      if (on) next.add(a.id)
      else next.delete(a.id)
    }
    setSelected(next)
    markDirty()
  }

  async function save(remove = false) {
    if (busy) return
    setBusy(true)
    setError(undefined)
    const revision = index.revision
    try {
      await portalJSON(pool ? path + "/" + encodeURIComponent(pool.id) : path, {
        method: remove ? "DELETE" : pool ? "PUT" : "POST",
        body: remove ? { revision } : { revision, name: name.trim(), accounts: chosen.map(({ id, revision }) => ({ id, revision })) },
      })
      done(t(remove ? "vendors.poolDeleted" : "vendors.poolSaved"))
    } catch (e) {
      setError(e instanceof Error ? e : new PortalError(0, ""))
      setDeleting(false)
      setBusy(false)
    }
  }

  return <>
    <fieldset disabled={busy || deleting} className="min-w-0 space-y-4">
      <label className="block space-y-1">
        <span className="font-medium">{t("vendors.poolName")}</span>
        <Input autoFocus required maxLength={120} value={name} aria-invalid={duplicate}
          onChange={e => { setName(e.target.value); markDirty() }} />
      </label>
      {duplicate && <p role="alert" className="text-destructive">{t("vendors.poolDuplicate")}</p>}
      {!!selected.size && <SubscriptionProviders accounts={accounts} ids={[...selected]} />}
      {pool && pool.missing > 0 && <p className="text-warning">{t("vendors.poolCleanup", pool.missing)}</p>}
      {accounts.length ? <>
        <div className="flex flex-wrap items-center gap-2">
          <div className="min-w-0 grow basis-48"><SearchBox fill label={t("vendors.poolSearch")} value={query} onChange={setQuery} /></div>
          <NativeSelect aria-label={t("vendors.state")} value={status} onChange={e => setStatus(e.target.value)}>
            <option value="">{t("vendors.all")}</option>
            <optgroup label={t("vendors.state")}>
              {providerStates.map(state => <option key={state} value={state}>{stateText(t, state)}</option>)}
            </optgroup>
            {accounts.some(a => a.subscription) && <optgroup label={t("vendors.subAccess")}>
              {Object.entries(subscriptionStates).map(([id, label]) => <option key={id} value={"plan-" + id}>{t(label)}</option>)}
            </optgroup>}
          </NativeSelect>
        </div>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <Button variant={onlySelected ? "secondary" : "outline"} aria-pressed={onlySelected} onClick={() => setOnlySelected(!onlySelected)}>
            {t("vendors.poolSelected", selected.size)}
          </Button>
          <Button variant="ghost" disabled={!matching.length} onClick={() => choose(matching, !all)}>
            {t(all && matching.length ? "vendors.poolClear" : "vendors.poolSelect", matching.length)}
          </Button>
        </div>
        {!matching.length ? <PortalEmpty title={t("vendors.noMatch")} /> : <ul className="divide-y">
          {matching.map(a => <li key={a.id}>
            <label className="flex min-h-11 cursor-pointer items-center gap-3 py-3">
              <input type="checkbox" className="size-4 shrink-0 accent-primary" checked={selected.has(a.id)}
                onChange={e => choose([a], e.target.checked)} />
              <span className="min-w-0 flex-1 wrap-anywhere">{a.name}
                {a.subscription && <span className="block text-xs">{t("vendors.subAccess")} · {t(subscriptionStates[approvalStatus(a.subscription)])}</span>}
                <span className="block text-xs text-muted-foreground">{a.id} · <Credential account={a} /></span>
              </span>
              <AccountDot account={a} directory={directory} />
            </label>
          </li>)}
        </ul>}
      </> : <p className="text-muted-foreground">{t("vendors.poolNoAccounts")}</p>}
    </fieldset>
    <PanelFooter>
      {(error || conflict) && <PortalErrorView error={error} message={conflict ? t("vendors.poolConflict") : undefined} />}
      {conflict ? <Button variant="outline" onClick={reload}>{t("settings.discard")}</Button> :
        deleting && pool ? <Confirm label={t("vendors.poolDelete")} autoFocus busy={busy} run={() => save(true)} cancel={() => setDeleting(false)}>
          {t("vendors.poolConfirm", pool.name)}
        </Confirm> : <div className="flex flex-wrap items-center justify-end gap-2">
          {pool && <Button className="me-auto" variant="destructive" disabled={busy} onClick={() => setDeleting(true)}>{t("vendors.poolDelete")}</Button>}
          <Button variant="outline" disabled={busy} onClick={cancel}>{t("vendors.cancel")}</Button>
          <Button disabled={busy || !name.trim() || duplicate} onClick={() => save()}>{t(pool ? "vendors.save" : "vendors.poolCreate")}</Button>
        </div>}
    </PanelFooter>
  </>
}
