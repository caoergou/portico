import * as React from "react"
import { cn } from "cn"
import { Boxes, Check } from "lucide-react"
import { Heading } from "@/components/heading"
import { PortalErrorView } from "@/components/portal"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { PortalError, responseError, portalFetch } from "@/lib/portal"
import { artwork } from "../models/data"
import {
  protocols,
  REASON_PRESET_KEYS,
  requestableModelName,
  type Capability,
  type MemberRequest,
  type ReasonPresetKey,
} from "./data"

function pillClass(active: boolean) {
  return cn(
    "inline-flex h-7 cursor-pointer items-center rounded-full border px-2.5 text-xs font-medium transition-colors focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-hidden disabled:pointer-events-none disabled:opacity-50",
    active
      ? "border-primary bg-sidebar-accent text-foreground"
      : "border-border bg-background text-muted-foreground hover:bg-muted hover:text-foreground",
  )
}

function RequestableMark({ name, show }: { name: string; show: boolean }) {
  const src = show && artwork({ public_model: name })
  if (!src) return <Boxes aria-hidden className="size-4 shrink-0 text-muted-foreground" />
  const monochrome = /(openai|grok|kimi)\.svg$/.test(src)
  return <img alt="" src={src} width={16} height={16} className={monochrome ? "shrink-0 dark:invert" : "shrink-0"} />
}

function RequestableRow({
  item,
  showProviders,
  pendingReason,
  isPending,
  expanded,
  onToggle,
  onClose,
  onSubmitted,
}: {
  item: Capability
  showProviders: boolean
  pendingReason?: string
  isPending: boolean
  expanded: boolean
  onToggle: () => void
  onClose: () => void
  onSubmitted: (capabilityId: string, reason: string) => void
}) {
  const { t } = useI18n()
  const panelId = React.useId()
  const modelName = requestableModelName(item)
  const knownProtocols = item.client_protocols?.filter(p => protocols.has(p)) ?? []
  const [mode, setMode] = React.useState<ReasonPresetKey | "custom">(REASON_PRESET_KEYS[0])
  const [custom, setCustom] = React.useState("")
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const reason = mode === "custom" ? custom.trim() : t(mode)
  const rowRef = React.useRef<HTMLLIElement>(null)
  const triggerRef = React.useRef<HTMLButtonElement>(null)
  const firstReasonRef = React.useRef<HTMLButtonElement>(null)
  const restoreFocusRef = React.useRef<"trigger" | "row" | null>(null)
  const prevExpandedRef = React.useRef(expanded)

  React.useEffect(() => {
    const wasExpanded = prevExpandedRef.current
    prevExpandedRef.current = expanded
    if (expanded && !wasExpanded) {
      firstReasonRef.current?.focus()
    } else if (!expanded && wasExpanded) {
      if (restoreFocusRef.current === "row" || isPending) {
        rowRef.current?.focus()
      } else if (restoreFocusRef.current === "trigger") {
        triggerRef.current?.focus()
      }
      restoreFocusRef.current = null
    }
  }, [expanded, isPending])

  async function submit() {
    if (busy || isPending || !reason) return
    setBusy(true)
    setError(undefined)
    try {
      const res = await portalFetch("/portal/api/requests", {
        method: "POST",
        headers: { Accept: "application/json", "Content-Type": "application/json" },
        body: JSON.stringify({ capability: item.id, reason }),
      })
      if (res.status === 200 || res.status === 201 || res.status === 409) {
        restoreFocusRef.current = "row"
        onSubmitted(item.id, reason)
        return
      }
      throw responseError(res)
    } catch (err) {
      setError(err instanceof Error ? err : new PortalError(0, ""))
    } finally {
      setBusy(false)
    }
  }

  return (
    <li
      ref={rowRef}
      tabIndex={-1}
      data-testid={"requestable-row-" + modelName}
      data-requestable-model={modelName}
      data-request-state={isPending ? "pending" : "available"}
      className="px-1 py-3 outline-hidden focus-visible:ring-2 focus-visible:ring-ring"
    >
      <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <RequestableMark name={modelName} show={showProviders} />
          <code className="min-w-0 font-mono text-sm font-medium wrap-anywhere select-all">{modelName}</code>
          {isPending ? (
            <Badge variant="success" data-testid={"requestable-status-" + modelName}>
              <Check aria-hidden />
              {t("connect.status_pending")}
            </Badge>
          ) : (
            <Badge variant="outline" data-testid={"requestable-status-" + modelName}>
              {t("connect.status_requestable")}
            </Badge>
          )}
          {knownProtocols.map(p => (
            <Badge key={p} variant="secondary" className="font-normal text-muted-foreground">
              {protocols.get(p)}
            </Badge>
          ))}
        </div>

        {isPending ? (
          <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
            {pendingReason && <span className="rounded-md bg-muted px-2 py-1 text-foreground">{pendingReason}</span>}
            <span>{t("connect.sent")}</span>
          </div>
        ) : (
          <Button
            ref={triggerRef}
            type="button"
            variant="outline"
            className="w-full shrink-0 sm:w-auto"
            data-testid={"request-trigger-" + modelName}
            aria-label={t("connect.inline_request_label", modelName)}
            aria-expanded={expanded}
            aria-controls={expanded ? panelId : undefined}
            onClick={() => {
              setError(undefined)
              onToggle()
            }}
          >
            {t("connect.inline_request")}
          </Button>
        )}
      </div>
      {!isPending && expanded && (
        <div
          id={panelId}
          data-testid={"request-panel-" + modelName}
          className="mt-2.5 flex min-w-0 flex-col gap-2 rounded-md border bg-muted/40 p-2.5"
          onKeyDown={e => {
            if (e.key === "Escape" && !busy && !e.nativeEvent?.isComposing) {
              e.stopPropagation()
              setError(undefined)
              restoreFocusRef.current = "trigger"
              onClose()
            }
          }}
        >
          <div role="group" aria-label={t("connect.reason_presets")} className="flex flex-wrap items-center gap-1.5">
            {REASON_PRESET_KEYS.map((key, index) => {
              const active = mode === key
              return (
                <button
                  ref={index === 0 ? firstReasonRef : undefined}
                  key={key}
                  type="button"
                  aria-pressed={active}
                  disabled={busy}
                  onClick={() => {
                    setMode(key)
                    setError(undefined)
                  }}
                  className={pillClass(active)}
                >
                  {t(key)}
                </button>
              )
            })}
            <button
              type="button"
              aria-pressed={mode === "custom"}
              disabled={busy}
              onClick={() => {
                setMode("custom")
                setError(undefined)
              }}
              className={pillClass(mode === "custom")}
            >
              {t("connect.reason_custom")}
            </button>
          </div>
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            {mode === "custom" && (
              <Input
                value={custom}
                disabled={busy}
                aria-label={t("connect.reason_custom")}
                placeholder={t("connect.reason_custom")}
                onChange={e => {
                  setCustom(e.target.value)
                  setError(undefined)
                }}
                onKeyDown={e => {
                  if (e.key === "Enter") {
                    e.preventDefault()
                    void submit()
                  }
                }}
                className="w-full min-w-0 sm:w-44"
              />
            )}
            <div className="ms-auto flex flex-wrap items-center gap-2">
              <Button
                type="button"
                variant="ghost"
                disabled={busy}
                onClick={() => {
                  setError(undefined)
                  restoreFocusRef.current = "trigger"
                  onClose()
                }}
              >
                {t("keys.cancel")}
              </Button>
              <Button
                type="button"
                data-testid={"inline-request-" + modelName}
                disabled={busy || !reason}
                onClick={() => {
                  void submit()
                }}
              >
                {t(busy ? "connect.inline_requesting" : "connect.inline_submit")}
              </Button>
            </div>
          </div>
        </div>
      )}
      {!!error && <PortalErrorView error={error} />}
    </li>
  )
}

