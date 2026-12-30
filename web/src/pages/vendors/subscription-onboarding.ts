import { addressConflict, credentialKind, endpoint, isSubscriptionRegion, regionChoiceValue, randomID, validKey, validModel } from "./account"
import { AccountSaveError, publicAlias } from "./actions"
import { MAX_SELECTION, type Account, type Preset } from "./contract"
import { presetDisplayName, regionDisplayName } from "./mainstream"

export const addSubscriptionPath = "/vendors/new/subscription"

export type Plan = {
  id: string; name: string; provider: string; base: string; restricted: boolean; terms?: string
}

export function planOptions(presets: Preset[], locale: string): Plan[] {
  return presets.flatMap(p => (p.regions ?? []).flatMap(region => {
    const base = regionChoiceValue(region)
    if (region.default_billing_mode !== "subscription_quota" || !region.endpoints["openai-chat"]) return []
    return [{
      id: p.id + "/" + region.name, provider: p.id, name: presetDisplayName(p, locale) + " · " + regionDisplayName(region, locale),
      base, restricted: !!region.restricted, terms: region.subscription_terms?.startsWith("https://") ? region.subscription_terms : undefined,
    }]
  })).sort((a, b) => Number(a.restricted) - Number(b.restricted))
}

export function planAt(presets: Preset[], base: string) {
  return presets.find(p => isSubscriptionRegion(p, base))
}

// Only a public preset and region may cross the boundary. In particular,
// never copy Smart Paste, a custom address, credentials or audience settings.
export function planLink(presets: Preset[], base: string) {
  const plan = planOptions(presets, "en").find(p => p.base.replace(/\/+$/, "") === base.trim().replace(/\/+$/, ""))
  return plan ? addSubscriptionPath + "?plan=" + encodeURIComponent(plan.id) : addSubscriptionPath
}

export function planModels(value: string) {
  const ids = Array.from(new Set(value.trim().split(/[\s,，]+/).filter(Boolean)))
  return ids.length <= MAX_SELECTION && ids.every(validModel) ? ids : []
}

export function planKey(key: string) {
  return validKey(key) && credentialKind(key) === "token" && !/[\s{}]/.test(key)
}

// An unlisted organization agreement may have a custom endpoint. Recognized
// subscription endpoints always go through the corresponding preset.
export function customPlanURL(presets: Preset[], value: string, protocol = "openai-chat") {
  const url = endpoint(value)
  const path = url?.pathname.replace(/\/+$/, "") ?? ""
  if (protocol === "anthropic" && /\/(v1|messages)$/.test(path) ||
    protocol === "openai-chat" && path.endsWith("/chat/completions") ||
    protocol === "openai-responses" && path.endsWith("/responses") ||
    protocol === "gemini" && /\/(models|openai)(\/|$)|:(streamGenerateContent|generateContent|countTokens)/.test(path)) return false
  return !!url && (url.protocol === "https:" || ["localhost", "127.0.0.1", "[::1]"].includes(url.hostname)) &&
    !planAt(presets, value) && !addressConflict(value, undefined, undefined, protocol)
}

export function readyForReview(account: Account, targets: Map<string, string>, protocol: string) {
  return account.billing_mode === "subscription_quota" && account.has_secret &&
    account.subscription?.state === "none" && !account.subscription.restricted &&
    targets.size > 0 && account.deployments.length === targets.size && [...targets].every(([model, name]) => account.deployments.some(d =>
      d.upstream_model === model && d.public_model === name && d.protocol === protocol && !d.enabled))
}

// Do not reserve the name of an existing API. Keep identical models on
// different subscription accounts together. The server rechecks at commit.
export function modelNames(models: string[], accounts: Account[], aliases: Map<string, string>, conflict: boolean) {
  const occupied = new Set(accounts.filter(a => a.billing_mode !== "subscription_quota").flatMap(a => a.deployments.map(d => d.public_model)))
  const targets = new Map<string, string>()
  const rename: string[] = []
  const seen = new Set<string>()
  for (const model of models) {
    let name = publicAlias(model)
    if (!name || occupied.has(name) || seen.has(name) || conflict || aliases.has(model)) {
      rename.push(model)
      name = aliases.get(model)?.trim() ?? ""
    }
    if (/^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/.test(name) && !occupied.has(name) && !seen.has(name)) {
      seen.add(name)
      targets.set(model, name)
    }
  }
  return { targets, rename }
}

// Idempotent account identity for the two writes. A lost response, including
// one followed by a stale replica read, must never allocate a new account.
const receipt = "tollarch.subscription.onboarding.v1"

export function pendingDraft() {
  try {
    const id = sessionStorage.getItem(receipt)
    if (id && /^[a-f0-9]{24}$/.test(id)) return id
  } catch { /* Do not send a write without a recoverable ID. */ }
}

export function reserveDraft() {
  const recovered = pendingDraft()
  const id = recovered ?? randomID()
  try {
    sessionStorage.setItem(receipt, id)
    if (pendingDraft() === id) return { id, recovered: !!recovered }
  } catch { /* Storage disabled. */ }
}

export function clearDraft(id: string) {
  if (id !== pendingDraft()) return
  try { sessionStorage.removeItem(receipt) } catch { /* A later read can recover it again. */ }
}

export function nameConflict(error: unknown) {
  return error instanceof AccountSaveError && (error.messageKey === "vendors.startConflict" || error.messageKey === "vendors.modelInUse")
}

// A definitive refusal applies only to this attempt. An earlier attempt
// using the same ID could already have committed on a different replica.
export function rejectedDraft(ticket: { id: string; recovered: boolean }, error: unknown) {
  if (!(error instanceof AccountSaveError) || !error.rejected || (error.status === 409 && !nameConflict(error))) return false
  if (!ticket.recovered) clearDraft(ticket.id)
  return true
}
