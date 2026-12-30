import { useRef, useState, type ReactNode } from "react"
import { Check } from "lucide-react"
import { LocalDemoLink } from "@/components/demo-reason"
import { demoVersion } from "@/lib/demo-version"
import { Heading } from "@/components/heading"
import { PortalEmpty, PortalErrorView, PortalLoading, PortalPage } from "@/components/portal"
import { usePanelAddress } from "@/components/side-panel"
import { StatusDot } from "@/components/status-dot"
import { Button } from "@/components/ui/button"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useI18n } from "@/i18n"
import { cliAvailable, useCliManifest } from "@/lib/cli-manifest"
import { hasPortalKey, usePortal } from "@/lib/portal"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { mergeSetupOS, saveSetupContext } from "@/lib/setup-context"
import type { PageProps } from "@/pages"
import { everydayCommands, installCommand, removeCommand, sampleOutput, simpleSetupCommand, updateCommand, type Everyday } from "./cli/commands"
import { OtherWays } from "./cli/other-ways"
import { Terminal } from "./cli/terminal"
import { CommandLine, CopyValue } from "./reference/blocks"
import { names, type SetupClient } from "./reference/clients"
import { gateway, isLoopbackHttp } from "./reference/examples"
import { detectOS, type OS } from "./reference/os-icons"
import { OsToggle } from "./tools/os-toggle"
import { buildsFor, preferencesFrom, setupQuery, toolClients } from "./tools/presets"

const validAddress = (data: { public_url: string }) => !!gateway(data?.public_url)
const validComputers = (data: { cli_computers?: number }) =>
  data?.cli_computers === undefined || (Number.isSafeInteger(data.cli_computers) && data.cli_computers >= 0)

// On a phone the line of a link is tall enough to tap.
const link = "text-primary hover:underline max-md:inline-flex max-md:items-center"

function Section({ title, children }: { title: string; children: ReactNode }) {
  return <section className="space-y-3"><Heading level={2}>{title}</Heading>{children}</section>
}

function Intro() {
  const { t } = useI18n()
  return (
    <div className="space-y-3">
      <Heading level={2}>{t("cli.intro")}</Heading>
      <p>{t("cli.what")}</p>
      <ul className="space-y-1">
        {[t("cli.fact.clients"), t("cli.fact.backup"), t("cli.fact.read")].map((fact) => (
          <li key={fact} className="flex gap-2"><Check aria-hidden className="mt-0.5 size-4 shrink-0 text-muted-foreground" /><span>{fact}</span></li>
        ))}
      </ul>
    </div>
  )
}

