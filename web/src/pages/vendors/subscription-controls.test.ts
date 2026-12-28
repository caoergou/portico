import { expect, it } from "vitest"
import { controlChange, controlsFor, validControls, type Control, type Controls } from "./subscription-controls"

const model: Control = {
  kind: "model", id: "studio", paused: false, can_resume: false, connections: ["a", "b"],
  preview: "plan/" + "ab".repeat(16),
  models: [{ model: "studio", total: 2, available: 1, after: 0, independent: null }],
}
const account: Control = { ...model, id: "b", connections: ["b"], kind: "account", paused: true }
const current = { revision: 0, controls: [model, account] }

it("shows the complete model impact from a filtered account list and guards the reviewed change", () => {
  expect(validControls(current)).toBe(true)
  expect(controlsFor(current, ["a"]).models[0].connections).toEqual(["a", "b"])
  expect(controlsFor(current, ["a"]).accounts.get("a")).toBeUndefined()
  expect(controlsFor(current, ["b"]).accounts.get("b")).toBe(account)
  expect(controlsFor(current, ["c"]).models).toEqual([])
  expect(controlChange(current, model)).toEqual({
    id: "studio", kind: "model", revision: 0, preview: model.preview, paused: true,
  })
  expect(controlChange(current, account)).toBeUndefined()
  expect(controlChange({ ...current, controls: [{ ...model }] }, model)).toBeUndefined()
  const ready = { ...account, can_resume: true }
  expect(controlChange({ revision: 3, controls: [ready] }, ready)).toMatchObject({ revision: 3, paused: false })
})

it("rejects missing impact, impossible counts, ambiguous targets and unreviewable changes", () => {
  for (const values of [
    [model, model], [{ ...model, connections: [] }], [{ ...model, models: [] }], [{ ...model, preview: "" }],
    [{ ...model, models: [{ ...model.models[0], available: 3 }] }], [{ ...model, id: "other" }],
    [{ ...account, models: [{ ...model.models[0], independent: [null] }] }],
  ]) expect(validControls({ ...current, controls: values } as Controls)).toBe(false)
})

it("never submits a multi-model resume when one combination conflicts", () => {
  const models = [account.models[0], { ...account.models[0], model: "extra", incompatible: true }]
  const conflicting = { ...account, can_resume: true, models }
  const data = { revision: 2, controls: [conflicting] }
  expect(validControls(data)).toBe(false)
  expect(controlChange(data, conflicting)).toBeUndefined()
  expect(validControls({ ...data, controls: [{ ...conflicting, can_resume: false }] })).toBe(true)
})
