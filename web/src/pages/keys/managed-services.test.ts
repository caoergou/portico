import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import * as portal from "@/lib/portal"
import { changeManagedKey, ManagedServiceContents, ManagedServices, managedServicesPath, validManagedServices, type ManagedService, type ManagedServicesData } from "./managed-services"

const account: ManagedService = { id: "svc&one", name: "Weekly <img>", disabled: false, revision: 2,
  keys: [{ id: "key&one", name: "Scheduler", prefix: "ptc_public" }] }
const ready = () => ({ service_accounts: [account], requests: [
  { id: "request-1", name: "Awaiting approval", status: "pending" as const, revision: 1 },
  { id: "request-2", name: "Declined job", status: "rejected" as const, revision: 2 },
] })
function render(component: typeof ManagedServices | typeof ManagedServiceContents) {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  return renderToStaticMarkup(h(I18nProvider, { children: h(component) }))
}
function list(data?: ManagedServicesData, error: Error | null = null, loading = false) {
  return vi.spyOn(portal, "usePortal").mockReturnValue({ data, loading, error, reload: vi.fn() })
}
afterEach(() => {
  portal.setPortalKey("")
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it("keeps the entry folded and makes no account read before it is opened", () => {
  const reads = list(ready())
  const html = render(ManagedServices)
  expect(html).toContain("My service accounts")
  expect(html).not.toContain("<details open")
  expect(html).not.toContain("service-request-form")
  expect(reads).not.toHaveBeenCalled()
})

it("renders purpose-only requests, escaped account names and masked metadata", () => {
  list(ready())
  const html = render(ManagedServiceContents)
  expect(html).toContain("Awaiting approval")
  expect(html).toContain("Declined job")
  expect(html).toContain("Weekly &lt;img&gt;")
  expect(html).toContain("Scheduler")
  expect(html.match(/data-testid="service-request-name"/g)).toHaveLength(1)
  expect(html).not.toMatch(/<img|\/admin\/api|\/people|service-key-secret|Enable account|Disable account/)
})

it("shows the pending job once without asking the member to apply again", () => {
  list({ service_accounts: [], requests: [ready().requests[0]] })
  const html = render(ManagedServiceContents)
  expect(html).toContain("Awaiting approval")
  expect(html).not.toContain("No service accounts assigned")
})

it("does not turn old approved requests into account-management rights", () => {
  list({ service_accounts: [], requests: [{ id: "former", name: "Transferred job", status: "approved", revision: 4 }] })
  const html = render(ManagedServiceContents)
  expect(html).toContain("No service accounts assigned")
  expect(html).not.toMatch(/Transferred job|service-key-issue|service-key-revoke/)
})

it("keeps write controls out of unreadable lists and allows only revocation on a disabled account", () => {
  const reads = list(undefined, new portal.PortalError(503, "read-id"))
  const failed = render(ManagedServiceContents)
  expect(failed).toContain("read-id")
  expect(failed).not.toMatch(/service-request-form|service-key-issue|service-key-revoke/)
  reads.mockReturnValue({ data: { ...ready(), service_accounts: [{ ...account, disabled: true }] }, loading: false, error: null, reload: vi.fn() })
  const disabled = render(ManagedServiceContents)
  expect(disabled).toContain("Disabled by an administrator")
  expect(disabled).not.toContain('data-testid="service-key-issue"')
  expect(disabled).toContain('data-testid="service-key-revoke"')
  expect(disabled).not.toMatch(/<button[^>]*data-testid="service-key-revoke"[^>]*disabled=""/)
})

it("retains key controls when only the application history is unavailable", () => {
  const data = { ...ready(), requests: null }
  expect(validManagedServices(data)).toBe(true)
  list(data)
  const html = render(ManagedServiceContents)
  expect(html).toContain("Could not load your service account requests")
  expect(html).not.toContain("service-request-submit")
  expect(html).toContain("service-key-revoke")
})

it("rejects malformed scopes, duplicate IDs and invalid revisions", () => {
  expect(validManagedServices(ready())).toBe(true)
  for (const bad of [null, {}, { ...ready(), service_accounts: [null] },
    { ...ready(), service_accounts: [account, account] }, { ...ready(), service_accounts: [{ ...account, revision: -1 }] },
    { ...ready(), service_accounts: [{ ...account, id: "../other" }] },
    { ...ready(), service_accounts: [{ ...account, keys: [account.keys[0], account.keys[0]] }] },
    { ...ready(), requests: [{ ...ready().requests[0], status: "unexpected" }] }]) {
    expect(validManagedServices(bad as ManagedServicesData)).toBe(false)
  }
})

it("rechecks current management and revision without sending a write for lost, disabled or changed accounts", async () => {
  const api = vi.spyOn(portal, "portalJSON")
  const signal = new AbortController().signal
  await expect(changeManagedKey({ ...account, disabled: true }, "job", signal)).rejects.toMatchObject({ status: 403 })
  expect(api).not.toHaveBeenCalled()
  for (const [accounts, status] of [[[], 403], [[{ ...account, disabled: true }], 403], [[{ ...account, revision: 3 }], 409]] as const) {
    api.mockClear()
    api.mockResolvedValue({ service_accounts: accounts, requests: [{ id: "r", name: account.name, status: "approved", revision: 1 }] })
    await expect(changeManagedKey(account, "job", signal)).rejects.toMatchObject({ status })
    expect(api).toHaveBeenCalledTimes(1)
    expect(api).toHaveBeenCalledWith(managedServicesPath, expect.objectContaining({ signal }))
  }
})

it("uses only the member endpoints and the reviewed revision for issue and revoke", async () => {
  const signal = new AbortController().signal
  const issued = { key: "one-time-test-value", meta: { id: "new-key", name: "job", prefix: "ptc_meta" }, revision: 3 }
  const api = vi.spyOn(portal, "portalJSON").mockResolvedValueOnce(ready()).mockResolvedValueOnce(issued)
  await expect(changeManagedKey(account, " job ", signal)).resolves.toEqual(issued)
  expect(api).toHaveBeenLastCalledWith("/portal/api/service-accounts/svc%26one/keys", expect.objectContaining({
    method: "POST", body: { revision: 2, name: "job" }, signal,
  }))
  api.mockResolvedValueOnce(ready()).mockResolvedValueOnce({ revision: 3 })
  await changeManagedKey(account, "", signal, account.keys[0])
  expect(api).toHaveBeenLastCalledWith("/portal/api/service-accounts/svc%26one/keys/key%26one", expect.objectContaining({
    method: "DELETE", body: { revision: 2 }, signal,
  }))
  const disabled = { ...account, disabled: true }
  api.mockResolvedValueOnce({ ...ready(), service_accounts: [disabled] }).mockResolvedValueOnce({ revision: 3 })
  await changeManagedKey(disabled, "", signal, account.keys[0])
  expect(api).toHaveBeenLastCalledWith("/portal/api/service-accounts/svc%26one/keys/key%26one", expect.objectContaining({
    method: "DELETE", body: { revision: 2 }, signal,
  }))
})
