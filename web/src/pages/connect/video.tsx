import { Heading } from "@/components/heading"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import type { MessageKey } from "@/i18n/en"
import { protocols } from "../reference/examples"
import { CopyValue } from "../usage/requests"
import type { Model, VideoCapability } from "./data"

// Whether a clip is accepted is the gateway's verdict (INV-14).
export const acceptsVideo = (model: Model) => model.video?.accepted === true

const text = "Describe what happens in this clip.", clip = "<BASE64_MP4>"
const examples: Record<"openai-chat" | "anthropic" | "gemini", (model: string) => object> = {
  "openai-chat": model => ({
    model, max_tokens: 1024,
    messages: [{ role: "user", content: [{ type: "text", text }, { type: "video_url", video_url: { url: "data:video/mp4;base64," + clip } }] }],
  }),
  anthropic: model => ({
    model, max_tokens: 1024,
    messages: [{ role: "user", content: [{ type: "text", text }, { type: "video", source: { type: "base64", media_type: "video/mp4", data: clip } }] }],
  }),
  gemini: () => ({
    generationConfig: { maxOutputTokens: 1024 },
    contents: [{ role: "user", parts: [{ text }, { inlineData: { mimeType: "video/mp4", data: clip } }] }],
  }),
}
type VideoFormat = keyof typeof examples
const hasExample = (format: string): format is VideoFormat => Object.hasOwn(examples, format)
export const videoExample = (format: VideoFormat, model: string) => JSON.stringify(examples[format](model), null, 2)

const probeStatusKeys = {
  verified: "connect.videoProbeVerified",
  failed: "connect.videoProbeFailed",
  unsupported: "connect.videoProbeUnsupported",
  unknown: "connect.videoProbeUnknown",
} as const
const blockedKeys = new Map<string, MessageKey>([
  ["policy", "connect.videoOffPolicy"], ["format", "connect.videoOffFormat"],
  ["spending_paused", "connect.videoOffPaused"], ["spending_limit", "connect.videoOffLimit"], ["spending_limit_too_low", "connect.videoOffLimitTooLow"],
  ["unavailable", "connect.videoOffUnavailable"],
])

function Facts({ video: v }: { video: VideoCapability }) {
  const { t } = useI18n()
  const row = (name: string, value: string, tone: boolean) => <div className="flex justify-between gap-2">
    <dt className="text-muted-foreground">{name}</dt>
    <dd className={tone ? "text-success" : "text-muted-foreground"}>{value}</dd>
  </div>
  const probeTone = v.probe_status === "verified" ? "text-success" : v.probe_status === "failed" ? "text-destructive" : "text-muted-foreground"
  return (
    <dl className="space-y-1.5 text-sm">
      {row(t("connect.videoCatalog"), t(v.catalog_supported ? "connect.yes" : "connect.unknown"), v.catalog_supported)}
      {row(t("connect.videoAllowed"), t(v.route_allowed ? "connect.yes" : "connect.no"), v.route_allowed)}
      {typeof v.audio_track === "boolean" && row(t("connect.videoAudioTrack"), t(v.audio_track ? "connect.yes" : "connect.no"), v.audio_track)}
      <div className="flex justify-between gap-2">
        <dt className="text-muted-foreground">{t("connect.videoProbe")}</dt>
        <dd className={`text-right ${probeTone}`}>
          {t(probeStatusKeys[v.probe_status])}
          {v.probe_format ? ` · ${v.probe_format}` : ""}
        </dd>
      </div>
      {(v.probe_checked_at || v.probe_request_id) && (
        <div className="flex flex-wrap justify-end gap-x-2 text-xs text-muted-foreground">
          {v.probe_checked_at && <Time form="relative" value={v.probe_checked_at} />}
          {v.probe_request_id && <span className="font-mono">{t("connect.videoProbeRequestId", v.probe_request_id)}</span>}
        </div>
      )}
    </dl>
  )
}

export function VideoDetails({ model, alternatives, onSelect }: { model: Model; alternatives: Model[]; onSelect?: (id: string) => void }) {
  const { t } = useI18n()
  const v = model.video
  if (!v && !alternatives.length) return null
  const accepted = acceptsVideo(model)
  return (
    <section className="space-y-3 border-t pt-3" data-video={accepted ? "accepted" : v?.blocked ?? "unknown"}>
      <Heading level={3}>{t("connect.video")}</Heading>
      {!accepted && <p className="text-sm">{t(blockedKeys.get(v?.blocked ?? "") ?? "connect.videoOffUnknown")}</p>}
      {v && <Facts video={v} />}
      {accepted && <>
        <p className="text-xs text-muted-foreground">{t("connect.videoLimits")}</p>
        <p className="text-xs text-muted-foreground">{t("connect.videoGuardrailNote")}</p>
        {v?.api_formats?.filter(hasExample).map(format => {
          const example = videoExample(format, model.id)
          return <div key={format} className="space-y-2">
            <div className="flex items-center justify-between gap-2">
              <span className="text-xs font-medium text-muted-foreground">{t("connect.videoExample")} · {protocols[format].name}</span>
              <CopyValue text={example} label={t("connect.copyExample")} />
            </div>
            <code className="block font-mono text-xs">POST {protocols[format].path.replace("{model}", model.id)}</code>
            <pre className="overflow-x-auto rounded-md bg-muted p-3 font-mono text-xs">{example}</pre>
          </div>
        })}
      </>}
      {!accepted && alternatives.length > 0 && (
        <div className="space-y-1.5">
          <p className="text-xs font-medium text-muted-foreground">{t("connect.videoAlternatives")}</p>
          <div className="flex flex-wrap gap-2">
            {alternatives.slice(0, 4).map(alt => (
              <Button key={alt.id} variant="outline" size="sm" onClick={() => onSelect?.(alt.id)}>
                <code className="font-mono text-xs">{alt.id}</code>
              </Button>
            ))}
          </div>
        </div>
      )}
    </section>
  )
}
