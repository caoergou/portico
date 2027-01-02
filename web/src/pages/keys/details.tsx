import { useLayoutEffect, useRef, useState } from "react"

import { useCopyFeedback } from "@/components/copy-id"
import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Pager, PortalEmpty, PortalErrorView, PortalLoading } from "@/components/portal"
import { useI18n } from "@/i18n"
import { portalJSON, usePortal } from "@/lib/portal"
import { CopyValue } from "../reference/blocks"
import { useWrite } from "../tools/use-write"
import { validPath } from "./data"
import { safeLink, status, type Resource, type Tool } from "./resources"

type TrialInput = { text: string; onChange: (text: string) => void }
type DetailProps = {
  item: Resource
  refresh: () => void
  onDraft: (draft: boolean) => void
}

function Access({ item, refresh, onDraft }: DetailProps) {
  const { t } = useI18n()
  const [reason, setReason] = useState("")
  const request = useWrite()
  const previous = item.request
  if (previous?.status === "pending") return <p>{typeof previous.reason === "string" && previous.reason}</p>
  return (
    <form className="space-y-3" onSubmit={(e) => {
      e.preventDefault()
      if (!reason.trim()) return
      request.run(async (signal) => {
        await portalJSON<{ status: string }>("/portal/api/requests", {
          method: "POST", body: { capability: item.id, reason: reason.trim() }, signal,
          validate: (data) => data?.status === "pending",
        })
      }, () => { onDraft(false); refresh() })
    }}>
      {previous?.status === "rejected" && <p>{t("keys.rejected")} {typeof previous.note === "string" && previous.note}</p>}
      <label className="block space-y-1">
        <span className="block">{t("keys.reason")}</span>
        <Input value={reason} onChange={(e) => { setReason(e.target.value); onDraft(!!e.target.value.trim()) }} required />
      </label>
      <Button disabled={request.pending || !reason.trim()}>{t(request.pending ? "keys.busy" : "keys.access")}</Button>
      {!!request.error && <PortalErrorView error={request.error} />}
    </form>
  )
}

function Account({ item, refresh, onDraft }: DetailProps) {
  const { t } = useI18n()
  const field = useRef<HTMLInputElement>(null)
  const [confirm, setConfirm] = useState(false)
  const [filled, setFilled] = useState(false)
  const save = useWrite()
  useLayoutEffect(() => {
    const node = field.current
    const clear = () => { if (node) node.value = ""; setFilled(false) }
    window.addEventListener("pagehide", clear)
    return () => { window.removeEventListener("pagehide", clear); clear() }
  }, [])

  function submit() {
    const token = field.current?.value.trim()
    const remove = item.connected === true
    if (remove ? !confirm : !token) return
    if (field.current) field.current.value = ""
    setFilled(false)
    onDraft(false)
    save.run(async (signal) => {
      await portalJSON<{ plugin: string; connected: boolean }>("/portal/api/vault/" + encodeURIComponent(item.plugin), {
        method: remove ? "DELETE" : "PUT", body: remove ? undefined : { token }, signal,
        validate: (value) => value?.plugin === item.plugin && value.connected === !remove,
      })
    }, refresh)
  }
  return (
    <div className="space-y-3">
      {item.connected ? confirm ? <>
        <p>{t("keys.removeHint")}</p>
        <div className="flex flex-wrap gap-2">
          <Button variant="outline" disabled={save.pending} onClick={() => setConfirm(false)}>{t("keys.cancel")}</Button>
          <Button variant="destructive" disabled={save.pending} onClick={submit}>{t(save.pending ? "keys.busy" : "keys.remove")}</Button>
        </div>
      </> : <Button variant="outline" onClick={() => setConfirm(true)}>{t("keys.remove")}</Button> :
        <form autoComplete="off" className="space-y-3" onSubmit={(e) => { e.preventDefault(); submit() }}>
          <p>{t("keys.tokenHint", item.name)}</p>
          <label className="block space-y-1">
            <span className="block">{t("keys.token")}</span>
            <Input autoComplete="off" ref={field} type="password" required pattern=".*\S.*" disabled={save.pending}
              onChange={(e) => {
                const present = !!e.target.value.trim()
                setFilled(present)
                onDraft(present)
              }} />
          </label>
          <p className="text-muted-foreground">{t("keys.tokenCleared")}</p>
          <Button disabled={save.pending || !filled}>{t(save.pending ? "keys.busy" : "keys.save")}</Button>
        </form>}
      {!!save.error && <PortalErrorView error={save.error} />}
    </div>
  )
}

type SkillData = { content: string }
const validSkill = (data: SkillData) => typeof data?.content === "string"

function Skill({ plugin }: { plugin: string }) {
  const { t } = useI18n()
  const file = usePortal<SkillData>("/portal/api/skills/" + encodeURIComponent(plugin), 50, validSkill)
  if (file.loading) return <PortalLoading />
  if (file.error) return <PortalErrorView error={file.error} retry={file.reload} />
  if (!file.data?.content.trim()) return <PortalEmpty title={t("keys.emptySkill")} />
  return <CopyValue label="SKILL.md" value={file.data.content} />
}

type Hit = { url: string; title?: string; content?: string }
type Trial = { data?: Hit[]; results?: Hit[]; answer?: string }

