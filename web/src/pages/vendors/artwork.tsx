import * as React from "react"
import { CircleIcon } from "lucide-react"
import { BRAND_ICONS as brands, BrandMark, CATALOG_SPRITES as sprites, MARK_COLORS as colors, MARK_SHAPES as shapes } from "@/components/brand-mark"
import { Pager } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useI18n } from "@/i18n"
import type { Preset } from "./contract"
import { matchesProviderIdOrName, providerDisplayName } from "./mainstream"

export function Mark({ provider, icon = "" }: { provider?: string; icon?: string }) {
  return <BrandMark provider={provider} icon={icon} />
}

async function convertImage(file: File) {
  if (!["image/jpeg", "image/png", "image/webp"].includes(file.type) || !file.size || file.size > 2 * 1024 * 1024) throw new Error()
  const bitmap = await createImageBitmap(file)
  try {
    const canvas = document.createElement("canvas")
    canvas.width = canvas.height = 64
    const ratio = 64 / Math.max(bitmap.width, bitmap.height)
    const width = bitmap.width * ratio, height = bitmap.height * ratio
    const ctx = canvas.getContext("2d")
    if (!ctx) throw new Error()
    ctx.drawImage(bitmap, (64 - width) / 2, (64 - height) / 2, width, height)
    return canvas.toDataURL("image/png")
  } finally {
    bitmap.close()
  }
}

const brandPage = 36

function BrandPicker({ presets, icon, choose }: Pick<Props, "presets" | "icon" | "choose">) {
  const { t, locale } = useI18n()
  const [query, setQuery] = React.useState("")
  const [page, setPage] = React.useState(0)
  const options = React.useMemo(() => {
    const presetById = new Map(presets.map(p => [p.id, p]))
    const all = new Map(presets.map(p => [p.id, p.name]))
    for (const id of [...brands, ...sprites]) if (!all.has(id)) all.set(id, id)
    return [...all]
      .filter(([id, rawName]) => matchesProviderIdOrName(id, rawName, query, locale, presetById.get(id)))
      .map(([id, rawName]) => [id, providerDisplayName(id, rawName, locale, presetById.get(id)?.display_names)] as const)
  }, [presets, query, locale])
  return <>
    <Input type="search" value={query} placeholder={t("vendors.findProvider")} aria-label={t("vendors.findProvider")}
      onChange={e => { setPage(0); setQuery(e.target.value) }} />
    {!options.length && <p role="status" className="text-sm text-muted-foreground">{t("vendors.noMatch")}</p>}
    <div className="flex flex-wrap">
      {options.slice(brandPage * page, brandPage * (page + 1)).map(([id, name]) =>
        <Button type="button" size="icon" variant="ghost" key={id} aria-label={name} title={name}
          aria-pressed={icon === "brand:" + id} onClick={() => choose("brand:" + id)}><Mark provider={id} /></Button>)}
    </div>
    <Pager page={page} total={options.length} size={brandPage} onPage={setPage} />
  </>
}

// The sheet handles Escape during capture, before a key handler on the picker
// can run. Dismiss the nested picker first so the account draft stays mounted.
export function dismissIconPicker(event: KeyboardEvent) {
  const picker = event.target instanceof Element && event.target.closest("details")
  if (!picker || picker.getAttribute("data-account-icon") !== "true") return
  // Holding the same key down after focus returns to the summary must not
  // dismiss the outer sheet. A fresh press there may close it normally.
  if (!picker.open && !event.repeat) return
  event.preventDefault()
  if (!picker.open) return
  picker.open = false
  const summary = picker.children[0]
  if (summary instanceof HTMLElement) summary.focus()
}

type Props = { presets: Preset[]; provider?: string; icon: string; choose: (value: string) => void; busy: (value: boolean) => void }
export function IconPicker({ presets, provider, icon, choose, busy }: Props) {
  const { t } = useI18n()
  const known = provider && (brands.has(provider) || sprites.has(provider))
  const [tab, setTab] = React.useState(icon.startsWith("brand:") || (!icon && known) ? "brands" : icon.startsWith("data:") ? "upload" : "shapes")
  const [error, setError] = React.useState(false)
  const ticket = React.useRef(0)
  const [shape, color] = icon.startsWith("shape:") ? icon.split(":").slice(1) : ["circle", "indigo"]
  function change(value: string) {
    ticket.current++
    choose(value)
    setError(false)
    busy(false)
  }
  async function upload(file: File) {
    const id = ++ticket.current
    busy(true)
    try {
      const result = await convertImage(file)
      if (id === ticket.current) change(result)
    } catch {
      if (id === ticket.current) { setError(true); busy(false) }
    }
  }
  return <details data-account-icon="true" className="space-y-2">
    <summary className="cursor-pointer py-2 max-md:min-h-11"><span className="inline-flex items-center gap-2 align-middle">
      <Mark provider={provider} icon={icon} />{t("vendors.art")}
    </span></summary>
    <ToggleGroup type="single" value={tab} onValueChange={v => v && setTab(v)} aria-label={t("vendors.art")}>
      {(["shapes", "brands", "upload"] as const).map(id => <ToggleGroupItem value={id} key={id}>{t(`vendors.${id}`)}</ToggleGroupItem>)}
    </ToggleGroup>
    {tab === "shapes" && <>
      <div className="flex flex-wrap">{Object.entries(colors).map(([key, cls]) =>
        <Button key={key} type="button" size="icon" variant={color === key ? "outline" : "ghost"} aria-pressed={color === key}
          aria-label={t(`vendors.${key as keyof typeof colors}`)} onClick={() => change("shape:" + shape + ":" + key)}>
          <CircleIcon fill="currentColor" className={cls} />
        </Button>)}</div>
      <div className="flex flex-wrap">{Object.entries(shapes).map(([key, Icon]) =>
        <Button key={key} type="button" size="icon" variant={shape === key ? "outline" : "ghost"} aria-pressed={shape === key}
          aria-label={t(`vendors.${key as keyof typeof shapes}`)} onClick={() => change("shape:" + key + ":" + color)}>
          <Icon className={colors[color as keyof typeof colors]} />
        </Button>)}</div>
    </>}
    {tab === "brands" && <BrandPicker presets={presets} icon={icon} choose={change} />}
    {tab === "upload" && <Input type="file" aria-label={t("vendors.upload")} accept="image/jpeg,image/webp,image/png"
      onChange={e => { const file = e.target.files?.[0]; if (file) void upload(file) }} />}
    {error && <p role="alert" className="text-destructive">{t("vendors.imageError")}</p>}
    <Button type="button" variant="ghost" onClick={() => change("")}>{t("vendors.reset")}</Button>
  </details>
}
