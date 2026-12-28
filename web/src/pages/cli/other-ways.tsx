import { useRef, useState } from "react"
import { Download } from "lucide-react"
import { SidePanel, type Panel } from "@/components/side-panel"
import { Button } from "@/components/ui/button"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useI18n } from "@/i18n"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { CommandLine } from "../reference/blocks"
import type { Build } from "../tools/presets"
import { placeCommand } from "./commands"

/** The manual download, one click away from the install line. */
export function OtherWays({ panel, base, builds, system }: { panel: Panel; base: string; builds: Build[]; system: string }) {
  const { t } = useI18n()
  const [arch, setArch] = useState<string>()
  const trigger = useRef<HTMLButtonElement>(null)
  const build = builds.find((b) => b.arch === arch) ?? builds[0]
  const archs = builds.map((b) => b.arch)
  const open = panel.id === "manual"
  return <>
    <Button ref={trigger} type="button" variant="link" className="px-0" aria-haspopup="dialog" aria-expanded={open}
      onClick={() => panel.select("manual")}>{t("cli.other")}</Button>
    <SidePanel panel={{ ...panel, id: open ? "manual" : "" }} kind="task" title={t("cli.other")}
      description={t("cli.download", system)} returnFocus={() => trigger.current}>
      {open && (
        <div className="space-y-4">
          <p aria-hidden="true" className="text-muted-foreground">{t("cli.download", system)}</p>
          {builds.length > 1 && (
            <div className="space-y-1">
              <p className="text-muted-foreground">{t("cli.arch")}</p>
              <ToggleGroup type="single" variant="outline" value={build.arch} aria-label={t("cli.arch")}
                onValueChange={(id) => { if (id) setArch(id) }}
                onKeyDown={(e) => selectOnArrow(e.currentTarget, archs, build.arch, e.key, setArch)}>
                {archs.map((id) => (
                  <ToggleGroupItem key={id} value={id} className="px-3 aria-checked:bg-sidebar-accent aria-checked:text-primary">
                    {t(`cli.arch.${build.os === "darwin" ? "mac_" : ""}${id === "arm64" ? "arm64" : "amd64"}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
            </div>
          )}
          <Button asChild variant="outline">
            <a href={build.url} download={build.filename}><Download />{build.filename}</a>
          </Button>
          <div className="space-y-1">
            <p>{t("cli.place")}</p>
            <CommandLine key={build.filename} label={t("cli.placeLabel")} value={placeCommand(base, build)} />
          </div>
          {build.os !== "windows" && <p className="text-muted-foreground">{t("cli.placePath")}</p>}
        </div>
      )}
    </SidePanel>
  </>
}
