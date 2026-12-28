import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react"
import { Check, Copy } from "lucide-react"
import { copyText, useCopyFeedback } from "@/components/copy-id"
import { LocalDemoLink } from "@/components/demo-reason"
import { Heading } from "@/components/heading"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { PortalEmpty, PortalErrorView, PortalLoading } from "@/components/portal"
import { useI18n } from "@/i18n"
import { demoVersion } from "@/lib/demo-version"
import { usePortal } from "@/lib/portal"
import { readPref } from "@/lib/prefs"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { cn } from "@/lib/utils"
import { ERROR_CODES, type ErrorCodeEntry } from "./errors"
import { availableModels, endpoint, example, gateway, isLoopbackHttp, protocols, type Format, type Model } from "./examples"
import { Field, ModelField } from "./fields"
import { useSetupChoice } from "./navigation"
import { tokenize, type Kind, type Syntax } from "./highlight"

type Directory = { models: unknown }
const validModels = (data: Directory) => availableModels(data?.models) !== null
type Address = { public_url: string }
const validAddress = (data: Address) => !!gateway(data?.public_url)

export function DirectoryView({ children, showAddress = true }: { showAddress?: boolean; children: (base: string, models: Model[]) => ReactNode }) {
  const { t } = useI18n()
  const address = usePortal<Address>("/portal/api/me", 0, validAddress)
  const directory = usePortal<Directory>("/portal/api/models", 0, validModels)
  const failed = address.error ? address : directory.error ? directory : null
  if (failed) return <PortalErrorView error={failed.error} retry={failed.reload} />
  if (address.loading || directory.loading) return <PortalLoading />
  const models = availableModels(directory.data?.models) ?? []
  const base = gateway(address.data?.public_url)!
  return (
    <section data-state={models.length ? "ready" : "empty"} className="space-y-5 wrap-anywhere">
      {(showAddress || !models.length) && <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <span className="text-muted-foreground">{t("reference.base")}</span>
        <CopyValue iconOnly value={base} label={t("reference.base")} />
        <Button asChild variant="link" className="ml-auto px-0 tabular-nums"><a href="/connect">{t("reference.ready", models.length)}</a></Button>
      </div>}
      {base.startsWith("http://") && !isLoopbackHttp(base) && <p className="text-warning">{t("reference.http")}</p>}
      {!models.length && <PortalEmpty title={t("reference.empty")}>
        <Button asChild variant="outline"><a href="/connect">{t("reference.models")}</a></Button>
      </PortalEmpty>}
      {children(base, models)}
    </section>
  )
}

const tokenColor: Record<Kind, string | undefined> = {
  comment: "text-muted-foreground",
  string: "text-success",
  name: "text-chart-2",
  keyword: "text-primary",
  number: "text-warning",
  plain: undefined,
}

type CopyProps = { value: string; label: string; syntax?: Syntax; primary?: boolean; onCopy?: () => void; iconOnly?: boolean; copyButton?: ReactNode }

export { copyText }

function useCopy(value: string, onCopy?: () => void) {
  const target = useRef<HTMLElement>(null)
  const { state, copy: copyValue } = useCopyFeedback()
  const copied = state === "copied" ? true : state === "failed" ? false : undefined
  async function copy() {
    const ok = await copyValue(value, target.current)
    if (ok) onCopy?.()
  }
  return { target, copied, copy }
}

// One command in a row with its copy button. Long commands wrap instead of scrolling.
// `tabbed` joins the box to the system tabs above it.
export function CommandLine({ value, label, primary, tabbed, onCopy }: { value: string; label: string; primary?: boolean; tabbed?: boolean; onCopy?: () => void }) {
  const { t } = useI18n()
  const { target, copied, copy } = useCopy(value, onCopy)
  return (
    <div className="space-y-1">
      <div className={cn("flex min-w-0 items-center gap-2 rounded-lg bg-muted py-1.5 ps-3 pe-1.5", tabbed && "rounded-ss-none border border-input")}>
        <code ref={target} className="min-w-0 flex-1 font-mono text-xs leading-5 wrap-anywhere whitespace-pre-wrap select-all">{value}</code>
        <Button type="button" variant={primary ? "default" : "outline"} className="self-start" onClick={copy}
          title={t("reference.copy", label)} aria-label={copied ? t("reference.copied") : t("reference.copy", label)} aria-live="polite">
          {copied ? t("reference.copied") : t("reference.button")}
        </Button>
      </div>
      {copied === false && <p role="alert" className="text-xs text-warning">{t("reference.denied")}</p>}
    </div>
  )
}

