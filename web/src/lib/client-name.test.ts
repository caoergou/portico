import { expect, it } from "vitest"

import { en } from "@/i18n/en"
import { clientName, clientPart, names, namesClient, unknownClient } from "./client-name"

const t = ((key: keyof typeof en) => en[key]) as Parameters<typeof clientName>[1]

it("names clients, with the version only for one that is known", () => {
  expect(clientName("claude-code", t, "2.1")).toBe("Claude Code 2.1")
  expect(clientName("codex", t)).toBe("Codex")
  expect(clientName("other", t, "9")).toBe("Other client")
  expect(clientName("none", t)).toBe("Not provided")
  expect(clientName("new-tool", t)).toBe("new-tool")
  expect(["other", "none", "", undefined].map((c) => namesClient(c))).toEqual([true, false, false, false])
  expect(["other", "none", "", undefined, "codex"].map((c) => clientPart(c, t, "1.2"))).toEqual(["Other client", "", "", "", "Codex 1.2"])
  expect(["other", "none", "", undefined, "codex", "new-tool"].map((c) => unknownClient(c))).toEqual([true, true, true, true, false, false])
})

// Another kind of name needs its own rule in the gateway (member_usage.go).
it("names clients so that the search in My usage finds them", () => {
  for (const [client, name] of Object.entries(names)) expect(name.toLowerCase()).toBe(client.replaceAll("-", " "))
})
