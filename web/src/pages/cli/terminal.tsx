import type { Ref } from "react"
import { useI18n } from "@/i18n"
import { cn } from "@/lib/utils"
import { CopyValue } from "../reference/blocks"

/** One command with an example of what it prints, as text. A table keeps its columns and scrolls sideways. */
export function Terminal({ command, output, table, ref }: { command: string; output: string; table?: boolean; ref?: Ref<HTMLElement> }) {
  const { t } = useI18n()
  return (
    <figure ref={ref} data-testid="cli-terminal" className="scroll-mt-20 rounded-lg border bg-muted text-xs">
      <figcaption className="border-b px-3 py-2 text-muted-foreground">{t("cli.sample")}</figcaption>
      <div className="flex items-center gap-2 px-3 pt-2">
        <span aria-hidden className="font-mono text-muted-foreground">$</span>
        <CopyValue key={command} iconOnly label={command} value={command} />
      </div>
      <pre tabIndex={0} aria-label={t("cli.sample")} className={cn("px-3 pt-1 pb-3 font-mono leading-5", table ? "overflow-x-auto whitespace-pre" : "whitespace-pre-wrap wrap-anywhere")}>{output}</pre>
    </figure>
  )
}
