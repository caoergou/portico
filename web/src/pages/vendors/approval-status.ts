import type { Subscription } from "./contract"

export const subscriptionStates = {
  approved: "vendors.subA", none: "vendors.subN", revoked: "vendors.subR",
  unknown: "vendors.subU", attention: "vendors.subCheck",
  restricted: "vendors.subRestricted", invalidated: "vendors.subInvalid",
} as const

export function approvalStatus(sub: Pick<Subscription, "restricted" | "state" | "approved_at" | "attention">) {
  if (sub.restricted) return "restricted"
  if (sub.attention) return "attention"
  if (sub.state === "none" && sub.approved_at) return "invalidated"
  return sub.state
}

// The account is part of the address, even when a list is filtered or the browser reloads.
export function distributionField(id: string) {
  return "distribution." + id
}

export function withoutDistribution(params: URLSearchParams) {
  for (const field of [...params.keys()]) {
    if (field === "distribution" || field.startsWith("distribution.")) params.delete(field)
  }
}

type NamedAccount = { id: string; name: string }

// Keep ordinary names short. A filtered view must still disambiguate names
// against the full list the administrator can choose from.
export function subscriptionAccountLabel(account: NamedAccount, accounts: NamedAccount[]) {
  const { name, id } = account
  return name !== id && accounts.some(a => a.name === name && a.id !== id) ? name + " · " + id : name
}
