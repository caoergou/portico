import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useI18n } from "@/i18n"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { cn } from "@/lib/utils"
import { OsIcon, operatingSystems, type OS } from "../reference/os-icons"

/** The systems, directly above what follows them. `attached` joins them to a command box with `tabbed`. */
export function OsToggle({ value, onChange, attached = false }: { value: OS; onChange: (os: OS) => void; attached?: boolean }) {
  const { t } = useI18n()
  return (
    <ToggleGroup type="single" variant="outline" value={value} aria-label={t("tools.os")}
      onValueChange={(os) => { if (os) onChange(os as OS) }}
      onKeyDown={(e) => selectOnArrow(e.currentTarget, operatingSystems, value, e.key, onChange)}>
      {operatingSystems.map((os) => (
        <ToggleGroupItem key={os} value={os}
          className={cn("gap-1.5 px-3 aria-checked:bg-sidebar-accent aria-checked:text-primary", attached && "rounded-b-none! border-b-0!")}>
          <OsIcon os={os} />
          {t(`tools.os.${os}`)}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  )
}
