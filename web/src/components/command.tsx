import * as React from "react"
import { ArrowRightIcon, KeyRoundIcon, PlugIcon, PlusIcon, SearchIcon, WalletIcon } from "lucide-react"
import { useI18n } from "@/i18n"
import { cliAvailable, useCliManifest } from "@/lib/cli-manifest"
import { PAGES, type PageId } from "@/lib/routes"
import { useOptions } from "@/lib/use-options"
import { useSidebar } from "@/components/ui/sidebar"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { commandGroups, commandItems, type ActionId, type CommandGroup, type CommandIconKind } from "./command-data"

const launch = "tollarch:commands"
const PAGE_ICON_EL = new Map(
  PAGES.map((p) => {
    const Icon = p.icon
    return [p.id, <Icon className="size-4 shrink-0 text-muted-foreground" />]
  }),
)

function ItemIcon({ kind, pageId }: { kind: CommandIconKind; pageId?: PageId }) {
  if (kind === "page" && pageId) {
    const icon = PAGE_ICON_EL.get(pageId)
    if (icon) return icon
  }
  switch (kind) {
    case "search": return <SearchIcon className="size-4 shrink-0 text-muted-foreground" />
    case "plus": return <PlusIcon className="size-4 shrink-0 text-primary" />
    case "key": return <KeyRoundIcon className="size-4 shrink-0 text-primary" />
    case "setup": return <PlugIcon className="size-4 shrink-0 text-primary" />
    case "wallet": return <WalletIcon className="size-4 shrink-0 text-primary" />
    case "page": return <ArrowRightIcon className="size-4 shrink-0 text-muted-foreground" />
  }
}

export function CommandButton() {
  const { t } = useI18n()
  return (
    <Button variant="outline" className="w-full justify-start text-muted-foreground"
      aria-haspopup="dialog" aria-keyshortcuts="Control+k Meta+k"
      onClick={() => window.dispatchEvent(new Event(launch))}>
      <SearchIcon />{t("command.open")}<kbd className="ms-auto text-xs max-md:hidden">{typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘ K" : "Ctrl K"}</kbd>
    </Button>
  )
}

export function Commands({ admin, navigate }: { admin: boolean; navigate: (path: string) => void }) {
  const { t } = useI18n()
  const { setOpenMobile } = useSidebar()
  const [open, setOpen] = React.useState(false)
  const [query, setQuery] = React.useState("")
  const focus = React.useRef<HTMLElement | null>(null)
  const input = React.useRef<HTMLInputElement>(null)
  const manifest = useCliManifest()
  const allOptions = commandItems(
    admin,
    query,
    (id) => t(`nav.${id}`),
    (id: ActionId) => t(`command.action.${id}`),
    (id) => t("command.request", id),
    cliAvailable(manifest.data),
  )
  const groupName = (group: CommandGroup) => group === "request" || group === "action" || group === "page"
    ? t(`command.group.${group}`) : t(`shell.group_${group}`)
  const grouped = commandGroups(admin, query, allOptions)
  // Arrow keys must visit results in the same order as the visible groups.
  const options = grouped.flatMap(section => section.items)
  function choose(path: string) {
    focus.current = document.getElementById("main")
    setOpen(false)
    setOpenMobile(false)
    navigate(path)
  }
  const { id: list, index, highlight, keys, option } = useOptions(options.length, (i) => choose(options[i].path))
  React.useEffect(() => {
    function show() {
      if (open) return
      focus.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
      setQuery("")
      highlight(0)
      setOpen(true)
    }
    function key(e: KeyboardEvent) {
      if (e.defaultPrevented || e.isComposing || e.altKey || !(e.metaKey || e.ctrlKey) || e.key.toLowerCase() !== "k") return
      e.preventDefault()
      if (!e.repeat) show()
    }
    window.addEventListener(launch, show)
    window.addEventListener("keydown", key)
    return () => {
      window.removeEventListener(launch, show)
      window.removeEventListener("keydown", key)
    }
  }, [open, highlight])

  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetContent
        side="top"
        showCloseButton={false}
        className="inset-x-auto! left-1/2! top-12! w-[calc(100%-2rem)]! max-h-[80svh] max-w-xl! -translate-x-1/2! gap-2 rounded-xl border border-border p-3"
        onOpenAutoFocus={e => { e.preventDefault(); input.current?.focus() }}
        onCloseAutoFocus={e => { e.preventDefault(); focus.current?.focus() }}>
        <SheetHeader className="sr-only">
          <SheetTitle>{t("command.title")}</SheetTitle>
          <SheetDescription>{t("command.instructions")}</SheetDescription>
        </SheetHeader>
        <Input ref={input} role="combobox" aria-expanded aria-controls={list}
          autoComplete="off"
          aria-label={t("command.placeholder")} placeholder={t("command.placeholder")} value={query}
          onChange={e => { setQuery(e.target.value); highlight(0) }} {...keys} />
        <div role="listbox" id={list} aria-label={t("command.title")} className="no-scrollbar min-h-0 scroll-cue space-y-2 overflow-y-auto">
          {grouped.map((section) => (
            <div key={section.category} role="group" aria-label={groupName(section.category)} className="space-y-0.5">
              <div className="px-3 pt-1 text-xs font-semibold text-muted-foreground">
                {groupName(section.category)}
              </div>
              {section.items.map(item => (
                <button key={item.id} {...option(options.indexOf(item))} aria-selected={options[index] === item} data-command-id={item.id}
                  className="flex w-full cursor-pointer items-center gap-3 rounded-md px-3 py-2 text-start text-sm aria-selected:bg-accent aria-selected:text-accent-foreground max-md:min-h-11">
                  <span className="flex min-w-0 items-center gap-2.5 wrap-anywhere">
                    <ItemIcon kind={item.icon} pageId={item.pageId} />
                    <span className="min-w-0 truncate">{item.label}</span>
                  </span>
                </button>
              ))}
            </div>
          ))}
        </div>
        {!options.length && <p role="status" className="text-sm text-muted-foreground">{t("command.empty")}</p>}
      </SheetContent>
    </Sheet>
  )
}
