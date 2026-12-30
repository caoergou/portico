import { afterEach, expect, it, vi } from "vitest"
import type { ProviderState } from "../status/health"
import type { FirstRequest } from "./data"
import { validFirstRequest, guideOpen, hideStartup, showStartup, markStartup, setupCommands, startupSteps, configuredOrigin, createAdmin, startupState, startupExtras, inFirstRun } from "./data"

afterEach(() => vi.unstubAllGlobals())

it("copies a command for each installation without relying on a placeholder", () => {
  expect(setupCommands).toEqual({
    docker: "docker exec tollarch tollarch-server setup-token",
    compose: "docker compose exec tollarch tollarch-server setup-token",
    binary: "tollarch-server setup-token",
  })
})

it("trims only surrounding whitespace on the one-time code", async () => {
  vi.stubGlobal("window", { location: { origin: "https://portal.test" } })
  const fetch = vi.fn<typeof window.fetch>().mockResolvedValue(Response.json({ backup_available: true }))
  vi.stubGlobal("fetch", fetch)
  const fields = new FormData()
  fields.set("token", " \n test code \t")
  fields.set("password", " password keeps spaces ")
  expect(await createAdmin(fields, new AbortController().signal)).toBe(true)
  expect(JSON.parse(String(fetch.mock.calls[0][1]?.body))).toMatchObject({
    token: "test code", password: " password keeps spaces ",
  })
})

it("only displays a configured public origin or a known unlocked state", () => {
  expect(configuredOrigin(undefined)).toBeUndefined()
  for (const origin of ["https://portal.test", "http://localhost:8080", "http://[::1]:8888"]) {
    expect(configuredOrigin(origin)).toBe(origin)
  }
  for (const origin of ["", "null", "file:///tmp", "https://user@host", "https://host/path", "//host", "https://host?q=code"]) {
    expect(configuredOrigin(origin)).toBeNull()
  }
})

const provider = (state: ProviderState, name = "Acme", from_config?: boolean) => ({ connection: "c 1", name, state, from_config })
const none: FirstRequest = { answered: false }
const ended = (outcome: string, canceled = false, answered = false): FirstRequest =>
  ({ answered, latest: { request_id: "r&1", outcome, canceled } })
const states = (...input: Parameters<typeof startupState>) => startupState(...input).map(step => step.state)

it("links each step and each optional next step to the page where it is done", () => {
  expect(startupSteps.map(step => step.href)).toEqual(["/vendors?add=1", "/models", "/connect/tools"])
  expect(startupExtras.map(step => step.href)).toEqual(["/models?tab=aliases", "/people?groups", "/people"])
})

it("never calls an unread input done or to do", () => {
  expect(states(undefined, undefined, undefined)).toEqual(["unchecked", "unchecked", "unchecked"])
  // The step means any time, and the records open with the last 7 days.
  expect(startupState(undefined, undefined, undefined)[2].href).toBe("/traces?range=all&origin=client")
  expect(startupState(undefined, undefined, undefined).map(step => step.reason?.key))
    .toEqual(["setup.reason.providers", "setup.reason.models", "setup.reason.records"])
})

it.each([
  ["working", "done", undefined], ["warning", "done", undefined], ["degraded", "done", undefined],
  ["failing", "failed", "setup.reason.failing"], ["credential_error", "failed", "setup.reason.key"],
  ["cooldown", "failed", "setup.reason.cooldown"], ["disabled", "failed", "setup.reason.off"],
  ["untested", "done", "setup.reason.untested"],
] as const)("takes the verdict %s of a provider as %s", (verdict, state, reason) => {
  const [step] = startupState([provider(verdict)], [], none)
  expect(step.state).toBe(state)
  expect(step.reason?.key).toBe(reason)
  if (!reason) return
  expect(step.reason?.name).toBe("Acme")
  expect(step.href).toBe("/vendors/c%201")
})

it("says that the state of an unknown provider cannot be read and leads to System status", () => {
  const [step] = startupState([provider("untested"), provider("unknown")], [], none)
  expect(step).toMatchObject({ state: "unchecked", href: "/status", reason: { key: "setup.reason.providers" } })
})

