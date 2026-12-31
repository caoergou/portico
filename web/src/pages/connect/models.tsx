import * as React from "react"
import { AudioLines, Boxes, Brain, Braces, Check, ChevronRight, CircleHelp, FileText, Image, Minus, Video, Wrench } from "lucide-react"
import { CopyName } from "@/components/copy-id"
import { Heading } from "@/components/heading"
import { Pager, PortalEmpty, SearchBox } from "@/components/portal"
import { neighbors, SidePanel, usePanelRows, type Panel } from "@/components/side-panel"
import { Button } from "@/components/ui/button"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { pageValue, useListQuery } from "@/lib/list-query"
import { useTime } from "@/lib/time-zone"
import { useDebounced } from "@/lib/portal"
import { artwork, tokens } from "../models/data"
import { inputOnly, listPrice, pricePair } from "@/lib/model-price"
import { unitPrice } from "../usage/data"
import { Trial } from "./actions"
import { requestableModelName, requestableModels, type Account, type Directory, type MemberRequest, type Model } from "./data"
import { RequestableModels } from "./requestable"
import { VideoDetails, acceptsVideo } from "./video"

function ModelMark({ model, show }: { model: Model; show: boolean }) {
  const src = show && artwork({ public_model: model.id, family: model.family, canonical_model_id: model.canonical_model_id })
  if (!src) return <Boxes aria-hidden className="size-4 shrink-0 text-muted-foreground" />
  const monochrome = /(openai|grok|kimi)\.svg$/.test(src)
  return <img alt="" src={src} width={16} height={16} className={monochrome ? "shrink-0 dark:invert" : "shrink-0"} />
}

function Retired() {
  const { t } = useI18n()
  return <span className="rounded border px-1.5 py-0.5 text-xs font-normal text-muted-foreground">{t("vendors.retired")}</span>
}

const icons = { tool_call: Wrench, reasoning: Brain, image: Image, video: Video, audio: AudioLines, pdf: FileText, structured_output: Braces }
const fields = Object.keys(icons) as (keyof typeof icons)[]

const capabilitiesOf = (model: Model) => {
  const input = model.modalities?.input
  return { ...model, image: input?.includes("image"), video: model.video?.accepted, audio: input?.includes("audio"),
    pdf: input?.some(m => m === "pdf" || m === "file") }
}
const reads = ["image", "video", "audio", "pdf"] as const
const does = ["tool_call", "reasoning", "structured_output"] as const

// What the model can do, in words: what it reads tells the models of a list apart, so it comes first.
function useAbilities() {
  const { t, locale } = useI18n()
  const list = new Intl.ListFormat(locale, { type: "conjunction" })
  return (model: Model) => {
    const features = capabilitiesOf(model)
    const inputs = reads.filter(key => features[key] === true)
    return {
      reads: inputs.length ? t("connect.reads", list.format(inputs.map(key => t(`connect.reads_${key}`)))) : "",
      does: does.filter(key => features[key] === true).map(key => t(`connect.${key}`)).join(" · "),
    }
  }
}

function Capabilities({ model }: { model: Model }) {
  const { t } = useI18n()
  const features = capabilitiesOf(model)
  return <div role="group" className="space-y-2" aria-label={t("connect.capabilities")}>
    {fields.map(key => {
      const Icon = icons[key]
      const value = features[key]
      const state = typeof value === "boolean" ? value ? "yes" : "no" : "unknown"
      const name = t(`connect.${key}`), status = t(`connect.${state}`)
      const StateIcon = state === "yes" ? Check : state === "no" ? Minus : CircleHelp
      return <div key={key} data-cap={key} data-state={state} className="flex flex-wrap items-center gap-2">
        <Icon aria-hidden className="size-4" />{name}
        <span className="ml-auto inline-flex items-center gap-1">
          <StateIcon aria-hidden className={state === "yes" ? "size-4 text-success" : "size-4 text-muted-foreground"} />{status}
        </span>
      </div>
    })}
  </div>
}

