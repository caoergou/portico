import { PortalErrorView, PortalLoading, PortalPage } from "@/components/portal"
import { useI18n } from "@/i18n"
import { hasPortalKey, usePortal } from "@/lib/portal"
import { canAdminister, type Me } from "@/lib/session"
import type { PageProps } from "."
import { SignIns, useSignIns } from "./people/sign-ins"

const validMe = (m: Me) => typeof m?.principal?.user === "string" && !!m.principal.user

const OwnSignIns = () => <SignIns read={useSignIns()} everywhere="others" />

/** Who is signed in, and where. */
export default function Account({ title }: PageProps) {
  const { t } = useI18n()
  const me = usePortal<Me>("/portal/api/me", 0, validMe)
  const who = me.data?.principal
  return <PortalPage testId="account-page" title={title}>
    <div className="space-y-8">
      {who ? <div className="wrap-anywhere">
        <p className="font-semibold">{who.name || who.user}</p>
        <p className="text-muted-foreground">{who.email || who.user} · {t(canAdminister(me.data!) ? "shell.admin_role" : "shell.member_role")}</p>
      </div> : me.error ? <PortalErrorView error={me.error} retry={me.reload} /> : <PortalLoading />}
      {hasPortalKey() ? <p className="text-muted-foreground">{t("devices.account")}</p> : <OwnSignIns />}
    </div>
  </PortalPage>
}