it("is done with one provider that answers and repairs a broken one before an untested one", () => {
  expect(states([provider("failing"), provider("working")], [], none)[0]).toBe("done")
  expect(startupState([provider("untested", "New"), provider("failing", "Old")], [], none)[0].reason?.name).toBe("Old")
  expect(startupState([provider("failing", "File", true)], [], none)[0].href).toBe("/status")
  expect(states([], [], none)).toEqual(["todo", "todo", "todo"])
})

it.each([true, false])("never lets an untested provider hide a failure or unread result (file: %s)", fromConfig => {
  const fresh = provider("untested", "New", fromConfig)
  expect(startupState([fresh, provider("failing", "Old")], [], none)[0]).toMatchObject({
    state: "failed", reason: { key: "setup.reason.failing", name: "Old" },
  })
  expect(startupState([fresh, provider("unknown")], [], none)[0]).toMatchObject({
    state: "unchecked", href: "/status", reason: { key: "setup.reason.providers" },
  })
})

it("asks the list of the signed-in person for a model that is ready", () => {
  const model = (availability: string) => ({ availability })
  const step = (...list: string[]) => startupState([], list.map(model), none)[1]
  expect(step("failed", "ready")).toMatchObject({ state: "done" })
  expect(step("cooldown", "disabled")).toMatchObject({ state: "failed", reason: { key: "setup.reason.notReady" } })
  expect(step()).toMatchObject({ state: "todo", reason: { key: "setup.reason.noModel" } })
})

it("counts a request only when a client request was answered, and says how the latest one ended", () => {
  expect(states([], [], ended("unanswered", false, true))[2]).toBe("done")
  expect(states([], [], ended("pending"))[2]).toBe("todo")
  expect(startupState([], [], ended("unanswered"))[2]).toMatchObject(
    { state: "failed", href: "/traces?id=r%261", reason: { key: "setup.reason.request" } })
  expect(startupState([], [], ended("canceled", true))[2].reason?.key).toBe("setup.reason.canceled")
})

it("counts a configuration file provider as set up without claiming it answered", () => {
  expect(startupState([provider("untested", "File", true)], [], none)[0]).toMatchObject({
    state: "done", href: "/status", reason: { key: "setup.reason.configured", name: "File" },
  })
})

it("leads an administrator whose limit needs a price to the missing prices", () => {
  expect(startupState([], [], none, true)[1]).toMatchObject({
    state: "todo", href: "/models?show=unpriced", reason: { key: "setup.reason.price" },
  })
})

it("offers unfinished setup to another administrator in a fresh browser and keeps hiding personal", () => {
  const prefs = new Map<string, string>()
  vi.stubGlobal("localStorage", { getItem: prefs.get.bind(prefs), setItem: prefs.set.bind(prefs), removeItem: prefs.delete.bind(prefs) })
  const range = { from: "2026-04-01", to: "2026-04-12" }
  const first = { answered: false, guide_open: true, preference: "one" }
  const second = { ...first, preference: "two" }
  expect(inFirstRun()).toBe(false)
  expect(showStartup(range, range.to)).toBe(true)
  expect(guideOpen(second)).toBe(true)
  markStartup(true)
  expect(inFirstRun()).toBe(true)
  expect(guideOpen({ answered: true, guide_open: false })).toBe(false)
  hideStartup(first.preference)
  expect(inFirstRun()).toBe(false)
  expect(guideOpen({ ...first })).toBe(false)
  expect(guideOpen(second)).toBe(true)
  expect(showStartup(range, "2026-04-13")).toBe(false)
  expect(showStartup(range, range.to, true)).toBe(true)
  expect(showStartup(range, "2026-04-13", true)).toBe(false)
  expect(showStartup(range, range.to, false)).toBe(false)
})

it("accepts a cached closure with unknown origin only for a closed guide", () => {
  expect(validFirstRequest({ guide_open: false })).toBe(true)
  expect(validFirstRequest({ guide_open: true })).toBe(false)
  expect(validFirstRequest({})).toBe(false)
  expect(startupState([], [], { guide_open: false })[2].state).toBe("unchecked")
})