function Availability({ model }: { model: Model }) {
  const { t } = useI18n()
  const state = model.availability
  const dot = state === "ready" ? "bg-success" : state === "cooldown" ? "bg-warning" : "bg-muted-foreground"
  return <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
    <span className={`size-1.5 rounded-full ${dot}`} />{model.via_backup ? t("connect.backup") : t(`connect.${state}`)}</span>
}

const pair = (t: ReturnType<typeof useI18n>["t"], { price, model_type }: Model) => price?.input != null && price.output != null ? pricePair(t, model_type, price.input, price.output, price.currency)
  : [unitPrice(price?.input, price?.currency), unitPrice(price?.output, price?.currency)].join(" / ")
// Where the label stands beside the amount, it names what the amount is for.
const labeled = (t: ReturnType<typeof useI18n>["t"], model: Model) => model.price?.input != null && inputOnly(model.model_type, model.price.output)
  ? [t("connect.inputPrice"), unitPrice(model.price.input, model.price.currency)] : [t("connect.prices"), pair(t, model)]
const count = (n: number | undefined, locale: string, compact = false) =>
  n && Number.isFinite(n) && n > 0 ? compact ? tokens(n) : n.toLocaleString(locale) : "—"

function Rates({ price, type }: { price: Model["price"]; type?: string }) {
  const { t, locale } = useI18n()
  const noOutput = price != null && inputOnly(type, price.output)
  return <>
    {price?.official && <p data-official-price="" className="text-xs text-muted-foreground">{price.list ? listPrice(t, locale, price.list) : t("connect.officialPrice")}</p>}
    <dl className="space-y-1">
    {([["input", "input"], ["output", "output"], ["cache_read", "read"], ["cache_write", "write"]] as const).filter(([field]) => field !== "output" || !noOutput).map(([field, label]) =>
      <div key={field} className="flex justify-between gap-2">
        <dt className="text-muted-foreground">{t(`usage.${label}`)}</dt>
        <dd>{unitPrice(price?.[field], price?.currency)}</dd>
      </div>)}
    </dl>
  </>
}

type CatalogProps = {
  capabilities?: Account["capabilities"]
  requests?: MemberRequest[]
  onRequested?: (capabilityId: string, reason: string) => void
  onRun: () => void
  /** Whether the trial form holds edited text that closing the panel would lose. */
  onTrial?: (draft: boolean) => void
}

export function ModelName({ model, show }: { model: Model; show: boolean }) {
  return <span className="flex min-w-0 items-center gap-2 font-mono">
    <ModelMark model={model} show={show} /><span className="min-w-0 select-all">{model.id}</span>
  </span>
}

