import { useEffect, useRef, useState, type RefObject } from "react"
import { Check, Copy } from "lucide-react"
import { useI18n } from "@/i18n"
import { COPY_RESET_MS, useCopyFeedback } from "./copy-id"
import { Button } from "./ui/button"
import { DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "./ui/dialog"

export function ServiceKeyCopyButton({ value, copiedAt, secret, onResult }: {
  value: string
  copiedAt: number
  secret?: RefObject<HTMLElement | null>
  onResult?: (ok: boolean) => void
}) {
  const { t } = useI18n()
  const { state, copy, markCopied } = useCopyFeedback()
  useEffect(() => {
    if (Date.now() - copiedAt < COPY_RESET_MS) markCopied()
  }, [copiedAt, markCopied])
  async function copyKey() {
    const ok = await copy(value, secret?.current)
    if (secret?.current?.textContent === value) onResult?.(ok)
  }
  return <Button type="button" aria-live="polite" onClick={copyKey}>
    {state === "copied" ? <Check /> : <Copy />}{t(state === "copied" ? "keys.copied" : "keys.copy")}
  </Button>
}

export function ServiceKeyResult({ name, value, hidden, copiedAt, failed, onCopied, close, confirming, cancel, discard, testId, closeId, closeLabel }: {
  name: string
  value: string
  hidden?: boolean
  copiedAt: number
  failed?: boolean
  onCopied: () => void
  close: () => void
  confirming?: boolean
  cancel?: () => void
  discard?: () => void
  testId: string
  closeId?: string
  closeLabel?: string
}) {
  const { t } = useI18n()
  const secret = useRef<HTMLElement>(null)
  const [error, setError] = useState(!!failed)
  return <div className="space-y-3 wrap-anywhere" data-testid={testId}>
    <DialogHeader>
      <DialogTitle>{t("keys.service_new_key", name)}</DialogTitle>
      <DialogDescription>{t("keys.service_copy_hint")}</DialogDescription>
    </DialogHeader>
    <code hidden={hidden} ref={secret} className="block rounded-lg border p-3 font-mono text-xs select-all">{value}</code>
    {confirming ? <p role="alert">{t("keys.discard")}</p>
      : error && <p role="status" className="text-xs text-warning">{t("people.serviceCopyManual")}</p>}
    <DialogFooter className="flex-col">
      {confirming ? <>
        <Button type="button" variant="outline" autoFocus onClick={cancel}>{t("keys.cancel")}</Button>
        <Button type="button" variant="destructive" onClick={discard}>{t("keys.discard_confirm")}</Button>
      </> : <>
        <ServiceKeyCopyButton value={value} copiedAt={copiedAt} secret={secret} onResult={ok => {
          setError(!ok)
          if (ok) onCopied()
        }} />
        <Button type="button" variant="outline" data-testid={closeId} onClick={close}>{closeLabel ?? t("keys.close")}</Button>
      </>}
    </DialogFooter>
  </div>
}