export function CopyValue({ value, label, syntax, primary, onCopy, iconOnly, copyButton }: CopyProps) {
  const { t } = useI18n()
  const { target, copied, copy } = useCopy(value, onCopy)
  const action = copied ? t("reference.copied") : t("reference.copy", label)
  const button = <Button type="button" variant={primary ? "default" : iconOnly ? "ghost" : "outline"}
    size={iconOnly ? "icon" : "default"} onClick={copy}
    title={action} aria-label={action} aria-live="polite">
    {copied ? <Check /> : <Copy />}{!iconOnly && (copied ? action : t("reference.button"))}
  </Button>
  const warning = copied === false && <span role="alert" className="text-warning text-xs">{t("reference.denied")}</span>
  if (iconOnly) return (
    <div className="flex min-w-0 items-center gap-2">
      <code ref={target} className="min-w-0 font-mono wrap-anywhere select-all">{value}</code>
      {button}{warning}
    </div>
  )
  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span>{label}</span>{warning}{copyButton ?? button}
      </div>
      <pre tabIndex={0} className={"bg-muted rounded-lg p-3 font-mono text-xs leading-5 " + (syntax ? "overflow-x-auto whitespace-pre" : "wrap-anywhere whitespace-pre-wrap")}><code ref={target}>
        {syntax ? tokenize(value, syntax).map(({ text, kind }, index) => <span key={index} className={tokenColor[kind]}>{text}</span>) : value}
      </code></pre>
    </div>
  )
}

const syntaxes: Record<Format, { name: string; highlight: Syntax }> = {
  curl: { name: "cURL", highlight: "shell" },
  python: { name: "Python", highlight: "python" },
  typescript: { name: "TypeScript", highlight: "typescript" },
  powershell: { name: "PowerShell", highlight: "powershell" },
}
const formats = Object.keys(syntaxes) as Format[]

type ReferenceProps = { base: string; models: Model[]; query?: URLSearchParams }