export function ModelDetails({ model, show, capabilities, onRun, missing, alternatives = [], onSelect, onTrial }: CatalogProps & { model: Model; show: boolean; missing?: boolean; alternatives?: Model[]; onSelect?: (id: string) => void }) {
  const { t, locale } = useI18n()
  const time = useTime()
  const until = model.cooldown_until && Date.parse(model.cooldown_until)
  return (
    <div className="space-y-5">
      <div className="space-y-1 text-muted-foreground">
        <Availability model={model} />
        {missing && <p>{t("connect.missing")}</p>}
        {model.fixed_name && <p>{t("connect.slotHint")}</p>}
      </div>
      {!missing && <>
        <dl className="grid grid-cols-3 gap-2">
          {[[t("connect.context"), count(model.context, locale)], [t("connect.max_output"), count(model.max_output, locale)],
            labeled(t, model)].map(([label, value]) =>
            <div key={label} className="space-y-1"><dt className="text-xs text-muted-foreground">{label}</dt><dd className="font-semibold">{value}</dd></div>)}
        </dl>
        {model.availability === "cooldown" && typeof until === "number" && Number.isFinite(until) &&
          <p>{t("connect.resumes", time.minute(until))}</p>}
        {typeof model.data_leaves_region === "boolean" &&
          <p className={model.data_leaves_region ? "text-warning" : "text-muted-foreground"}>{t(model.data_leaves_region ? "connect.outside" : "connect.inside")}</p>}
        {model.availability === "ready" && <Button asChild>
          <a href={"/connect/tools?" + new URLSearchParams({ model: model.id })}>{t("nav.member-connect")}</a>
        </Button>}
        <section className="grid gap-x-10 gap-y-5 border-t pt-3 md:grid-cols-2">
          <div className="space-y-3">
            <Heading level={3}>{t("connect.capabilities")}</Heading>
            <Capabilities model={model} />
          </div>
          <div className="space-y-3">
            <Heading level={3}>{t("connect.pricing")}</Heading>
            <Rates price={model.price} type={model.model_type} />
            {show && model.prices_by_provider?.map(item => <div key={item.provider} className="space-y-2 border-t pt-3">
              <Heading level={4}>{item.provider}</Heading><Rates price={item.price} type={model.model_type} />
            </div>)}
          </div>
        </section>
        {/* With no verdict the capabilities row already says "Unknown", as for audio. */}
        {model.video && <VideoDetails model={model} alternatives={alternatives} onSelect={onSelect} />}
      </>}
      <Trial model={model} missing={missing} capabilities={capabilities} onRun={onRun} onDraft={onTrial} />
    </div>
  )
}

