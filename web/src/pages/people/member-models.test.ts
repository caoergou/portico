import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import * as portal from "@/lib/portal"
import type { Directory } from "../models/data"
import { MemberGroups } from "./access"
import { MemberModels } from "./member-models"
import type { Group, MemberAccess, Person } from "./data"

afterEach(() => {
  vi.restoreAllMocks()
})

const makeDir = (): Directory => ({
  channels: [],
  channel_status: {},
  model_summaries: {
    "gpt-5.4": {
      public_model: "gpt-5.4",
      status: "ready",
      providers: ["openai"],
      mixed_upstreams: false,
      ready_route_count: 1,
      route_count: 1,
      groups: ["admins"],
      member_groups: [],
      all_members: false,
      price: null,
      capabilities_known: false,
      requests_30d: 0,
      success_rate_30d: null,
      failovers_30d: 0,
      cost_30d: {},
      pending_cost_rows_30d: 0,
    },
    "qwen-plus": {
      public_model: "qwen-plus",
      status: "ready",
      providers: ["dashscope"],
      mixed_upstreams: false,
      ready_route_count: 1,
      route_count: 1,
      groups: ["admins", "eng"],
      member_groups: ["eng"],
      all_members: false,
      price: null,
      capabilities_known: false,
      requests_30d: 0,
      success_rate_30d: null,
      failovers_30d: 0,
      cost_30d: {},
      pending_cost_rows_30d: 0,
    },
  },
  model_clients: {},
  route_stats: {},
  protocols: [],
  groups: [
    { name: "admins", admin: true, member_count: 1 },
    { name: "eng", admin: false, member_count: 2 },
  ],
  stats_30d: {
    available: false,
    requests: null,
    success_rate: null,
    failovers: null,
    cost: {},
    pending_cost_rows: null,
  },
})

const makePerson = (overrides: Partial<Person>): Person => ({
  user: "eric",
  name: "Eric",
  email: "eric@example.test",
  source: "password",
  groups: ["admins"],
  calls: 0,
  spent: {},
  pending_cost_rows: 0,
  ...overrides,
})

describe("the models of a member", () => {
  const usable = (id: string, groups: string[], from: Partial<MemberAccess["models"][number]> = {}) => ({ id, groups, grant: false, administrator: false, ...from })
  const line = (dir: Directory | undefined, models: MemberAccess["models"], access: Partial<MemberAccess> = {}) => {
    vi.spyOn(portal, "usePortal").mockReturnValue({ data: dir as never, error: dir ? null : new portal.PortalError(503, "req-dir"), loading: false, refreshing: false, reload: vi.fn() })
    return renderToStaticMarkup(h(I18nProvider, null, h(MemberModels, { person: makePerson({}), access: { disabled: false, groups_unknown: false, models, ...access },
      entitlements: { groups: [], grants: [], configured_models: [{ public_model: "mock/echo", price: null }] }, groupName: (id: string) => id.toUpperCase() }))).replace(/<[^>]+>/g, "|").replace(/\|+/g, "|").replaceAll("\u00a0", " ")
  }

  it("counts what the gateway names, whatever the model directory says about groups", () => {
    const text = line(makeDir(), [usable("managed/gpt-5.4", ["eng"]), usable("mock/echo", ["eng"])])
    expect(text).toContain("|2 models|GPT 1 · Other 1|Source: ENG|")
    expect(text).not.toMatch(/gpt-5\.4|qwen|Admin/i)
  })

  it("says which source gives how many when no source gives all", () => {
    const text = line(makeDir(), [usable("managed/gpt-5.4", ["eng", "ops"]), usable("managed/qwen-plus", ["eng"]), usable("mock/echo", [], { grant: true })])
    expect(text).toContain("|3 models|")
    expect(text).toContain("|Sources: ENG 2 · OPS 1 · Individual permission 1|")
    expect(line(makeDir(), [usable("managed/gpt-5.4", ["eng"], { administrator: true })])).toContain("Source: ENG · Administrator")
  })

  it("says why there are none, and that the list can be incomplete", () => {
    expect(line(makeDir(), [])).toBe("|None|")
    expect(line(makeDir(), [], { disabled: true })).toBe("|None while the member is disabled|")
    expect(line(makeDir(), [], { groups_unknown: true })).toMatch(/^\|Not known\|May be incomplete/)
    expect(line(makeDir(), [usable("managed/gpt-5.4", [], { grant: true })], { groups_unknown: true })).toMatch(/\|1 model\|.*May be incomplete/)
  })

  it("keeps the count and shows the error when the model directory cannot be read", () => {
    const text = line(undefined, [usable("managed/gpt-5.4", ["eng"])])
    expect(text).toMatch(/\|1 model\|Source: ENG\|.*req-dir/)
    // Without the directory a family would be a guess and a missing price a claim.
    expect(text).not.toMatch(/GPT|View/)
  })
})

describe("where a membership comes from", () => {
  const groups: Group[] = [
    { name: "staff", admin: false, members: ["erin"], allow: [], source: "config", joined_by: ["employee"] },
    { name: "eng", admin: false, members: ["erin"], allow: [] },
  ]
  const show = (person: Person) => {
    return renderToStaticMarkup(h(I18nProvider, { children: h(MemberGroups, { person, groups, onChanged: vi.fn() }) }))
  }

  it("names the source and lets only memberships added here be removed", () => {
    const html = show(makePerson({ user: "erin", groups: ["eng", "staff"], group_sources: { staff: ["sign_in"], eng: ["manual"] } }))
    expect(html).toContain("From the directory")
    expect(html).toContain("Manage synced groups in your directory.")
    expect(html).toContain("Added in Tollarch")
    expect(html.match(/>eng</gi)).toHaveLength(1)
    expect(html).toContain('data-group-remove="eng"')
    expect(html).not.toContain('data-group-remove="staff"')
  })

  it("says that groups could not be read instead of showing none", () => {
    const html = show(makePerson({ user: "zed", groups: [], groups_unknown: true }))
    expect(html).toContain("could not be read")
  })
})