function Commands({ base, value, onChange }: { base: string; value: Everyday; onChange: (id: Everyday) => void }) {
  const { t } = useI18n()
  const commands = everydayCommands(base)
  const ids = commands.map(([id]) => id)
  return (
    <ToggleGroup type="single" orientation="vertical" value={value} aria-label={t("cli.commands")}
      className="w-full divide-y overflow-hidden border"
      onValueChange={(id) => { if (id) onChange(id as Everyday) }}
      onKeyDown={(e) => selectOnArrow(e.currentTarget, ids, value, e.key, onChange)}>
      {commands.map(([id, command]) => (
        <ToggleGroupItem key={id} value={id}
          className="h-auto min-h-9 w-full flex-col items-start justify-start gap-x-4 gap-y-0 px-3! py-2 text-start font-normal whitespace-normal text-foreground! aria-checked:bg-sidebar-accent md:flex-row md:items-center">
          <code className="font-mono text-xs leading-5 text-primary md:w-48 md:shrink-0">{command}</code>
          <span>{t(`cli.do.${id}`)}</span>
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  )
}

export default function CliPage({ hash, title }: PageProps) {
  const { t, locale } = useI18n()
  const query = new URLSearchParams(hash.split("?")[1])
  const rawSearch = (typeof window === "undefined" || !window.location.search) && hash.includes("?")
    ? hash.split("?")[1]
    : undefined
  const page = useRef<HTMLDivElement>(null)
  const from = preferencesFrom(query)
  const requested = toolClients.find((id) => id === query.get("client"))
  const [os, setOS] = useState<OS>(from.os ?? detectOS())
  const [client, setClient] = useState<SetupClient>(requested ?? "claude")
  const [clientEdited, setClientEdited] = useState(false)
  const [shown, setShown] = useState<Everyday>("status")
  const terminal = useRef<HTMLElement>(null)
  const address = usePortal<{ public_url: string; principal?: { user?: string } }>("/portal/api/me", 0, validAddress)
  const user = address.data?.principal?.user
  const manifest = useCliManifest()
  // Without an answer nothing is claimed: the page starts with the installation.
  const keys = usePortal<{ cli_computers?: number }>(hasPortalKey() ? null : "/portal/api/keys", 0, validComputers)
  const base = gateway(address.data?.public_url)
  const downloadPanel = usePanelAddress("download", { search: rawSearch, scroller: page, ready: !!manifest.data && !!address.data && !keys.loading })
  const builds = buildsFor(manifest.data?.targets ?? [], os)
  // The choices from Client setup belong to the client they were made for.
  const backQueryFor = (targetClient: SetupClient, targetOS: OS) =>
    setupQuery(targetClient, targetClient === requested ? { ...from, os: targetOS } : { os: targetOS })
  const backQuery = backQueryFor(client, os)
  const back = "/connect/tools" + backQuery
  const persistClient = (targetClient: SetupClient, targetOS: OS) => {
    saveSetupContext(new URLSearchParams(backQueryFor(targetClient, targetOS)), user)
  }
  const persistOS = (targetOS: OS) => {
    if (requested || clientEdited) persistClient(client, targetOS)
    else mergeSetupOS(targetOS, user)
  }
  const failed = address.error ? address : manifest.error ? manifest : null
  const alternatives = <Button asChild variant="outline"><a href={back}>{t("cli.elsewhere")}</a></Button>

  function content() {
    if (failed) return <>
      <PortalErrorView error={failed.error} retry={failed.reload} message={failed === manifest ? t("cli.downloadFailed") : undefined} />
      {failed === manifest && alternatives}
    </>
    if (!base || !manifest.data || keys.loading) return <PortalLoading />
    if (demoVersion) return (
      <Section title={t("cli.setupLabel")}>
        <p>{t("cli.demo")}</p>
        <code className="block rounded-md bg-muted p-3 font-mono text-sm">{simpleSetupCommand("https://gateway.example", client)}</code>
        <p><LocalDemoLink /></p>
        <Intro />
      </Section>
    )
    if (!cliAvailable(manifest.data)) return (
      <PortalEmpty title={t("cli.none")}>{alternatives}</PortalEmpty>
    )
    const computers = keys.data?.cli_computers ?? 0
    const command = everydayCommands(base).find(([id]) => id === shown)![1]
    const line = installCommand(base, os)

    const install = (
      <div className="space-y-2">
        {base.startsWith("http://") && !isLoopbackHttp(base) && <p className="text-warning">{t("reference.http")}</p>}
        <div>
          <OsToggle attached value={os} onChange={(next) => { setOS(next); persistOS(next) }} />
          {builds.length && line
            ? <CommandLine tabbed primary key={line} label={t("cli.installLabel")} value={line} onCopy={() => persistOS(os)} />
            : <div className="space-y-1 rounded-lg rounded-ss-none border border-input p-3">
              <p>{t("cli.missing", t(`tools.os.${os}`))}</p>
              <a className={link} href={back}>{t("cli.elsewhere")}</a>
            </div>}
        </div>
        {builds.length > 0 && <div className="flex flex-wrap items-center gap-x-4">
          <p className="text-muted-foreground">{t("cli.installHint")}</p>
          <OtherWays key={os} panel={downloadPanel} base={base} builds={builds} system={t(`tools.os.${os}`)} />
        </div>}
      </div>
    )
    const commands = (
      <Commands base={base} value={shown} onChange={(id) => { setShown(id); terminal.current?.scrollIntoView({ block: "nearest" }) }} />
    )
    // Someone sent here to install finds the installation first, on any computer.
    const known = computers > 0 && !requested
    const left = "min-w-0 lg:col-span-3 lg:col-start-1"
    const terminalBox = (
      <div className="min-w-0 lg:col-span-2 lg:col-start-4 lg:row-span-4 lg:row-start-1">
        <div className="lg:sticky lg:top-20">
          <Terminal ref={terminal} command={command} output={sampleOutput(base, command)} table={shown === "usage" || shown === "models"} />
        </div>
      </div>
    )
    return (
      <div data-state="ready" className="grid gap-8 lg:grid-cols-5">
        <div className={`space-y-6 ${left}`}>
          {known
            ? <Section title={t("cli.commands")}>
              <p className="flex flex-wrap items-center gap-x-3">
                <StatusDot tone="ok" label={computers === 1 ? t("cli.signedInOne") : t("cli.signedIn", computers.toLocaleString(locale))} />
                <a className={link} href="/keys?q=-tollarch">{t("cli.signedInKeys")}</a>
              </p>
              {commands}
            </Section>
            : <><Intro />{install}</>}
        </div>
        {/* On a phone the sample stands right below the commands that change it. */}
        {known && terminalBox}
        <div className={left}><Section title={t("cli.setup")}>
          {requested
            ? <Button asChild variant="outline"><a href={back}>{t("cli.back")}</a></Button>
            : <>
              <div className="flex flex-col gap-2 md:flex-row md:items-center">
                <Select value={client} onValueChange={(id) => {
                  const next = id as SetupClient
                  setClientEdited(true)
                  setClient(next)
                  persistClient(next, os)
                }}>
                  <SelectTrigger aria-label={t("cli.client")} className="w-full md:w-48"><SelectValue>{names[client]}</SelectValue></SelectTrigger>
                  <SelectContent>{toolClients.map((id) => <SelectItem key={id} value={id}>{names[id]}</SelectItem>)}</SelectContent>
                </Select>
                <div className="min-w-0 flex-1"><CommandLine key={client} label={t("cli.setupLabel")} value={simpleSetupCommand(base, client)} onCopy={() => persistClient(client, os)} /></div>
              </div>
              <p className="text-muted-foreground">{t("cli.setupHint")} <a className={link} href={back}>{t("cli.choose")}</a></p>
            </>}
        </Section></div>
        <div className={left}>
          {known
            ? <Section title={t("cli.another")}>{install}</Section>
            : <Section title={t("cli.commands")}>{commands}</Section>}
        </div>
        {!known && terminalBox}
        <dl className={`space-y-4 border-t pt-4 ${left}`}>
          <div className="flex flex-col gap-x-4 md:flex-row">
            <dt className="font-semibold md:w-20 md:shrink-0 md:py-2">{t("cli.update")}</dt>
            <dd className="min-w-0">
              <div className="text-xs"><CopyValue iconOnly label={t("cli.update")} value={updateCommand(base)} /></div>
              {manifest.data.version && <p className="text-muted-foreground">{t("cli.version", manifest.data.version)}</p>}
            </dd>
          </div>
          <div className="flex flex-col gap-x-4 md:flex-row">
            <dt className="font-semibold md:w-20 md:shrink-0 md:py-2">{t("cli.remove")}</dt>
            <dd className="min-w-0">
              <div className="text-xs"><CopyValue iconOnly key={os} label={t("cli.remove")} value={removeCommand(os)} /></div>
              <p className="text-muted-foreground">
                {t("cli.removeHint")} {os === "windows" ? t("cli.removePathWindows") : t("cli.removePath", os === "macos" ? "~/.zshrc" : t("cli.profilesLinux"))}
              </p>
              <a className={link} href="/keys?q=-tollarch">{t("cli.revoke")}</a>
            </dd>
          </div>
        </dl>
      </div>
    )
  }

  return <PortalPage ref={page} title={title} testId="cli-page">{content()}</PortalPage>
}
