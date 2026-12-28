import { PortalError, portalJSON } from "@/lib/portal"
import { accountPath } from "./contract"

type Action = "approve" | "revoke"
export type Receipt = { status: "approved" | "revoked" | "unconfirmed"; revision: number }

function reference() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, "0")).join("")
}

// Keep only the opaque receipt reference. A closed tab, a disabled storage
// API or a sign-in change cannot turn this reference into permission.
const pending = new Map<string, string>()
function remember(path: string, operation?: string) {
  if (operation) pending.set(path, operation)
  else pending.delete(path)
  try {
    if (operation) sessionStorage.setItem(path, operation)
    else sessionStorage.removeItem(path)
  } catch { /* In-memory recovery is still available in this tab. */ }
}

export function pendingOperation(id: string) {
  const path = accountPath(id)
  let operation = pending.get(path)
  try { operation ??= sessionStorage.getItem(path) ?? undefined } catch { /* Storage disabled. */ }
  return operation && /^[0-9a-f]{32}$/.test(operation) ? operation : undefined
}

// Only a deliberate return to a fresh review can abandon an unconfirmed ID.
export function startNewReview(id: string) {
  remember(accountPath(id))
}

export async function checkSubscriptionSave(id: string) {
  const path = accountPath(id)
  const operation = pendingOperation(id)
  if (!operation) return
  const result = await portalJSON<Receipt>(path + "/subscription-operations/" + operation, {
    validate: r => r?.status === "unconfirmed" ? r.revision === 0 :
      (r?.status === "approved" || r?.status === "revoked") && Number.isSafeInteger(r.revision) && r.revision > 0,
  })
  // A read can reach the database ahead of the original commit.
  if (result.status !== "unconfirmed" && pendingOperation(id) === operation) remember(path)
  return result
}

// A network failure can follow a committed change. Query that exact change
// before offering a new review. Never send a second approval automatically.
export async function saveSubscription(account: { id: string; revision: number }, decision: { action: Action; revision: number } & Record<string, unknown>) {
  const path = accountPath(account.id)
  const status = decision.action === "approve" ? "approved" : "revoked"
  const revision = decision.revision + 1
  const previous = await checkSubscriptionSave(account.id)
  if (previous?.status === "unconfirmed") throw new PortalError(0, "")
  if (previous?.status === status && previous.revision === revision) return
  const operation = reference()
  remember(path, operation)
  try {
    await portalJSON<{ id: string; subscription?: { revision: number; state: string } }>(path, {
      method: "PUT",
      body: { id: account.id, revision: account.revision, subscription_consent: { ...decision, operation_id: operation } },
      validate: value => value.id === account.id && value.subscription?.revision === revision && value.subscription.state === status,
    })
    remember(path)
  } catch (error) {
    if (error instanceof PortalError && error.status >= 400 && error.status < 500 && error.status !== 408) {
      remember(path)
      throw error
    }
    const result = await checkSubscriptionSave(account.id)
    if (result?.status !== status || result.revision !== revision) throw error
  }
}
