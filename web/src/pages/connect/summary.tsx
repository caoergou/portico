import type { ReactNode } from "react"
import { Check } from "lucide-react"
import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { useNow } from "@/components/time"
import { useI18n } from "@/i18n"
import { useTime } from "@/lib/time-zone"
import type { Key } from "../keys/data"

export function Welcome({ keys, current, onSkip }: { keys?: Key[]; current?: string; onSkip: () => void }) {
  const { t } = useI18n()
  const now = useNow()
  const time = useTime()
  // A key already used to sign in need not be a self-service key.
  const key = keys ? keys.find(k => !k.expires_at || Date.parse(k.expires_at) > now)
    : { name: typeof current === "string" && current ? current : t("keys.current"), created: undefined }
  const created = key?.created && (time.day(key.created) === time.today(now)
    ? t("connect.created_today") : t("keys.created", time.day(key.created)))
  // Both ways to connect a tool create a key, so nobody has to start with one.
  const steps: { label: string; detail: string; done?: boolean; action?: ReactNode }[] = [
    ...(key ? [{ label: t("connect.create_key"), detail: [key.name, created].filter(Boolean).join(" · "), done: true }] : []),
    { label: t("connect.connect_tool"), detail: t(key ? "connect.clients" : "connect.clients_key"),
      action: <Button asChild><a href="/connect/tools">{t("connect.setup")}</a></Button> },
    { label: t("connect.first_request"), detail: t("connect.confirm_request") },
  ]
  return (
    <section className="space-y-2 border-b pb-4" data-welcome-state="first">
      <div className="flex items-center justify-between gap-2">
        <Heading level={2}>{t("connect.intro")}</Heading>
        <Button variant="link" className="px-0" onClick={onSkip}>{t("connect.skip")}</Button>
      </div>
      <ol className="space-y-2">
        {steps.map((step, i) => (
          <li key={step.label} className="flex min-h-8 items-center gap-3" aria-current={step.action ? "step" : undefined}>
            {step.done ? <span className="size-5 shrink-0 text-success">
              <Check className="size-5" /><span className="sr-only">{t("connect.completed")}</span>
            </span> : <span className="w-5 shrink-0 text-center tabular-nums text-muted-foreground">{i + 1}</span>}
            <div className="min-w-0 flex-1 md:flex md:items-baseline md:gap-4">
              <p className="shrink-0 font-medium md:w-44">{step.label}</p>
              <p className="text-sm text-muted-foreground">{step.detail}</p>
            </div>
            {step.action}
          </li>
        ))}
      </ol>
    </section>
  )
}
