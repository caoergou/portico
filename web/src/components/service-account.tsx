import { useI18n } from "@/i18n"
import { INLINE_LINK } from "@/lib/inline-link"
import { cn } from "@/lib/utils"

type T = ReturnType<typeof useI18n>["t"]

/** The gateway's answer about the service account behind an ID: its present name,
 * that it is deleted, or empty when the names could not be read. */
export type ServiceAccount = { name?: string; deleted?: boolean }

export const validServiceAccount = (s?: ServiceAccount) => s === undefined || (!!s && typeof s === "object"
  && (s.name === undefined || typeof s.name === "string") && (s.deleted === undefined || typeof s.deleted === "boolean"))

/** The name, and a note that tells it from a person. Without a name the note says what the ID is of,
 * so that a long ID never pushes the words out of sight. */
export function serviceAccountText(id: string, account: ServiceAccount, t: T) {
  if (!account.name) return { label: t(account.deleted ? "service.deleted" : "service.label"), note: id }
  return { label: account.name, note: t("service.label") }
}

type Sender = { user?: string; service_account?: ServiceAccount }

/** Who sent a request, as one fact in a line of text. */
export function callerText({ user = "", service_account: account }: Sender, names: ReadonlyMap<string, string> | undefined, t: T) {
  if (!account) return names?.get(user) || user
  const { label, note } = serviceAccountText(user, account, t)
  return `${label} · ${note}`
}

/** The service account that sent a request, with a quiet note. `stacked` puts the note on a line
 * of its own; `href` is only used while the account exists. */
export function ServiceAccountName({ id, account, stacked, href }: { id: string; account: ServiceAccount; stacked?: boolean; href?: string }) {
  const { t } = useI18n()
  const { label, note } = serviceAccountText(id, account, t)
  return <>
    {href && account.name ? <a href={href} className={INLINE_LINK}>{label}</a>
      : <span className={stacked ? "line-clamp-2" : undefined}>{label}</span>}
    {" "}<span className={cn("text-xs text-muted-foreground", stacked && "block")}>{note}</span>
  </>
}
