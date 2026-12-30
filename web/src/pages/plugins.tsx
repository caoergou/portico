import * as React from "react"
import { Building2, FileCode2, Puzzle } from "lucide-react"
import { CopyID } from "@/components/copy-id"
import { ListFilters } from "@/components/filters"
import { Heading } from "@/components/heading"
import { PortalEmpty, PortalErrorView, PortalLoading, PortalPage, SearchBox, useSearchReset } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { PortalError, portalJSON, useLastGood, usePortal } from "@/lib/portal"
import { previewPlugin, PreviewRow, usePreview } from "./plugin-preview"
import { inventory, pluginFilter, pluginMatches, validCatalog, types, type Catalog, type Change, type Entry } from "./plugin-catalog"
import type { PageProps } from "@/pages"
import { Confirm } from "./models/removal-warning"

const path = "/admin/api/extensions"
export default function PluginsPage({ hash }: PageProps) {
  // Query-only navigation must reset the exact linked reader.
  const search = hash.split("?")[1] ?? ""
  return <PluginInventory key={search} search={search} />
}

function PluginInventory({ search }: { search: string }) {
  const { t } = useI18n()
  const read = usePortal<Catalog>(path, 0, validCatalog)
  const { error, reload, loading } = read
  const data = useLastGood(read)
  // Opening a paused report names one reader. Do not suggest a different
  // plugin with a similar name when the requested entry has disappeared.
  const linked = new URLSearchParams(search).get("plugin")
  const [query, setQuery] = React.useState(linked ?? "")
  const [filter, setFilter] = React.useState(() => pluginFilter(search))
  const [only, setOnly] = React.useState(false)
  const { searchRef, clear } = useSearchReset(() => {
    setOnly(false)
    setQuery("")
    setFilter(pluginFilter(""))
  })
  const [busy, setBusy] = React.useState(false)
  const [failure, setFailure] = React.useState<Error>()
  const preview = usePreview(data?.demo === true)
  const exactLink = !!linked && query === linked
  const filtered = only || !!filter.kind || !!query.trim() || exactLink
  const showPreview = data?.demo === true && (!exactLink || previewPlugin.id === linked) &&
    (!only || preview.state !== "available") &&
    pluginMatches({ ...previewPlugin, name: t("plugins.sampleName") }, filter, query, t("plugins.provider"), t("plugins.subscription"))
  const rows = data ? inventory(data) : []
  const matches = rows.filter(row => (!exactLink || row.id === linked) && (!only || row.installed || row.fromFile) &&
    pluginMatches(row, filter, query, t(types[row.kind]), row.subtype === "subscription" ? t("plugins.subscription") : ""))
  async function change(input: Change) {
    if (!data || data.demo) return
    setBusy(true)
    setFailure(undefined)
    try {
      await portalJSON(path, { method: "PUT", body: { ...input, revision: data.revision } })
      reload()
    } catch (e) {
      setFailure(e instanceof Error ? e : new PortalError(0, ""))
    } finally { setBusy(false) }
  }
  const refresh = () => { setFailure(undefined); reload() }
  return <PortalPage title={t("nav.plugins")} testId="plugins-page"
    refresh={{ busy: busy || loading, onClick: refresh }}>
    <div className="space-y-4 text-sm">
      {error ? <PortalErrorView error={error} retry={refresh} /> : !data ? <PortalLoading /> : <>
        <ListFilters
          search={<SearchBox fill inputRef={searchRef} value={query} onChange={setQuery} label={t("plugins.find")} />}
          fields={[{ id: "kind", kind: "choice", label: t("plugins.types"), value: filter.kind,
            options: Object.entries(types).filter(([k]) => k === "provider" || rows.some(row => row.kind === k)).map(([value, label]) => ({ value, label: t(label) })) },
          ...(filter.kind === "provider" ? [{ id: "subtype", kind: "choice" as const, label: t("plugins.subtype"), value: filter.subtype,
            options: [{ value: "subscription", label: t("plugins.subscription") }] }] : []),
          { id: "installed", kind: "flag", label: t("plugins.installed"), value: only ? "1" : "", on: t("plugins.installed") }]}
          change={(id, value) => {
            if (id === "kind") setFilter({ kind: value, subtype: "" })
            else if (id === "subtype") setFilter({ ...filter, subtype: value })
            else setOnly(!!value)
          }} clear={() => { setFilter(pluginFilter("")); setOnly(false) }}
        />
        {data.demo ? <p className="text-muted-foreground">{t("plugins.sampleScope")}</p> : data.unavailable ? <p role="alert" className="text-warning">{t(
          data.catalog.load_error === "invalid_public_key" ? "plugins.badKey" :
          data.catalog.load_error === "directory_unreadable" ? "plugins.dirUnreadable" : "vendors.plugFailed"
        )}</p> :
          !data.catalog.configured ? (!matches.length && !query.trim() && !only && <p className="text-balance text-muted-foreground">{t("vendors.plugSetup")}</p>) :
          !data.catalog.offers.length && !data.catalog.unreadable && !data.catalog.bad_signature && !data.catalog.rejected && <p className="text-muted-foreground">{t("plugins.dirEmpty")}</p>}
        {!!data.catalog.unreadable && <p role="alert" className="text-warning">{t("plugins.unreadable", data.catalog.unreadable)}</p>}
        {!!data.catalog.bad_signature && <p role="alert" className="text-warning">{t("plugins.badSig", data.catalog.bad_signature)}</p>}
        {!!data.catalog.rejected && <p role="alert" className="text-warning">{t("plugins.invalidManifest", data.catalog.rejected)}</p>}
        {failure && <PortalErrorView error={failure} retry={refresh} />}
        {!matches.length && !showPreview ? filtered && <PortalEmpty title={t("plugins.empty")}>
          <Button variant="outline" onClick={clear}>{t("plugins.clear")}</Button>
        </PortalEmpty> : <div className="divide-y border-y">
          {showPreview && <PreviewRow preview={preview} />}
          {matches.map(row => <PluginRow key={[row.fromFile, row.id, row.offer?.origin, row.offer?.digest, row.replacement?.origin, row.replacement?.digest, row.impact?.preview, data.revision].join("/")} row={row}
            bindings={data.bindings[row.id] ?? 0} busy={busy || loading} change={change} />)}
        </div>}
      </>}
    </div>
  </PortalPage>
}

