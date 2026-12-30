import { act, createElement, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import * as portal from "@/lib/portal"
import { MemberGroups, Services } from "./access"
import { validServices, type Group, type Person, type Service } from "./data"

let dismissal: Record<string, unknown>
let lastDialogCloseAutoFocus: ((e: { preventDefault: () => void }) => void) | undefined
vi.mock("@/components/ui/dialog", () => ({
  Dialog: ({ open, children }: { open?: boolean; children?: ReactNode }) =>
    open ? createElement("div", { "data-testid": "mock-dialog" }, children) : null,
  DialogContent: ({ children, onCloseAutoFocus, closeLabel: _c, showCloseButton: _s, ...rest }: Record<string, unknown> & { children?: ReactNode; onCloseAutoFocus?: (e: { preventDefault: () => void }) => void }) => {
    void _c; void _s
    lastDialogCloseAutoFocus = onCloseAutoFocus
    dismissal = rest
    rest = Object.fromEntries(Object.entries(rest).filter(([key]) => !key.startsWith("on")))
    return createElement("div", rest, children)
  },
  DialogHeader: ({ children }: { children?: ReactNode }) => createElement("div", null, children),
  DialogTitle: ({ children }: { children?: ReactNode }) => createElement("h2", null, children),
  DialogDescription: ({ children }: { children?: ReactNode }) => createElement("p", null, children),
  DialogFooter: ({ children }: { children?: ReactNode }) => createElement("div", null, children),
}))
import {
  activeServiceOwners,
  assignableMemberGroups,
  assignableServiceGroups,
  buildServiceCreatePayload,
  buildServiceKeyIssuePayload,
  buildServiceUpdatePayload,
  canToggleMemberGroup,
  deriveGroupId,
  isVisibleBuiltInGroup,
  isMemberInGroup,
  nextGroupMembers,
  resolveServiceWriteOwner,
  toggleGroupList,
  validGroupMembersResult,
  validIssuedServiceKey,
  validServiceAccount,
} from "./service-writes"

afterEach(() => {
  lastDialogCloseAutoFocus = undefined
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const groups: Group[] = [
  { name: "tollarch-local-admin", admin: true, members: ["eric@acme.dev", "former@acme.dev"], allow: ["*"] },
  { name: "selfhost", admin: true, members: [], allow: ["*"] },
  { name: "engineering", admin: false, members: ["eric@acme.dev", "alice@acme.dev"], allow: ["model:*"] },
  { name: "evaluation", admin: false, members: [], allow: null },
]

const people: Person[] = [
  {
    user: "eric@acme.dev",
    name: "Eric Cao",
    email: "eric@acme.dev",
    source: "oidc",
    groups: ["engineering"], // an administrator by the sign-in settings
    admin: true,
    calls: 42,
    spent: { USD: 12.5 },
    pending_cost_rows: 0,
  },
  {
    user: "dana@acme.dev",
    name: "Dana Lin",
    email: "dana@acme.dev",
    source: "oidc",
    groups: ["tollarch-local-admin"],
    admin: true,
    calls: 10,
    spent: { USD: 3.1 },
    pending_cost_rows: 0,
  },
  {
    user: "former@acme.dev",
    name: "Former Ops",
    email: "former@acme.dev",
    source: "oidc",
    disabled: "2026-12-01T00:00:00Z",
    groups: ["tollarch-local-admin"],
    admin: true,
    calls: 0,
    spent: {},
    pending_cost_rows: 0,
  },
  {
    user: "alice@acme.dev",
    name: "Alice Chen",
    email: "alice@acme.dev",
    source: "oidc",
    groups: ["engineering"],
    calls: 18,
    spent: { USD: 4.2 },
    pending_cost_rows: 0,
  },
]

describe("service account response & write contracts", () => {
  it("accepts unassigned empty-owner service accounts in validServices while rejecting traversal ids", () => {
    const unassigned: Service = {
      id: "sa-ci",
      name: "github-actions-ci",
      owner: "",
      disabled: false,
      revision: 1,
      groups: ["engineering"],
      keys: [],
    }
    const owned: Service = { ...unassigned, id: "sa-eval", owner: "eric@acme.dev" }
    expect(validServices({ service_accounts: [unassigned, owned] })).toBe(true)
    expect(validServiceAccount(unassigned)).toBe(true)
    expect(validServiceAccount(owned)).toBe(true)
    expect(validServices({ service_accounts: [{ ...unassigned, owner: ".." }] })).toBe(false)
    expect(validServices({ service_accounts: [{ ...unassigned, owner: "." }] })).toBe(false)
    expect(validServiceAccount({ ...owned, revision: 0 })).toBe(false)
  })

  it("allows active members and administrators to receive a transferred service account", () => {
    const owners = activeServiceOwners(people, "bootstrap-admin")
    expect(owners.map((o) => o.user)).toEqual(["alice@acme.dev", "bootstrap-admin", "dana@acme.dev", "eric@acme.dev"])
    expect(owners.find((o) => o.user === "eric@acme.dev")?.label).toBe("Eric Cao")
    expect(owners.find((o) => o.user === "eric@acme.dev")?.searchText).toContain("eric@acme.dev")
    expect(owners.some((o) => o.user === "former@acme.dev")).toBe(false)
    expect(owners.some((o) => o.user === "alice@acme.dev")).toBe(true)
  })

  it("filters non-admin groups for service inheritance and toggles group membership deterministically", () => {
    expect(assignableServiceGroups(groups).map((g) => g.name)).toEqual(["engineering", "evaluation"])
    expect(toggleGroupList(["evaluation", "engineering"], "evaluation")).toEqual(["engineering"])
    expect(toggleGroupList(["engineering"], "evaluation")).toEqual(["engineering", "evaluation"])
  })

  it("builds create, update, and key-issue payloads matching Go service_account_handlers contracts", () => {
    expect(
      buildServiceCreatePayload({
        name: "  nightly-eval-runner  ",
        owner: "eric@acme.dev",
        groups: ["evaluation", "engineering", "evaluation"],
      }),
    ).toEqual({
      revision: 0,
      name: "nightly-eval-runner",
      owner: "eric@acme.dev",
      groups: ["engineering", "evaluation"],
    })
    expect(buildServiceCreatePayload({ name: "   ", owner: "eric@acme.dev", groups: [] })).toBeNull()
    expect(buildServiceCreatePayload({ name: "runner", owner: "", groups: [] })).toBeNull()

    const sa: Service = {
      id: "svc_1",
      name: "github-actions-ci",
      owner: "",
      disabled: false,
      revision: 3,
      groups: ["engineering"],
      keys: [],
    }
    const activeIds = new Set(["eric@acme.dev", "dana@acme.dev"])
    expect(resolveServiceWriteOwner(sa.owner, activeIds, "eric@acme.dev")).toBe("eric@acme.dev")
    expect(resolveServiceWriteOwner("dana@acme.dev", activeIds, "eric@acme.dev")).toBe("dana@acme.dev")
    expect(resolveServiceWriteOwner("former@acme.dev", activeIds, "eric@acme.dev")).toBe("eric@acme.dev")

    expect(buildServiceUpdatePayload(sa, { owner: "dana@acme.dev" })).toEqual({
      revision: 3,
      name: "github-actions-ci",
      owner: "dana@acme.dev",
      groups: ["engineering"],
    })
    expect(buildServiceUpdatePayload(sa, { owner: "" })).toBeNull()

    expect(buildServiceKeyIssuePayload(sa, "  ci-deploy-key  ")).toEqual({
      revision: 3,
      name: "ci-deploy-key",
    })
    expect(buildServiceKeyIssuePayload(sa, "   ")).toBeNull()
    expect(
      validIssuedServiceKey(
        { key: "tla_live_secret123", meta: { id: "k_1", name: "ci-deploy-key", prefix: "tla_live_" }, revision: 4 },
        3,
      ),
    ).toBe(true)
    expect(
      validIssuedServiceKey(
        { key: "tla_live_secret123", meta: { id: "k_1", name: "ci-deploy-key", prefix: "tla_live_" }, revision: 3 },
        3,
      ),
    ).toBe(false)
  })

  it("computes 1-click member group batch updates while locking self-admin demotion", () => {
    const visible = assignableMemberGroups(groups)
    expect(visible.map((g) => g.name)).toEqual(["engineering", "evaluation", "tollarch-local-admin"])

    const adminGroup = groups[0]
    const engGroup = groups[2]
    const evalGroup = groups[3]

    expect(isMemberInGroup(engGroup, people[3])).toBe(true)
    expect(isMemberInGroup(evalGroup, people[3])).toBe(false)

    // Admin cannot remove themselves from an admin group.
    expect(canToggleMemberGroup(adminGroup, "eric@acme.dev", "eric@acme.dev", true)).toBe(false)
    expect(nextGroupMembers(adminGroup, "eric@acme.dev", "eric@acme.dev", true)).toBeNull()

    // Admin CAN toggle non-admin groups on themselves, or toggle admin group on another member.
    expect(canToggleMemberGroup(engGroup, "eric@acme.dev", "eric@acme.dev", true)).toBe(true)
    expect(nextGroupMembers(engGroup, "eric@acme.dev", "eric@acme.dev", true)).toEqual({
      members: ["alice@acme.dev"],
    })
    expect(nextGroupMembers(evalGroup, "alice@acme.dev", "eric@acme.dev", false)).toEqual({
      members: ["alice@acme.dev"],
    })
    expect(validGroupMembersResult({ group_id: "evaluation", members: ["alice@acme.dev"] }, "evaluation")).toBe(true)
    expect(validGroupMembersResult({ group_id: "other", members: [] }, "evaluation")).toBe(false)
  })
})

describe("Services and the groups of a member", () => {
  it("renders inline owner selector, unassigned badge, group pills, and creation toggle on Services", () => {
    const data = {
      service_accounts: [
        {
          id: "sa-ci",
          name: "github-actions-ci",
          owner: "",
          disabled: false,
          revision: 1,
          groups: ["engineering"],
          keys: [],
        },
      ],
    }
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path === "/admin/api/service-accounts" ? data : undefined,
      error: null,
      loading: false,
      refreshing: false,
      reload: vi.fn(),
    }))
    const html = renderToStaticMarkup(
      createElement(
        I18nProvider,
        null,
        createElement(Services, {
          people,
          groups,
          selfUser: "eric@acme.dev",
        }),
      ),
    )
    expect(html).toContain('data-testid="service-account-new-toggle"')
    expect(html).toContain('data-testid="sa-owner-sa-ci"')
    expect(html).toContain("github-actions-ci")
    expect(html).toContain("Owner unassigned")
    expect(html).toContain('data-sa-group="engineering"')
    expect(html).toContain('data-testid="sa-edit-groups-sa-ci"')
  })

  it("keeps the creation toggle accessible when service_accounts is empty", () => {
    vi.spyOn(portal, "usePortal").mockReturnValue({
      data: { service_accounts: [] },
      error: null,
      loading: false,
      refreshing: false,
      reload: vi.fn(),
    })
    const html = renderToStaticMarkup(
      createElement(I18nProvider, null, createElement(Services, { people, groups, selfUser: "eric@acme.dev" })),
    )
    expect(html).toContain('data-testid="service-account-new-toggle"')
    expect(html).toContain("No service accounts yet")
  })

  it("renders 1-click member group chips and disables self-admin demotion", () => {
    const html = renderToStaticMarkup(
      createElement(
        I18nProvider,
        null,
        createElement(MemberGroups, {
          person: people[0],
          self: "eric@acme.dev",
          groups,
          onChanged: vi.fn(),
        }),
      ),
    )
    expect(html).toContain("Member groups")
    expect(html).toContain('data-testid="member-groups-picker"')
    expect(html).toContain('data-group-tag="engineering"')
    expect(html).toContain('data-group-remove="engineering"')
    expect(html).toContain('data-group-tag="tollarch-local-admin"')
    expect(html).not.toContain('data-group-remove="tollarch-local-admin"')
    expect(html).not.toContain("selfhost")
  })

  it("derives safe group IDs for ASCII and CJK group names while rejecting wildcards", () => {
    expect(deriveGroupId("  QA Team  ")).toBe("qa-team")
    expect(deriveGroupId("研发组")).toBe("研发组")
    expect(deriveGroupId("Platform / Core")).toBe("platform-core")
    expect(deriveGroupId("   ")).toBe("")
    expect(deriveGroupId("..")).toBe("")
    expect(deriveGroupId("eng*")).toBe("")
  })

  it("shows built-in selfhost group when it is the sole member group or has members, and localizes it cleanly", () => {
    const builtinOnly: Group[] = [
      { name: "tollarch-local-admin", admin: true, members: ["admin@acme.dev"], allow: ["*"] },
      { name: "selfhost", admin: false, members: [], allow: ["model:upstream/*"] },
    ]
    expect(isVisibleBuiltInGroup(builtinOnly[1], builtinOnly)).toBe(true)
    expect(assignableServiceGroups(builtinOnly).map((g) => g.name)).toEqual(["selfhost"])
    expect(assignableMemberGroups(builtinOnly).map((g) => g.name)).toEqual(["selfhost", "tollarch-local-admin"])

    const bobInSelfhost: Person = {
      user: "local:bob",
      name: "Bob Builder",
      email: "bob@acme.dev",
      source: "sign-in",
      groups: ["selfhost"],
      calls: 0,
      spent: {},
      pending_cost_rows: 0,
    }
    const withCustomAndSelfhostMember: Group[] = [
      { name: "tollarch-local-admin", admin: true, members: ["admin@acme.dev"], allow: ["*"] },
      { name: "selfhost", admin: false, members: ["local:bob"], allow: ["model:upstream/*"] },
      { name: "engineering", admin: false, members: [], allow: [] },
    ]
    expect(assignableMemberGroups(withCustomAndSelfhostMember, bobInSelfhost).map((g) => g.name)).toEqual([
      "engineering",
      "selfhost",
      "tollarch-local-admin",
    ])

    const html = renderToStaticMarkup(
      createElement(
        I18nProvider,
        null,
        createElement(MemberGroups, {
          person: bobInSelfhost,
          self: "admin@acme.dev",
          groups: withCustomAndSelfhostMember,
          onChanged: vi.fn(),
        }),
      ),
    )
    expect(html).toContain('data-group-tag="selfhost"')
    expect(html).toContain("Default group")
  })

  it("distinguishes unassigned service account groups from having zero groups configured", () => {
    const data = {
      service_accounts: [
        {
          id: "sa-empty-groups",
          name: "nightly-sync",
          owner: "eric@acme.dev",
          disabled: false,
          revision: 1,
          groups: [],
          keys: [],
        },
      ],
    }
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path === "/admin/api/service-accounts" ? data : undefined,
      error: null,
      loading: false,
      refreshing: false,
      reload: vi.fn(),
    }))
    const html = renderToStaticMarkup(
      createElement(I18nProvider, null, createElement(Services, { people, groups, selfUser: "eric@acme.dev" })),
    )
    expect(html).toContain("No groups assigned yet")
    expect(html).not.toContain("No assignable member groups configured.")
  })

  it("opens service key issuance in a centered dialog, clears secrets on close or pagehide, and restores focus", async () => {
    const data = {
      service_accounts: [
        { id: "sa-ci", name: "github-actions-ci", owner: "eric@acme.dev", disabled: false, revision: 2, groups: ["engineering"], keys: [] },
      ],
    }
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path === "/admin/api/service-accounts" ? data : undefined,
      error: null,
      loading: false,
      refreshing: false,
      reload: vi.fn(),
    }))
    const post = vi.spyOn(portal, "portalJSON").mockResolvedValue({
      key: "tla_live_once_secret",
      meta: { id: "k-1", name: "github-actions-ci-key", prefix: "tla_live_" },
      revision: 3,
    })

    const idleHtml = renderToStaticMarkup(
      createElement(I18nProvider, null, createElement(Services, { people, groups, selfUser: "eric@acme.dev" })),
    )
    expect(idleHtml).toContain('data-testid="service-account-new-toggle"')
    expect(idleHtml).toContain('aria-haspopup="dialog"')
    expect(idleHtml).not.toContain('data-testid="service-account-create-card"')
    expect(idleHtml).not.toContain('data-testid="sa-issue-form-sa-ci"')
    expect(idleHtml).not.toContain('data-testid="sa-issued-banner-sa-ci"')

    class Node {
      nodeType: number; nodeName: string; tagName: string; nodeValue?: string; ownerDocument: unknown = globalThis.document; parentNode: Node | null = null; children: Node[] = []
      attrs = new Map<string, string>(); listeners = new Map<string, ((ev: unknown) => void)[]>(); style: Record<string, unknown> = { setProperty(k: string, v: string) { this[k] = v } }
      classList = { toggle() {} }; _value?: string; focusCount = 0
      constructor(tag: string, nodeType = 1) { this.nodeType = nodeType; this.nodeName = this.tagName = tag.toUpperCase() }
      get firstChild(): Node | null { return this.children[0] ?? null }
      get lastChild(): Node | null { return this.children.at(-1) ?? null }
      get textContent(): string { return this.nodeValue ?? this.children.map((n) => n.textContent).join("") }
      set textContent(v: string) { this.children = []; if (v !== "") this.appendChild(Object.assign(new Node("#text", 3), { nodeValue: v })) }
      get value() { return this._value ?? this.attrs.get("value") ?? "" }
      set value(v: string) { this._value = String(v) }
      focus() { this.focusCount += 1 }
      appendChild(n: Node) { this.insertBefore(n, null) }
      insertBefore(n: Node, ref: Node | null) { n.parentNode?.removeChild(n); n.parentNode = this; this.children.splice(ref ? this.children.indexOf(ref) : this.children.length, 0, n) }
      removeChild(n: Node) { const i = this.children.indexOf(n); if (i >= 0) this.children.splice(i, 1); n.parentNode = null }
      setAttribute(k: string, v: string) { this.attrs.set(k, String(v)) }
      setAttributeNS(_ns: string, k: string, v: string) { this.setAttribute(k, v) }
      removeAttribute(k: string) { this.attrs.delete(k) }
      getAttribute(k: string) { return this.attrs.get(k) ?? null }
      getAttributeNames() { return [...this.attrs.keys()] }
      addEventListener(type: string, fn: (ev: unknown) => void, capture?: boolean) { const k = type + !!capture; this.listeners.set(k, [...(this.listeners.get(k) ?? []), fn]) }
      removeEventListener(type: string, fn: (ev: unknown) => void, capture?: boolean) { const k = type + !!capture; this.listeners.set(k, (this.listeners.get(k) ?? []).filter((f) => f !== fn)) }
      async emit(type: string) {
        const ev = { type, target: this, currentTarget: this, preventDefault() {} }
        const chain: Node[] = [this]; for (let n = this.parentNode; n; n = n.parentNode) chain.push(n)
        await act(async () => { for (const c of [true, false]) for (const node of c ? chain.toReversed() : chain) for (const fn of node.listeners.get(type + c) ?? []) fn.call(node, ev) })
      }
      all(): Node[] { return [this, ...this.children.flatMap((c) => c.all())] }
      byTestId(id: string) { return this.all().find((n) => n.getAttribute("data-testid") === id) }
    }

    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
    const body = new Node("body"), container = new Node("div")
    const doc = Object.assign(new EventTarget(), {
      nodeType: 9, body, documentElement: new Node("html"), activeElement: body,
      createElement: (tag: string) => new Node(tag), createElementNS: (_ns: string, tag: string) => new Node(tag),
      createTextNode: (text: string) => Object.assign(new Node("#text", 3), { nodeValue: String(text) }),
    })
    body.ownerDocument = container.ownerDocument = doc; body.appendChild(container)
    const win = Object.assign(new EventTarget(), { document: doc, location: new URL("https://portal.invalid/people?services"), navigator: { languages: ["en"] }, HTMLIFrameElement: class {}, setTimeout, clearTimeout })
    Object.assign(doc, { defaultView: win, oninput: null })
    vi.stubGlobal("document", doc); vi.stubGlobal("window", win); vi.stubGlobal("Element", Node); vi.stubGlobal("HTMLElement", Node)

    const { createRoot } = await import("react-dom/client")
    const root = createRoot(container as unknown as HTMLElement)
    await act(async () => root.render(createElement(I18nProvider, null, createElement(Services, { people, groups, selfUser: "eric@acme.dev" }))))
    const toggle = container.byTestId("sa-issue-toggle-sa-ci")!
    expect(toggle.getAttribute("aria-haspopup")).toBe("dialog")
    const create = container.byTestId("service-account-new-toggle")!
    expect.soft(create.textContent).toBe("New service account")
    expect.soft(toggle.textContent).toBe("Issue key")
    for (const button of [create, toggle]) {
      expect.soft(button.all().some((n) => n.getAttribute("class")?.includes("lucide-plus"))).toBe(true)
    }
    await toggle.emit("click")
    expect(container.byTestId("sa-issue-dialog")).toBeDefined()
    expect.soft(container.byTestId("sa-issue-dialog")!.all().find((n) => n.tagName === "H2")?.textContent).toBe("Issue key")
    await container.byTestId("sa-issue-form-sa-ci")!.emit("submit")
    expect(post).toHaveBeenCalledWith("/admin/api/service-accounts/sa-ci/keys", expect.objectContaining({ method: "POST", body: { revision: 2, name: "github-actions-ci-key" } }))
    expect(container.byTestId("sa-issued-banner-sa-ci")?.textContent).toContain("tla_live_once_secret")
    for (const name of ["onEscapeKeyDown", "onInteractOutside"]) {
      const preventDefault = vi.fn()
      const dismiss = dismissal[name] as (event: { preventDefault: () => void }) => void
      await act(async () => dismiss({ preventDefault }))
      expect(preventDefault).toHaveBeenCalledOnce()
      expect.soft(container.textContent).toContain("You have not copied this key. Close anyway?")
    }
    await act(async () => (dismissal.onEscapeKeyDown as (event: { preventDefault: () => void }) => void)({ preventDefault: vi.fn() }))
    expect(container.textContent).not.toContain("Close anyway?")
    expect(win.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(false)
    const preventDefault = vi.fn()
    lastDialogCloseAutoFocus?.({ preventDefault })
    expect(preventDefault).toHaveBeenCalledTimes(1)
    expect(toggle.focusCount).toBe(1)
    const banner = () => container.byTestId("sa-issued-banner-sa-ci")!
    const buttons = () => banner().all().filter((n) => n.tagName === "BUTTON")
    const labels = () => buttons().map((n) => [n.textContent, n.getAttribute("data-variant")])
    expect.soft(banner().textContent).toContain("New key for github-actions-ciThis key is shown only once. Copy it and keep it in a safe place.")
    expect.soft(banner().textContent).toContain("Couldn't copy the key")
    expect.soft(labels()).toEqual([["Copy key", "default"], ["Close", "outline"]])
    await container.byTestId("sa-hide-key-sa-ci")!.emit("click")
    expect(banner().textContent).toContain("You have not copied this key. Close anyway?")
    expect(banner().textContent).toContain("tla_live_once_secret")
    await buttons().find((n) => n.textContent === "Cancel")!.emit("click")
    expect(labels()).toEqual([["Copy key", "default"], ["Close", "outline"]])
    await container.byTestId("sa-hide-key-sa-ci")!.emit("click")
    await buttons().find((n) => n.textContent === "Close anyway")!.emit("click")
    expect(container.byTestId("sa-issue-dialog")).toBeUndefined()
    expect(container.textContent).not.toContain("tla_live_once_secret")
    await toggle.emit("click")
    await container.byTestId("sa-issue-form-sa-ci")!.emit("submit")
    expect(container.byTestId("sa-issued-banner-sa-ci")?.textContent).toContain("tla_live_once_secret")
    const writeText = vi.fn().mockResolvedValue(undefined)
    vi.stubGlobal("navigator", { clipboard: { writeText } })
    await buttons().find((n) => n.textContent === "Copy key")!.emit("click")
    expect(writeText).toHaveBeenCalledWith("tla_live_once_secret")
    expect(labels()).toEqual([["Copied", "default"], ["Close", "outline"]])
    expect(win.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(true)
    await container.byTestId("sa-hide-key-sa-ci")!.emit("click")
    expect(container.byTestId("sa-issue-dialog")).toBeUndefined()
    expect(container.textContent).not.toContain("tla_live_once_secret")
    await toggle.emit("click")
    await container.byTestId("sa-issue-form-sa-ci")!.emit("submit")
    expect(banner().textContent).toContain("tla_live_once_secret")
    expect(labels()).toEqual([["Copied", "default"], ["Close", "outline"]])
    await act(async () => { doc.dispatchEvent(new Event("visibilitychange")) })
    expect(banner().textContent).toContain("tla_live_once_secret")
    await act(async () => { win.dispatchEvent(new Event("pagehide")) })
    expect(container.byTestId("sa-issue-dialog")).toBeUndefined()
    expect(container.textContent).not.toContain("tla_live_once_secret")
    let finish!: (value: unknown) => void
    post.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    writeText.mockClear()
    await toggle.emit("click")
    await container.byTestId("sa-issue-form-sa-ci")!.emit("submit")
    await act(async () => root.unmount())
    await act(async () => finish({ key: "late", meta: { name: "CI" } }))
    expect(writeText).not.toHaveBeenCalled()
  })
})