function TrialForm({ search, text, onChange }: { search: boolean } & TrialInput) {
  const { t } = useI18n()
  const { value, error, pending, run } = useWrite<Trial>()
  const hint = t(search ? "keys.input" : "keys.prompt")
  const results = (search ? value?.results : value?.data) ?? []
  return (
    <form className="space-y-3" onSubmit={(e) => {
      e.preventDefault()
      if (!text.trim()) return
      const path = search ? "/portal/api/try/search" : "/portal/api/try/images/generations"
      const body = search ? { query: text.trim(), max_results: 3 } : { prompt: text.trim(), n: 1 }
      run((signal) => portalJSON<Trial>(path, {
        method: "POST", body, signal,
        validate: (reply) => {
          const hits = search ? reply?.results : reply?.data
          return Array.isArray(hits) && hits.every((hit) => typeof hit?.url === "string")
        },
      }))
    }}>
      <p className="text-muted-foreground">{t("keys.limitHint")}</p>
      <Input required value={text} autoComplete="off" aria-label={hint} placeholder={hint}
        onChange={(e) => onChange(e.target.value)} />
      <Button variant="outline" disabled={pending || !text.trim()}>{t(search ? "keys.go" : "keys.generate")}</Button>
      {pending && <PortalLoading />}
      {!!error && <PortalErrorView error={error} />}
      {value && !results.length && !value.answer && <PortalEmpty title={t("keys.emptyResult")} />}
      {search && typeof value?.answer === "string" && <p>{value.answer}</p>}
      {results.slice(0, search ? 3 : 1).map((hit, i) => {
        const href = safeLink(hit.url)
        const title = search ? (typeof hit.title === "string" && hit.title || hit.url) : t("keys.imageOutput")
        return <div key={i} className="space-y-1 border-t pt-3">
          {href ? <a target="_blank" rel="noopener noreferrer" className="inline-flex items-center text-primary underline" href={href}>{title}</a>
            : <CopyValue label={t("keys.unsafe")} value={hit.url} />}
          {typeof hit.content === "string" && <p>{hit.content}</p>}
        </div>
      })}
    </form>
  )
}

// Requests in Tollarch target whole capabilities. A member who already has
// server access can send their administrator the specific tool and its group.
function ToolRequest({ server, tool }: { server: string; tool: Tool }) {
  const { t } = useI18n()
  const { state, copy } = useCopyFeedback()
  const group = tool.group?.trim()
  const message = group ? t("keys.groupRequest", tool.name, server, group) : t("keys.toolRequest", tool.name, server)
  return <div className="flex min-w-0 flex-wrap items-center gap-2 md:justify-end">
    <p className="text-muted-foreground">{group ? t("keys.lockedGroup", group) : t("keys.locked")}</p>
    <Button type="button" variant="outline" size="sm" className="border-control dark:border-control" aria-label={t("keys.copyRequestFor", tool.name)}
      onClick={() => copy(message)}>{t("keys.copyRequest")}</Button>
    {state !== "idle" && <p role="status" className="basis-full md:text-right">
      {state === "copied" ? t("copy.done") : <>{t("copy.failed")}<span className="select-all">{message}</span></>}
    </p>}
  </div>
}

export function Details({ item, refresh, onDraft, trial }: DetailProps & { trial: TrialInput }) {
  const { t } = useI18n()
  const [page, setPage] = useState(0)
  if (!item.available) return <p>{t("keys.missing")}</p>
  if (!item.entitled) return <Access key={status(item)} item={item} refresh={refresh} onDraft={onDraft} />
  const personal = item.credential === "per_user_oauth"
  const tools = item.tools ?? []
  const state = status(item)
  const allowedLabel = state === "account" ? "keys.afterToken" : state === "unknown" ? "keys.unknown" : "keys.ready"
  return (
    <>
      {item.kind !== "tool" && typeof item.description === "string" && <p>{item.description}</p>}
      {personal && validPath(item.plugin) && typeof item.connected === "boolean" && <Account key={item.plugin} item={item} refresh={refresh} onDraft={onDraft} />}
      {item.kind === "skill" && <Skill plugin={item.plugin} />}
      {item.kind === "tool" && ["web-search", "image-generation"].includes(item.name) &&
        <TrialForm search={item.name === "web-search"} {...trial} />}
      {item.kind === "mcp" && tools.length > 0 && <section className="space-y-2">
        <Heading level={2}>{t("keys.tools")}</Heading>
        <ul className="divide-y">
          {tools.slice(page * 50, page * 50 + 50).map((tool, i) =>
            <li className="flex flex-col gap-1 py-3 md:flex-row md:items-center md:justify-between md:gap-3" key={JSON.stringify([i, tool.group, tool.name])}>
              <code className="shrink-0 md:max-w-1/3">{tool.name}</code>
              {tool.held || tool.allowed ? <span className="text-muted-foreground">{t(tool.held ? "keys.paused" : allowedLabel)}</span>
                : <ToolRequest server={item.name} tool={tool} />}
            </li>)}
        </ul>
        <Pager page={page} total={tools.length} size={50} onPage={setPage} />
      </section>}
    </>
  )
}
