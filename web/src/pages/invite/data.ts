import { PortalError, portalJSON } from "@/lib/portal"

type Kind = "invite" | "reset"
type Details = { email: string; group?: string; group_label?: string; name?: string }
export type Token = { current: string }

export function discard(token: Token) {
  token.current = ""
}

export async function inspectLink(token: Token, kind: Kind, signal: AbortSignal) {
  if (!token.current) throw new PortalError(404, "")
  return portalJSON<Details>("/auth/account-link/status", {
    method: "POST",
    body: { token: token.current, kind },
    signal,
    validate: (info) =>
      typeof info?.email === "string"
      && !!info.email
      && (info.group === undefined || typeof info.group === "string")
      && (info.group_label === undefined || typeof info.group_label === "string")
      && (info.name === undefined || typeof info.name === "string"),
  })
}

export async function redeemLink(token: Token, kind: Kind, password: string, signal: AbortSignal, name?: string) {
  if (!token.current) throw new PortalError(404, "")
  const trimmedName = name?.trim() ?? ""
  const body = kind === "invite" && trimmedName
    ? { token: token.current, password, name: trimmedName }
    : { token: token.current, password }
  await portalJSON(kind === "reset" ? "/auth/password/reset" : "/auth/invite/accept", {
    method: "POST", body, signal, validate: (value) => value === undefined,
  })
  discard(token)
}
