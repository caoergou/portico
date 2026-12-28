import { expect, it } from "vitest"
import type { ProviderHealth } from "../status/health"
import { accountHealth } from "./account-state"
import type { Account, Directory } from "./contract"

const health: ProviderHealth = { connection: "a", name: "A", state: "failing", models: 1, failing: 1, requests: 0, failures: 0, failure_rate: 0, p50_latency_ms: null, p95_latency_ms: null }
const directory = (state: ProviderHealth["state"]) => ({ health_verdict: { providers: [{ ...health, state }] } }) as unknown as Directory
const account = (...enabled: boolean[]) => ({ id: "a", deployments: enabled.map((on) => ({ enabled: on })) }) as unknown as Account

it("shows the verdict of the gateway, except right after the account was turned off or on", () => {
  expect(accountHealth(account(true), directory("failing"))?.state).toBe("failing")
  expect(accountHealth(account(), directory("unknown"))?.state).toBe("unknown")
  // The account was just turned off, or on, and the directory is from before.
  expect(accountHealth(account(false, false), directory("working"))?.state).toBe("disabled")
  expect(accountHealth(account(true, false), directory("disabled"))).toBeUndefined()
  expect(accountHealth({ ...account(true), id: "b" }, directory("working"))).toBeUndefined()
  expect(accountHealth(account(true), {} as Directory)).toBeUndefined()
})
