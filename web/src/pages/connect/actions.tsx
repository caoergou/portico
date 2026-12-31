import * as React from "react"
import { Send } from "lucide-react"
import { Heading } from "@/components/heading"
import { NativeSelect } from "@/components/ui/native-select"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { exactDuration } from "@/lib/time"
import { PortalErrorView } from "@/components/portal"
import { originRefusal, portalFetch, type PortalError } from "@/lib/portal"
import { FeatureCoverage } from "./coverage"
import { protocols, trialChoices, trialFailure, type Capability, type Model } from "./data"

type Reply = { ok?: boolean; reply?: string; latency_ms?: number; request_id?: string; error?: { type?: string; reason?: string } }
type Result = { id: string; latency?: number } & ({ ok: true; text: string } | { ok: false; issue: ReturnType<typeof trialFailure> })

export function Trial({ model, missing, capabilities, onRun, onDraft }: { model: Model; /** The page says already why there is no trial. */ missing?: boolean; capabilities?: Capability[] | null; onRun: () => void; /** Whether the form holds edited text that closing the panel would lose. */ onDraft?: (draft: boolean) => void }) {
  const { t, locale } = useI18n()
  const choices = trialChoices(model)
  const [sample] = React.useState(() => t("connect.sample"))
  const [pending, setPending] = React.useState(false)
  const [result, setResult] = React.useState<Result | PortalError>()
  const [prompt, setPrompt] = React.useState(sample)
  const tooLong = new TextEncoder().encode(prompt.trim()).length > 4096
  const [protocol, setProtocol] = React.useState(choices[0])
  // Blanks and the sample itself are not a draft, as for the tool trial.
  const draft = choices.length > 0 && !!prompt.trim() && prompt.trim() !== sample.trim()
  React.useLayoutEffect(() => {
    onDraft?.(draft)
    return () => onDraft?.(false)
  }, [draft, onDraft])
  const outcome = result instanceof Error ? <PortalErrorView error={result} /> : result && <div aria-live="polite" className="space-y-2">
    {result.ok ? <p className="whitespace-pre-wrap">{result.text || t("connect.no_text")}</p> : <p role="alert" className="text-destructive">{t(result.issue)}</p>}
    {result.latency != null && <p>{exactDuration(result.latency, locale, t)}</p>}
    {result.id && <p className="font-mono text-xs select-all">{t("shell.request_id", result.id)}</p>}
  </div>
  if (!choices.length) return <>{!missing && <p className="text-muted-foreground">{t("connect.no_test")}</p>}{outcome}</>
  async function send(e: React.FormEvent) {
    e.preventDefault()
    if (pending || tooLong || !prompt.trim() || !choices.includes(protocol)) return
    setPending(true)
    setResult(undefined)
    try {
      const response = await portalFetch("/portal/api/try", {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ model: model.id, protocol, prompt: prompt.trim() }),
      })
      const refusal = originRefusal(response)
      if (refusal) return setResult(refusal)
      const body: Reply | null = await response.json().catch(() => null)
      const id = response.headers.get("X-Tollarch-Request-Id") || (typeof body?.request_id === "string" ? body.request_id : "")
      const latency = Number.isFinite(body?.latency_ms) ? body?.latency_ms : undefined
      if (response.ok && body?.ok === true && typeof body.reply === "string") {
        setResult({ ok: true, text: body.reply, latency, id })
      } else setResult({ ok: false, issue: trialFailure(response.status, body?.error?.type, body?.error?.reason), latency, id })
    } catch {
      setResult({ ok: false, issue: "connect.unconfirmed", id: "" })
    } finally {
      setPending(false)
      onRun()
    }
  }
  return (
    <form onSubmit={send} className="space-y-3 border-t pt-4" aria-busy={pending}>
      <Heading level={3}>{t("connect.try")}</Heading>
      <p className="text-xs text-muted-foreground">{t("connect.test_notice")}</p>
      <label className="block space-y-1"><span>{t("connect.protocol")}</span>
        <NativeSelect className="block" value={protocol} disabled={pending} onChange={e => { setProtocol(e.target.value); setResult(undefined) }}>
          {choices.map(p => <option key={p} value={p}>{protocols.get(p)}</option>)}
        </NativeSelect>
      </label>
      <FeatureCoverage model={model} capabilities={capabilities} protocol={protocol} />
      <div className="flex items-center gap-2">
        <Input placeholder={t("connect.prompt")} aria-label={t("connect.prompt")} required aria-invalid={tooLong} disabled={pending}
          value={prompt} onChange={e => { setPrompt(e.target.value); setResult(undefined) }} />
        <Button type="submit" variant="outline" disabled={pending || tooLong || !prompt.trim()}><Send />{t(pending ? "connect.sending" : "connect.send")}</Button>
      </div>
      {tooLong && <p role="alert" className="text-destructive">{t("connect.too_long")}</p>}
      {outcome}
    </form>
  )
}