export function Example({ base, models, query }: ReferenceProps) {
  const { t } = useI18n()
  const [modelId, setModel] = useState(query?.get("model") || models[0].id)
  const [chosen, setProtocol] = useState(query?.get("protocol"))
  const [format, setFormat] = useState<Format>(readPref("portico-example") === "python" ? "python" : "curl")
  const model = models.find((m) => m.id === modelId)
  const protocol = model?.protocols.find((p) => p === chosen) ?? model?.protocols[0]
  useSetupChoice(model?.id, protocol)
  const field = <ModelField label={t("reference.model")} models={models} selected={model}
    onChange={id => { setModel(id); setProtocol(protocol ?? chosen) }} />
  if (!model || !protocol) return <section className="space-y-3">
    <Heading level={2}>{t("reference.examples")}</Heading>
    <p role="status">{t("reference.unavailable", modelId)}</p>
    {field}
  </section>
  const { name, highlight } = syntaxes[format]
  const url = endpoint(base, protocol, model.id)
  const code = example(base, protocol, model.id, format, t("reference.prompt"))
  return (
    <section className="space-y-3">
      <Heading level={2}>{t("reference.examples")}</Heading>
      <div className="flex flex-col gap-3 lg:flex-row lg:items-end">
        {field}
        <Field label={t("reference.protocol")} value={protocol} options={model.protocols}
          display={(id) => protocols[id].name} onChange={setProtocol} />
        <div className="flex flex-col gap-1">
          <span className="text-muted-foreground">{t("reference.format")}</span>
          <ToggleGroup
            type="single"
            variant="outline"
            className="isolate max-md:w-full"
            value={format}
            onValueChange={(v) => { if (v) setFormat(v as Format) }}
            onKeyDown={(e) => selectOnArrow(e.currentTarget, formats, format, e.key, setFormat)}
            aria-label={t("reference.format")}
          >
            {formats.map((id) => (
              <ToggleGroupItem key={id} value={id} className="px-3 max-md:grow aria-checked:bg-sidebar-accent aria-checked:text-primary">
                {syntaxes[id].name}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        </div>
      </div>
      <div className="flex flex-wrap items-center gap-x-2">
        <span className="font-mono text-success">POST</span>
        <CopyValue key={url} iconOnly value={url} label={protocols[protocol].name + " " + t("reference.endpoint")} />
      </div>
      <CopyValue key={code} label={name} syntax={highlight} value={code} />
    </section>
  )
}

const lookups = [["list", "/v1/models"], ["quota", "/v1/me/limits"]] as const

function ErrorGroup({ title, hint, entries, highlight }: { title: string; hint: string; entries: readonly ErrorCodeEntry[]; highlight?: string }) {
  const { t } = useI18n()
  if (entries.length === 0) return null
  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <Heading level={3}>{title}</Heading>
        <code className="font-mono text-xs text-muted-foreground">{hint}</code>
      </div>
      <dl className="divide-y rounded-lg border">
        {entries.map((entry) => {
          const anchor = `error-${entry.code}`
          const desc = t(`reference.err.${entry.code}` as Parameters<typeof t>[0])
          const isHighlighted = highlight === entry.code
          return (
            <div
              key={entry.code}
              id={anchor}
              className={cn(
                "grid grid-cols-1 gap-x-4 gap-y-1 px-3 py-2.5 sm:grid-cols-12 sm:items-baseline",
                isHighlighted && "bg-sidebar-accent",
              )}
            >
              <dt className="flex flex-wrap items-center gap-2 sm:col-span-5">
                <span className="w-9 shrink-0 font-mono text-xs tabular-nums text-muted-foreground">{entry.status}</span>
                <a href={`#${anchor}`} aria-current={isHighlighted || undefined} className="inline-flex items-center font-mono text-xs font-medium text-foreground underline-offset-4 hover:underline">
                  {entry.code}
                </a>
                {entry.retryAfter && (
                  <Badge variant="outline" className="font-mono text-xs font-normal">{t("reference.errors_retry_after")}</Badge>
                )}
              </dt>
              <dd className="text-sm text-muted-foreground sm:col-span-7">
                <span>{desc}</span>
                {entry.link && (
                  <>
                    {" "}
                    <a href={entry.link.href} className="text-primary underline-offset-4 hover:underline">
                      {t(entry.link.labelKey)}
                    </a>
                  </>
                )}
              </dd>
            </div>
          )
        })}
      </dl>
    </div>
  )
}

function onHashChange(changed: () => void) {
  window.addEventListener("hashchange", changed)
  return () => window.removeEventListener("hashchange", changed)
}

function ErrorCatalogSection({ query }: { query?: URLSearchParams }) {
  const { t } = useI18n()
  const [filter, setFilter] = useState(query?.get("code") ?? "")
  const hash = useSyncExternalStore(onHashChange, () => window.location.hash, () => "")
  const linked = hash ? hash.replace("#error-", "") : query?.get("code")
  const codes = demoVersion ? ERROR_CODES : ERROR_CODES.filter(entry => !entry.code.startsWith("public_demo_"))
  const initial = codes.find((entry) => entry.code === linked)?.code ?? ""
  const section = useRef<HTMLElement>(null)
  // The entries appear after the page has loaded its data, too late for the browser to scroll to one.
  useEffect(() => {
    const entry = initial && section.current?.querySelector(`[id="error-${initial}"]`)
    if (!entry) return
    entry.scrollIntoView({ block: "center" })
    entry.querySelector<HTMLElement>(`[href="#error-${initial}"]`)?.focus({ preventScroll: true })
  }, [initial])
  const q = filter.trim().toLowerCase()
  const matched = codes.filter((entry) => {
    if (!q) return true
    const desc = t(`reference.err.${entry.code}` as Parameters<typeof t>[0]).toLowerCase()
    return entry.code.toLowerCase().includes(q) || String(entry.status).includes(q) || desc.includes(q)
  })
  const group = (retry: ErrorCodeEntry["retry"]) => matched.filter((e) => e.retry === retry)
  return (
    <section ref={section} className="space-y-4 border-t pt-5">
      <div className="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
        <div className="space-y-1">
          <Heading level={2}>{t("reference.errors")}</Heading>
          <p className="text-sm text-muted-foreground">{t("reference.errors_intro")}</p>
        </div>
        <Input
          type="search"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          placeholder={t("reference.errors_search")}
          aria-label={t("reference.errors_search")}
          className="sm:w-64"
        />
      </div>
      {matched.length === 0 ? (
        <p className="text-sm text-muted-foreground">{t("reference.errors_empty")}</p>
      ) : (
        <div className="space-y-5">
          <ErrorGroup title={t("reference.errors_retry")} hint={t("reference.errors_retry_hint")} entries={group("true")} highlight={initial} />
          <ErrorGroup title={t("reference.errors_depends")} hint={t("reference.errors_depends_hint")} entries={group("depends")} highlight={initial} />
          <ErrorGroup title={t("reference.errors_fix")} hint={t("reference.errors_fix_hint")} entries={group("false")} highlight={initial} />
        </div>
      )}
      <p className="text-muted-foreground">{t("reference.help")}</p>
    </section>
  )
}

export function ReferenceContent({ base, models, query }: ReferenceProps) {
  const { t } = useI18n()
  return (
    <div className="space-y-5">
      <div className="space-y-1 text-muted-foreground">
        <p>{demoVersion ? <>{t("demo.api")} <LocalDemoLink /></> : t("reference.intro")}</p>
        <p>{t("reference.auth")}</p>
      </div>
      {models.length > 0 && <Example base={base} models={models} query={query} />}
      <section className="space-y-3 border-t pt-5">
        <Heading level={2}>{t("reference.lookups")}</Heading>
        <dl className="divide-y">
          {lookups.map(([key, path]) => (
            <div key={key} className="flex flex-wrap items-center gap-x-4 py-2">
              <dt className="w-40">{t(`reference.${key}`)}</dt>
              <dd className="flex min-w-0 items-center gap-2">
                <span className="font-mono text-success">GET</span>
                <CopyValue iconOnly value={base + path} label={t(`reference.${key}`)} />
              </dd>
            </div>
          ))}
        </dl>
      </section>
      <ErrorCatalogSection query={query} />
    </div>
  )
}
