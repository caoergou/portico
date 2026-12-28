import { afterEach, expect, it, vi } from "vitest"
import type { Account, Preset } from "./contract"
import { AccountSaveError } from "./actions"
import { nameConflict, rejectedDraft, clearDraft, modelNames, pendingDraft, reserveDraft, addSubscriptionPath, customPlanURL, planAt, planKey, planLink, planModels, planOptions, readyForReview } from "./subscription-onboarding"

const base = "https://studio.example.org/plan"
const preset: Preset = {
  id: "studio", name: "Studio", group: "other", deployments: [], model_catalog: true,
  regions: [
    { name: "Public", endpoints: { "openai-chat": "https://studio.example.org/v1" } },
    { name: "Personal", endpoints: { "openai-chat": base }, default_billing_mode: "subscription_quota", restricted: true,
      subscription_terms: "https://studio.example.org/terms" },
    { name: "Team", endpoints: { "openai-chat": base + "/team" }, default_billing_mode: "subscription_quota" },
  ],
}

it("separates metered endpoints, restrictions and organization plans before asking for a key", () => {
  expect(planOptions([preset], "en")).toMatchObject([
    { id: "studio/Team", restricted: false },
    { id: "studio/Personal", restricted: true, terms: "https://studio.example.org/terms" },
  ])
  expect(planAt([preset], base + "/")).toBe(preset)
  expect(planAt([preset], "https://studio.example.org/v1")).toBeUndefined()
  expect(planLink([preset], base)).toBe(addSubscriptionPath + "?plan=studio%2FPersonal")
  expect(planLink([preset], base + "?key=local")).toBe(addSubscriptionPath)
  expect(planLink([], base)).toBe(addSubscriptionPath)
})

it("does not accept a preset, insecure address or embedded credentials in the custom form", () => {
  for (const value of [base, base + "/", "http://studio.example.org/v1", "https://a:b@studio.example.org", base + "?key=local", base + "#x"]) {
    expect(customPlanURL([preset], value), value).toBe(false)
  }
  expect(customPlanURL([preset], "https://team.example.org/v1")).toBe(true)
  expect(customPlanURL([], "https://studio.example.org/v1", "anthropic")).toBe(false)
  expect(customPlanURL([], "https://studio.example.org", "anthropic")).toBe(true)
  expect(customPlanURL([], "https://studio.example.org/v1/responses", "openai-responses")).toBe(false)
  expect(planKey("")).toBe(false)
  expect(planKey("do not paste a configuration")).toBe(false)
  expect(planKey('{"type":"service_account"}')).toBe(false)
  expect(planModels("name-a，name-b name-b,name-a")).toEqual(["name-a", "name-b"])
  expect(planModels("x".repeat(257))).toEqual([])
})

it("continues only with the reviewed models, disabled, on a pending subscription", () => {
  const account = { billing_mode: "subscription_quota", subscription: { state: "none" }, has_secret: true,
    deployments: [{ upstream_model: "m", protocol: "anthropic", public_model: "public", enabled: false }] } as Account
  expect(readyForReview(account, new Map([["m", "public"]]), "anthropic")).toBe(true)
  expect(readyForReview(account, new Map([["n", "public"]]), "anthropic")).toBe(false)
  for (const change of [{ billing_mode: "paygo" }, { has_secret: false }, { subscription: { state: "approved" } },
    { subscription: { state: "none", restricted: "policy" } }, { deployments: [{ ...account.deployments[0], enabled: true }] }]) {
    expect(readyForReview({ ...account, ...change } as Account, new Map([["m", "public"]]), "anthropic")).toBe(false)
  }
})

it("asks for a separate public name on an API collision without splitting subscriptions", () => {
  const account = (mode: string, name: string) => ({ billing_mode: mode, deployments: [{ public_model: name }] } as Account)
  const accounts = [account("paygo", "studio"), account("subscription_quota", "team")]
  const names = ["team", "studio"]
  expect(modelNames(names, accounts, new Map(), false).rename).toEqual(["studio"])
  for (const name of ["team", "studio", "bad/name"]) {
    expect(modelNames(names, accounts, new Map([["studio", name]]), false).targets.size).toBe(1)
  }
  expect([...modelNames(names, accounts, new Map([["studio", "studio-pro"]]), false).targets]).toEqual([
    ["team", "team"], ["studio", "studio-pro"],
  ])
  expect(modelNames(["new"], [], new Map(), true).rename).toEqual(["new"])
})

it("keeps an edited public name when the server conflict clears or another field fails validation", () => {
  for (const conflict of [true, false]) {
    for (const value of ["studio-plan", ""]) {
      const { rename, targets } = modelNames(["studio"], [], new Map([["studio", value]]), conflict)
      expect(rename).toEqual(["studio"])
      expect(targets.get("studio")).toBe(value || undefined)
    }
  }
})

afterEach(() => vi.unstubAllGlobals())

it("reserves only an account ID until the save can be read back", () => {
  const store = new Map<string, string>()
  vi.stubGlobal("sessionStorage", { getItem: store.get.bind(store), setItem: store.set.bind(store), removeItem: store.delete.bind(store) })
  const { id } = reserveDraft()!
  expect(id).toMatch(/^[0-9a-f]{24}$/)
  expect([...store.values()]).toEqual([id])
  clearDraft("unrelated")
  const retry = reserveDraft()!
  expect(retry).toEqual({ id, recovered: true })
  for (const [code, message] of [
    [409, "channel conflict: subscription draft needs an independent model name"],
    [409, 'channel conflict: model "studio" conflicts with a model slot'],
    [400, "public_model conflicts with an existing model; choose another name."],
  ] as const) {
    const error = new AccountSaveError(code, "", { message })
    expect(nameConflict(error)).toBe(true)
    expect(rejectedDraft(retry, error)).toBe(true)
    expect(reserveDraft()).toEqual(retry)
  }
  expect(rejectedDraft(retry, new AccountSaveError(400, ""))).toBe(true)
  expect(rejectedDraft(retry, new AccountSaveError(409, ""))).toBe(false)
  expect(pendingDraft()).toBe(id)
  clearDraft(id)
  expect(pendingDraft()).toBeUndefined()
  const fresh = reserveDraft()!
  expect(rejectedDraft(fresh, new AccountSaveError(400, ""))).toBe(true)
  expect(pendingDraft()).toBeUndefined()
  vi.stubGlobal("sessionStorage", { setItem() { throw new Error() } })
  expect(reserveDraft()).toBeUndefined()
})