function PluginRow({ row, bindings, busy, change }: { row: Entry; bindings: number; busy: boolean; change: (input: Change) => void }) {
  const { t } = useI18n()
  const [risk, setRisk] = React.useState(false)
  const [confirm, setConfirm] = React.useState<"disable" | "remove">()
  const { id, installed, impact, replacement, fromFile } = row
  const legacy = installed?.kind === "subscription"
  const offer = row.offer ?? replacement
  const host = offer?.host_preset
  const inference = !!host || installed?.permission === "inference"
  const linked = impact?.connections.length ?? 0
  const previous = installed?.declaration
  const version = installed?.version ?? offer?.version
  const Icon = row.kind === "provider" ? Building2 : fromFile ? FileCode2 : Puzzle
  const status = fromFile ? t("plugins.file") : !installed ? t("plugins.available") :
    t(!row.offer ? "plugins.unavailable" : installed.enabled ? "plugins.on" : "plugins.off")
  const reports = "/vendors?subscriptions=usage&reports=" + encodeURIComponent(id)
  return <div className="flex min-w-0 gap-3 py-4 wrap-anywhere">
    <Icon aria-hidden className="mt-1 size-5 shrink-0 text-muted-foreground" />
    <div className="min-w-0 flex-1 space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Heading level={2}>{row.name || id}{version && <span className="ms-2 text-sm font-normal text-muted-foreground">{version}</span>}</Heading>
        <span className="text-muted-foreground">{status}</span>
      </div>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-muted-foreground">
        <span>{t(types[row.kind])}{row.subtype === "subscription" && <> · {t("plugins.subscription")}</>}</span>
        {(offer || installed) && <span className="rounded-md bg-muted px-2 py-0.5 text-xs text-foreground">{t(inference ? "plugins.call" : "vendors.plugRead")}</span>}
      </div>
      {installed && inference && !row.offer && <p className="text-warning">{t("plugins.stale")}</p>}
      {installed && !inference && (!row.offer || (!installed.enabled && bindings > 0)) && <div className="space-y-1">
        {bindings > 0 && <p className="text-warning">{t("vendors.plugPinReports")}</p>}
        {legacy ? <p>{t("plugins.legacyCleanup")}</p> : !row.offer && !replacement && <p>{t("vendors.plugPin")}</p>}
        {!legacy && !replacement && !installed.enabled && <p>{t("vendors.plugPinEnable")} <strong>{t("plugins.more")}</strong> → <strong>{t("plugins.enable")}</strong></p>}
      </div>}
      {linked > 0 && <div className="space-y-1">
        <span>{t("plugins.affected", linked)}</span>
        <ul className="flex flex-wrap gap-2">
          {impact?.connections.map(c => <li key={c.id}>
            <a className="inline-flex min-h-11 items-center text-primary underline" href={"/vendors?subscriptions=access&account=" + encodeURIComponent(c.id)}>{c.name} · {c.id}</a>
          </li>)}
        </ul>
        <p className="text-muted-foreground">{t("plugins.revokeFirst")}</p>
      </div>}
      {!fromFile && <>
        {installed?.enabled && row.offer && host && <a className="inline-flex min-h-11 items-center text-primary underline"
          href={"/vendors/new/subscription?" + new URLSearchParams({
            plan: host.plan, plugin: id, activation: String(installed.activation),
          })}>{t("plugins.connectPlan")}</a>}
        {!inference && installed && (!!bindings || row.offer && installed.enabled) && <a className="inline-flex items-center text-primary underline max-md:min-h-11" href={reports}>
          {t(bindings ? "plugins.manage" : "plugins.use")}
        </a>}
        <details className="space-y-3">
          <summary className="cursor-pointer py-2 font-medium text-primary">{replacement ? t("plugins.reviewChange", replacement.version) : t(installed ? "plugins.more" : "plugins.review")}</summary>
          {replacement && previous && installed && <div className="space-y-1 border-s-2 ps-3">
            <p>{installed.name} · {installed.version} → {replacement.name} · {replacement.version}</p>
            <p>{t("plugins.previous")} · {previous.regions.join(", ")} · {previous.capabilities.inference?.preset ?? previous.capabilities["usage.read"]?.source}</p>
            <p>{previous.terms} · {previous.reviewed}</p>
            {inference && <p className="text-warning">{t("plugins.reapprove")}</p>}
          </div>}
          {offer && <>
            <p>{offer.publisher} · {t("plugins.signed")}</p>
            <p>{offer.vendor} · {offer.product} · {offer.regions.map(region => region === "standalone" ? t("plugins.standalone") :
              region === "china" ? t("vendors.regionLabel.china") : region === "global" ? t("vendors.regionLabel.global") : region).join(", ")}</p>
            {host ? <p>{host.protocol} · <code>{host.endpoint}</code></p> :
              <p>{t("vendors.plugReadMore")} · {t(offer.capabilities["usage.read"]?.source === "api" ? "vendors.plugAPI" : "vendors.plugExport")}</p>}
            <a href={offer.terms} target="_blank" rel="noopener noreferrer" className="underline">{t("vendors.subTerms")} · {offer.reviewed}</a>
            <Heading level={3}>{t("plugins.access")}</Heading>
            <p>{t(inference ? "plugins.callScope" : "plugins.read")}</p>
            <p className="text-muted-foreground">{t(inference ? "plugins.callRisk" : "vendors.plugInfo")}</p>
            {installed?.enabled && host && !replacement && <details>
              <summary className="cursor-pointer py-2">{t("plugins.binding")}</summary>
              <p>{t("plugins.bindingHint")}</p>
              <CopyID id={JSON.stringify({ provider_plugin: {
                id, origin: installed.origin, digest: installed.digest, activation: installed.activation, version: installed.version,
              } })} />
            </details>}
          </>}
          <details className="space-y-2 text-xs text-muted-foreground">
            <summary className="cursor-pointer py-2">{t("plugins.verification")}</summary>
            <p><code>{id}</code></p>
            <p>{t("plugins.origin")} · <code>{installed?.origin ?? offer?.origin}</code></p>
            <p>{t("plugins.hash")} · <code>{installed?.digest ?? offer?.digest}</code></p>
            {replacement && <p>{replacement.version} · <code>{replacement.digest}</code></p>}
          </details>
          {offer && (!installed?.enabled || replacement) && !(replacement && bindings) && <>
            <label className="flex min-h-11 items-center gap-2">
              <input type="checkbox" className="size-4 shrink-0 accent-primary" disabled={busy} checked={risk} onChange={e => setRisk(e.target.checked)} />
              {t(inference ? "plugins.confirmCall" : "vendors.plugReview")}
            </label>
            <Button disabled={!risk || busy} onClick={() => change({
              action: replacement ? "replace" : installed ? "enable" : "install", plugin: id, digest: offer.digest,
              previous: replacement ? installed?.digest : undefined, preview: impact?.preview, origin: offer.origin, acknowledge_risk: risk,
            })}>{replacement ? t("plugins.replace", replacement.version) : t(installed ? "plugins.enable" : "vendors.plugInstall")}</Button>
          </>}
          {installed && <>
            {bindings > 0 && <p>{t("plugins.linked", bindings)}</p>}
            {confirm ? <Confirm autoFocus label={t(confirm === "remove" ? "vendors.plugRemove" : "plugins.disable")} busy={busy}
              cancel={() => setConfirm(undefined)} run={() => change({ action: confirm, plugin: id, digest: installed.digest, preview: impact?.preview })}>
              {t(confirm === "remove" ? "vendors.plugRemoveAsk" : inference ? "plugins.stopCall" : "plugins.pause")}
            </Confirm> : <div className="flex flex-wrap gap-2">
              {installed.enabled && !legacy && <Button variant="outline" disabled={busy} onClick={() => setConfirm("disable")}>{t("plugins.disable")}</Button>}
              {!bindings && !linked && <Button variant="outline" disabled={busy} onClick={() => setConfirm("remove")}>{t("vendors.plugRemove")}</Button>}
            </div>}
          </>}
        </details>
      </>}
    </div>
  </div>
}
