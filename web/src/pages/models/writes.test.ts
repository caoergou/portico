import { describe, expect, it } from "vitest"
import { policyBody, selectedGroups } from "./writes"

describe("model access writes", () => {
  it("rebases only local changes on the latest revision after a grant conflict", () => {
    const edits = new Map([["ops", true], ["retired", false], ["locked", true]])
    const latest = { groups: ["design", "retired", "new"], inherited_groups: ["locked"], revision: 10 }
    const checked = selectedGroups(latest, edits)
    expect(policyBody(latest, checked)).toEqual({ groups: ["design", "new", "ops"], revision: 10 })
    expect(latest.groups).toEqual(["design", "retired", "new"])
  })

  it("separates grants from inherited access and retains policy revision zero", () => {
    const policy = { groups: ["both", "removed"], inherited_groups: ["both", "inherited"], revision: 0 }
    expect(policyBody(policy, new Set(["inherited", "added"]))).toEqual({ groups: ["added", "both"], revision: 0 })
  })
})