export function RequestableModels({
  items,
  showProviders = false,
  requests,
  onRequested,
}: {
  items: Capability[]
  showProviders?: boolean
  requests?: MemberRequest[]
  onRequested?: (capabilityId: string, reason: string) => void
}) {
  const { t } = useI18n()
  const [submitted, setSubmitted] = React.useState<Record<string, string>>({})
  const [expandedId, setExpandedId] = React.useState<string | null>(null)
  if (!items.length) return null

  function handleSubmitted(capabilityId: string, reason: string) {
    setSubmitted(prev => ({ ...prev, [capabilityId]: reason }))
    setExpandedId(prev => (prev === capabilityId ? null : prev))
    onRequested?.(capabilityId, reason)
  }

  return (
    <section
      data-testid="requestable-models-section"
      aria-label={t("connect.requestable_models")}
      className="mt-5 space-y-2 border-t pt-4"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 pb-1">
        <div className="flex items-center gap-2">
          <Heading level={3}>{t("connect.requestable_models")}</Heading>
          <Badge variant="secondary" className="tabular-nums">
            {items.length}
          </Badge>
        </div>
        <p className="text-xs text-muted-foreground">{t("connect.requestable_hint")}</p>
      </div>
      <ul className="divide-y border-y">
        {items.map(item => {
          const modelName = requestableModelName(item)
          const matchedReq = requests?.find(
            r => r.status === "pending" && (r.capability === item.id || r.capability === "model:" + modelName),
          )
          const localReason = Object.hasOwn(submitted, item.id) ? submitted[item.id] : undefined
          const isPending = localReason !== undefined || item.request?.status === "pending" || !!matchedReq
          const pendingReason =
            localReason ?? (item.request?.status === "pending" ? item.request.reason : matchedReq?.reason)
          return (
            <RequestableRow
              key={item.id}
              item={item}
              showProviders={showProviders}
              isPending={isPending}
              pendingReason={pendingReason}
              expanded={expandedId === item.id}
              onToggle={() => setExpandedId(prev => (prev === item.id ? null : item.id))}
              onClose={() => setExpandedId(null)}
              onSubmitted={handleSubmitted}
            />
          )
        })}
      </ul>
    </section>
  )
}
