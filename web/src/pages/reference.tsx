import { PortalPage, PortalTabs } from "@/components/portal"
import { useI18n } from "@/i18n"
import { usePortal } from "@/lib/portal"
import { validOwner, type Profile } from "./keys/data"
import { resources } from "./keys/resources"
import { DirectoryView, ReferenceContent } from "./reference/blocks"
import { switchSetupTab } from "./reference/navigation"

export default function ReferencePage({ hash = "", title }: { hash?: string; title?: string }) {
  const { t } = useI18n()
  const mcpProfile = usePortal<Profile & { capability_hub?: boolean }>("/portal/api/me", 0, validOwner)
  const hub = mcpProfile.data?.capability_hub === true && !!resources(mcpProfile.data.capabilities)?.length
  const query = new URLSearchParams(hash.split("?")[1])
  return (
    <PortalPage title={title ?? t("nav.member-connect")} testId="reference-page">
      <PortalTabs
        tabs={[
          { id: "wizard", label: t("tools.tab_wizard") },
          ...(hub ? [{ id: "mcp", label: t("tools.tab_mcp") }] : []),
          { id: "api", label: t("tools.tab_api") },
        ]}
        active="api"
        onChange={(id) => { if (id !== "api") switchSetupTab(id) }}
        label={t("tools.tabs_label")}
      />
      <DirectoryView>{(base, models) => <ReferenceContent key={hash} base={base} models={models} query={query} />}</DirectoryView>
    </PortalPage>
  )
}