// initial: a model named in the address, for example by a request that failed.
export function Models({ directory, capabilities, requests, onRequested, onRun, initial = "", panel, onTrial }: CatalogProps & { directory: Directory; initial?: string; panel?: Panel }) {
  const { t, locale } = useI18n()
  const { params, page: requested, write } = useListQuery("/connect")
  const query = params.get("q") ?? initial
  const value = useDebounced(query.trim().toLowerCase())
  const abilities = useAbilities()
  const [local, setLocal] = React.useState("")
  const control = panel ?? { id: local, select: setLocal }
  const selected = control.id
  const entitledIds = React.useMemo(() => new Set(directory.models.map(m => m.id)), [directory.models])
  const videoAlternatives = React.useMemo(() => directory.models.filter(m => m.availability === "ready" && acceptsVideo(m)), [directory.models])
  const allRequestable = React.useMemo(() => requestableModels(capabilities, entitledIds), [capabilities, entitledIds])
  const matchedRequestable = React.useMemo(
    () => (value ? allRequestable.filter(c => requestableModelName(c).toLowerCase().includes(value)) : allRequestable),
    [allRequestable, value],
  )
  const filtered = directory.models
    .filter(m => m.id.toLowerCase().includes(value))
    .sort((a, b) => Number(b.fixed_name === true) - Number(a.fixed_name === true))
  const available = filtered.filter(m => m.availability === "ready").length
  const page = Math.min(requested, Math.max(0, Math.ceil(filtered.length / 50) - 1))
  const rows = filtered.slice(page * 50, (page + 1) * 50)
  // Refreshing after a trial may remove the fixed name. Keep its receipt open
  // without retaining any of the withdrawn model's capabilities or actions.
  const selectedModel = directory.models.find(m => m.id === selected)
  const current: Model | undefined = selectedModel ?? (selected ? { id: selected, name: selected, availability: "disabled" } : undefined)
  const ids = rows.map(m => m.id)
  const opener = usePanelRows(ids, control)
  if (!current && !directory.models.length && !allRequestable.length) return <PortalEmpty title={t("connect.no_models")} />
  return (
    <>
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <SearchBox label={t("connect.search")} value={query} onChange={q => write({ q, model: "", page: "" })} />
        <span className="text-xs text-muted-foreground tabular-nums">{t("connect.available", available, filtered.length)}</span>
      </div>
      {!rows.length ? (!matchedRequestable.length ? <PortalEmpty title={t("connect.no_matches")} /> : null) : <Table className="table-fixed tabular-nums">
        <TableHeader><TableRow>
          <TableHead>{t("usage.model")}</TableHead>
          <TableHead className="hidden lg:table-cell">{t("connect.capabilities")}</TableHead>
          <TableHead className="hidden w-24 text-right lg:table-cell">{t("connect.context")}</TableHead>
          <TableHead className="hidden w-48 text-right lg:table-cell">{t("connect.prices")}</TableHead>
        </TableRow></TableHeader>
        <TableBody>{rows.map(m => {
          const able = abilities(m)
          return <TableRow key={m.id} className="relative" data-model={m.id}>
          <TableCell className="p-0">
            <div data-row-main="" className="grid grid-cols-1 gap-1 py-3 max-md:pt-1">
              <div className="flex items-center justify-between gap-2">
                <CopyName name={m.id} after={m.retired && <Retired />}>
                  {/* The whole row takes the touch, so the name itself keeps the height of its text. */}
                  <Button variant="ghost" className="h-auto min-w-0 shrink justify-start gap-2 rounded-sm border-0 p-0 text-left max-sm:min-h-0! after:absolute after:inset-0 hover:bg-transparent dark:hover:bg-transparent"
                    {...opener.row(m.id)}>
                    <ModelMark model={m} show={directory.show_providers === true} /><code data-row-title="" className="min-w-0 wrap-anywhere whitespace-normal">{m.id}</code>
                  </Button>
                </CopyName>
                <ChevronRight aria-hidden className="size-4 shrink-0 text-muted-foreground lg:hidden" />
              </div>
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1 whitespace-normal">
                <Availability model={m} />
                {m.fixed_name && <span className="text-xs text-muted-foreground md:border-l md:pl-2">{t("connect.fixedName")}</span>}
              </div>
              {(able.reads || able.does) && <p className="text-xs whitespace-normal text-muted-foreground lg:hidden">
                {[able.reads, able.does].filter(Boolean).join(" · ")}
              </p>}
              <p className="text-xs whitespace-normal lg:hidden">
                <span className="text-muted-foreground">{t("connect.context")} {count(m.context, locale, true)} · </span>{labeled(t, m).reverse().join(" · ")}
              </p>
            </div>
          </TableCell>
          <TableCell className="hidden text-xs whitespace-normal lg:table-cell">
            {able.reads && <p>{able.reads}</p>}
            {able.does && <p className="text-muted-foreground">{able.does}</p>}
          </TableCell>
          <TableCell className="hidden text-right text-xs lg:table-cell" title={count(m.context, locale)}>{count(m.context, locale, true)}</TableCell>
          <TableCell className="hidden text-right text-xs whitespace-normal lg:table-cell">
            <div className="flex items-center justify-end gap-2">
              <span>{pair(t, m)}</span>
              <ChevronRight className="size-4 shrink-0 text-muted-foreground" />
            </div>
          </TableCell>
        </TableRow>
        })}</TableBody>
      </Table>}
      <Pager page={page} total={filtered.length} size={50} onPage={next => write({ page: pageValue(next) })} />
      <SidePanel panel={control} kind="record" title={current && <ModelName model={current} show={directory.show_providers === true} />} description={selected}
        around={selectedModel && (title => <CopyName key={selected} name={selected} after={selectedModel.retired && <Retired />}>{title}</CopyName>)}
        returnFocus={id => opener.find(id) ?? document.getElementById("my-models")}
        navigation={neighbors(ids, selected, t("connect.prev"), t("connect.next"))}>
        {current && <ModelDetails model={current} missing={!selectedModel} show={directory.show_providers === true} capabilities={capabilities} alternatives={videoAlternatives} onSelect={control.select} onRun={onRun} onTrial={onTrial} />}
      </SidePanel>
      <RequestableModels
        items={matchedRequestable}
        showProviders={directory.show_providers === true}
        requests={requests}
        onRequested={onRequested}
      />
    </>
  )
}
