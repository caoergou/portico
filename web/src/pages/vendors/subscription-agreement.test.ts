import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { ContractNotice, validAgreement, requestForm, type AgreementReview } from "./subscription-agreement"
import { approvalStatus } from "./approval-status"

const scope = { binding: "sub_" + "a".repeat(32), targets: [{ endpoint: "https://example.org", upstream: "safe", protocol: "openai-chat" }] }
const agreement = {
  product: "<Studio>", region: "Shanghai", reviewed: "2026-10-01", expires_at: "2027-10-01T00:00:00Z",
  terms_url: "https://example.org/terms", use: "organization_members" as const,
  plan_fee: { currency: "USD", micros: 12500000, period: "month" as const },
}
function render(preview: AgreementReview, locale = "en") {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  const children = h(ContractNotice, { preview })
  return renderToStaticMarkup(h(I18nProvider, { children }))
}
afterEach(() => vi.unstubAllGlobals())

it("requires agreement evidence even when a server response claims the account can be approved", () => {
  const valid = { can_approve: true, agreement, review_scope: scope }
  expect(validAgreement(valid)).toBe(true)
  expect(validAgreement({ ...valid, blocked: "extra_cost" })).toBe(false)
  expect(validAgreement({ can_approve: true })).toBe(false)
  expect(validAgreement({ ...valid, agreement: { ...agreement, terms_url: "javascript:alert(1)" } })).toBe(false)
  expect(render(valid)).toContain("&lt;Studio&gt;")
  expect(render(valid)).toContain("$12.50 / month")
  expect(render(valid, "zh-CN")).toContain("仅限成员")
})

it("explains a service conflict without suggesting that a new approval can override it", () => {
  const html = render({ blocked: "automation_conflict", review_scope: scope })
  expect(html).toContain("without service accounts")
  expect(html).not.toContain("Download")
  expect(approvalStatus({ state: "approved", attention: "expired" })).toBe("attention")
})

it("exports a verification request with no caller list, key, permission or spending claim", () => {
  const target = { ...scope.targets[0], extra: "not-in-form" }
  const form = requestForm({ ...scope, targets: [target] })
  expect(form.targets).toEqual(scope.targets)
  expect(form.use + form.overage + form.balance_debit + form.automatic_purchase).toBe("")
  expect(render({ blocked: "unverified", review_scope: scope }, "zh-CN")).toContain("下载核验清单")
})

it("distinguishes a missing fee from zero and shows both spending stops", () => {
  const missing = { can_approve: true, agreement: { ...agreement, plan_fee: undefined }, review_scope: scope }
  expect(render(missing)).toContain("Plan fee unknown")
  expect(render(missing, "zh-CN")).toContain("套餐费未知")
  const free = { ...agreement, plan_fee: { ...agreement.plan_fee, micros: 0 } }
  const html = render({ ...missing, agreement: free })
  expect(html).toContain("$0.00 / month")
  expect(html).not.toContain("Plan fee unknown")
  expect(html).toContain("Auto-purchase off")
  expect(html).toContain("Balance debit off")
})

it("identifies the approved plugin and refuses incomplete activations", () => {
  const provider_plugin = { id: "studio.plan", version: "1.2.3", activation: 2, digest: "a".repeat(64), origin: "b".repeat(64) }
  const valid = { can_approve: true, agreement, review_scope: scope, provider_plugin }
  expect(validAgreement(valid)).toBe(true)
  expect(validAgreement({ ...valid, provider_plugin: { ...provider_plugin, activation: 0 } })).toBe(false)
  expect(validAgreement({ ...valid, provider_plugin: { ...provider_plugin, digest: "" } })).toBe(false)
  expect(render(valid)).toContain("studio.plan")
  expect(render(valid)).toContain("1.2.3")
  expect(render({ blocked: "preset_unavailable" }, "zh-CN")).toContain("插件版本")
})

it("prepares an exact reference for the operator without granting any permission", () => {
  const provider_plugin = { id: "studio.plan", version: "1.2.3", activation: 2, digest: "a".repeat(64), origin: "b".repeat(64) }
  expect(validAgreement({ blocked: "preset_unavailable", can_approve: false, review_scope: scope, provider_plugin })).toBe(true)
  const form = requestForm(scope, "", { ...provider_plugin, key: "never copied" } as typeof provider_plugin)
  expect(form).toMatchObject({ provider_plugin, use: "", overage: "" })
  expect(JSON.stringify(form)).not.toContain("never copied")
})

it("only offers a verification form when the requested preset has a current activation", () => {
  const blocked = { blocked: "preset_unavailable" as const, review_scope: scope }
  expect(render(blocked, "zh-CN")).not.toContain("下载核验清单")
  const provider_plugin = { id: "studio.plan", version: "1.2.3", activation: 2, digest: "a".repeat(64), origin: "b".repeat(64) }
  const html = render({ ...blocked, provider_plugin }, "zh-CN")
  expect(html).toContain("下载核验清单")
  expect(html).toContain("请运维核验")
})

it("accepts the HTTPS scheme in any case without allowing plain HTTP", () => {
  const check = (terms_url: string) =>
    validAgreement({ can_approve: true, agreement: { ...agreement, terms_url }, review_scope: scope })
  expect(check("http://example.org/terms")).toBe(false)
  expect(check("HTTPS://example.org/terms")).toBe(true)
  expect(check("hTTps://example.org/terms")).toBe(true)
})
