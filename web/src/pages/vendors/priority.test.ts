import { expect, it } from "vitest"
import type { Directory, Route } from "./contract"
import { role } from "./history-data"

it("compares ready routes for the same public model and protocol only", () => {
  const chat: Route = { id: "chat", name: "Chat", protocol: "openai-chat", upstream_model: "one",
    enabled: true, priority: 1, revision: 3, public_model: "Alpha" }
  const responses = { ...chat, id: "responses", protocol: "openai-responses", priority: 9 }
  const same = { ...chat, id: "same", priority: 2 }
  const directory: Directory = { channels: [chat, responses], groups: [], presets: [], protocols: [], proxy_profiles: [],
    channel_status: { chat: { state: "ready" }, responses: { state: "ready" }, same: { state: "ready" } } }
  expect(role(chat, directory)).toBe("primary")
  expect(role(responses, directory)).toBe("primary")
  directory.channels = [chat, responses, same]
  expect(role(chat, directory)).toBe("backup")
  expect(role(same, directory)).toBe("primary")
  same.priority = 1
  expect(role(chat, directory)).toBe("equal")
  same.enabled = false
  expect(role(chat, directory)).toBe("primary")
})
