import { readFileSync } from "node:fs"
import { join } from "node:path"
import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"
import { GuardrailAlert, type GuardrailAlertData } from "@/components/guardrail-alert"
import { I18nProvider, translate } from "@/i18n"
import { en } from "@/i18n/en"
import { RULE_SHAPE, type GuardrailRule } from "@/lib/guardrail-rules"
import { LOCALE_KEY } from "@/lib/prefs"
import { PortalError } from "@/lib/portal"
import { TimeZoneProvider } from "@/lib/time-zone"
import { extractAuditEvents, validConfigAudit, type ConfigAuditEvent } from "../changes/audit"
import {
  applyGuardrailKindsPatch,
  GUARDRAIL_BADGE_VARIANT,
  GuardrailBadge,
  guardrailChanges,
  guardrailChoice,
  guardrailConflictState,
  guardrailHasUnsaved,
  GuardrailsSection,
  hasGuardrailEdits,
  nextPersonalGroupPatch,
  rebaseGuardrailDraft,
  resolveGuardrailData,
  type GuardrailConflict,
  type GuardrailEdited,
  type GuardrailPolicy,
  validGuardrailDryRun,
  validGuardrailPolicy,
} from "./guardrails"
import { validAudit } from "../traces/data"
import { remainsLines, type GuardrailRemains } from "./guardrail-repair"
import { configPath, manual, settings } from "../tools/presets"
import type { Model } from "../reference/examples"

afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals() })

describe("Day-2 guardrails, harness presets, and trace forensics", () => {
  it("validates guardrail policy, semantic badge variants, and dry-run payloads strictly", () => {
    expect(validGuardrailPolicy({ action: "redact_restore", enable_secrets: true, revision: 1 })).toBe(true)
    expect(validGuardrailPolicy({ action: "block", enable_secrets: true })).toBe(true)
    expect(validGuardrailPolicy({ action: "unknown" as "off", enable_secrets: true })).toBe(false)
    expect(GUARDRAIL_BADGE_VARIANT).toEqual({
      redact_restore: "success",
      block: "secondary",
      audit: "warning",
      off: "destructive",
    })
    expect(validGuardrailDryRun({ action: "redact_restore", redacted_text: "<<TOLLARCH_SECRET_OPENAI_12345678>>", redacted_count: 1, rule_categories: ["openai"] })).toBe(true)
    expect(validGuardrailDryRun({ action: "redact_restore", preview: "<<TOLLARCH_SECRET_OPENAI_12345678>>", redacted_count: 1, rule_categories: ["openai"], blocked: false } as never)).toBe(true)
    expect(validGuardrailDryRun({ action: "block", preview: "", redacted_count: 1, rule_categories: ["openai"], blocked: true } as never)).toBe(true)
    expect(validGuardrailDryRun({ action: "redact_restore", redacted_text: "", redacted_count: -1 })).toBe(false)

    const badgeMarkup = renderToStaticMarkup(
      createElement(I18nProvider, null, createElement(GuardrailBadge, { action: "redact_restore" })),
    )
    expect(badgeMarkup).toContain('data-variant="success"')
    expect(badgeMarkup).toContain('data-guardrail-action="redact_restore"')

    const sectionMarkup = renderToStaticMarkup(
      createElement(
        I18nProvider,
        null,
        createElement(GuardrailsSection, {
          policyState: {
            data: { action: "audit", enable_secrets: true, revision: 3 },
            loading: false,
            error: null,
            reload: () => {},
          },
          defaultOpen: true,
        }),
      ),
    )
    expect(sectionMarkup).toContain('data-guardrail-action="audit"')
    expect(sectionMarkup).toContain("rotate-180")
  })

  it("names every rule the gateway has", () => {
    const scanGo = readFileSync(join(__dirname, "../../../../internal/guardrails/scan.go"), "utf8")
    const rulesGo = readFileSync(join(__dirname, "../../../../internal/guardrails/rules.go"), "utf8")
    const secretCats = [...scanGo.matchAll(/^\t\{"([A-Z_]+)", /gm)].map((m) => m[1])
    const personalCats = ["EMAIL", ...[...rulesGo.matchAll(/^\t\{"([A-Z_]+)", Group/gm)].map((m) => m[1])]
    const categories = new Set([...secretCats, ...personalCats])
    expect([...categories].sort()).toEqual(Object.keys(RULE_SHAPE).sort())
    for (const c of categories) expect(en).toHaveProperty([`guardrail.rule.${c}`])
    expect(t("zh-CN")("guardrail.rule.CN_ID")).toContain("大陆")
  })

  it("lists what is checked and what is not, from the saved policy", () => {
    const rules: GuardrailRule[] = [{ category: "AI_KEY", checked: true, selected: true, can_turn_off: true }, { category: "NEW_KIND", checked: true, selected: true, can_turn_off: true }, { category: "EMAIL", personal: true, checked: false, selected: false, can_turn_off: true }]
    const show = (policy: Partial<GuardrailPolicy>) => renderToStaticMarkup(createElement(I18nProvider, null, createElement(GuardrailsSection, {
      policyState: { data: { action: "redact_restore", enable_secrets: true, rules, ...policy }, loading: false, error: undefined, reload: () => {} } as never,
    })))
    const on = show({ exempt_private_channel: true })
    for (const text of ["AI provider key", "NEW_KIND", "Checked: 2 of 2 kinds of keys", "receives these as they are", "&lt;&lt;TOLLARCH_SECRET_AI_KEY_", "Personal data: email address", "marked as internal", "Passwords"]) expect(on).toContain(text)
    expect(show({ exempt_private_channel: false })).not.toContain("marked as internal")
    const all = show({ rules: rules.map((r) => ({ ...r, checked: true, selected: true })) })
    expect(all).not.toContain("Personal data:")
    const off = show({ action: "off", rules: rules.map((r) => ({ ...r, checked: false })) })
    expect(off).toContain("Nothing is checked")
    expect(off).not.toContain("TOLLARCH_SECRET")
    expect(show({ action: "audit" })).not.toContain("TOLLARCH_SECRET")
    expect(off).toContain("AI provider key")
  })

  const rule = (category: string, over: Partial<GuardrailRule> = {}): GuardrailRule => ({ category, checked: true, selected: true, can_turn_off: true, ...over })
  const saved: GuardrailRule[] = [rule("AI_KEY"), rule("STRIPE_KEY"), rule("TOLLARCH_KEY", { can_turn_off: false }),
    rule("EMAIL", { personal: true, checked: false, selected: false }), rule("CN_PHONE", { personal: true, checked: false, selected: false })]
  const t = (locale: "en" | "zh-CN") => ((key, ...args) => translate(locale, key, ...args)) as Parameters<typeof guardrailChanges>[2]
  const policy = (over: Partial<GuardrailPolicy> = {}): GuardrailPolicy => ({ action: "redact_restore", enable_secrets: true, rules: saved, ...over })

  it("sends the kinds that are off, and only while their group is on", () => {
    expect(guardrailChoice(saved, { kinds: {} })).toEqual({ enable_secrets: true, enable_pii: false, off_kinds: [] })
    expect(guardrailChoice(saved, { kinds: { STRIPE_KEY: false, EMAIL: true } })).toEqual({ enable_secrets: true, enable_pii: true, off_kinds: ["STRIPE_KEY", "CN_PHONE"] })
    // Turning off every key that can be off leaves the Tollarch key on.
    expect(guardrailChoice(saved, { kinds: { STRIPE_KEY: false, AI_KEY: false } })).toEqual({ enable_secrets: true, enable_pii: false, off_kinds: ["AI_KEY", "STRIPE_KEY"] })
    expect(guardrailChoice(undefined, { kinds: {} })).toEqual({})
    // An old policy that checks no key. The gateway adds the Tollarch key.
    const none = saved.map((r) => ({ ...r, checked: false, selected: false }))
    expect(guardrailChoice(none, { kinds: {} }).enable_secrets).toBe(false)
    expect(guardrailChoice(none, { kinds: { AI_KEY: true } })).toEqual({ enable_secrets: true, enable_pii: false, off_kinds: ["STRIPE_KEY"] })
  })

  it("names what is no longer protected before saving", () => {
    const say = (draft: Parameters<typeof guardrailChanges>[1], over?: Partial<GuardrailPolicy>, locale: "en" | "zh-CN" = "en") => guardrailChanges(policy(over), draft, t(locale))
    expect(say({ kinds: {} })).toEqual({ count: 0, lines: [] })
    expect(say({ kinds: { STRIPE_KEY: true } }).count).toBe(0)
    expect(say({ kinds: { STRIPE_KEY: false } })).toEqual({ count: 1, lines: ["Will not be checked, sent to the provider as it is: Stripe key"] })
    expect(say({ kinds: { STRIPE_KEY: false } }, {}, "zh-CN").lines).toEqual(["不会检查，会原样发给供应商：Stripe 密钥"])
    expect(say({ kinds: { STRIPE_KEY: false, AI_KEY: false } }).lines[1]).toBe("Only this is still checked: Tollarch key")
    expect(say({ action: "off", kinds: {} })).toEqual({ count: 1, lines: ["Nothing is checked any more. The provider receives everything members send."] })
    expect(say({ action: "audit", kinds: { EMAIL: true } })).toEqual({ count: 2, lines: ["Will be checked: email address", "What is found is only recorded. The provider receives it."] })
    // While the guardrail is off, nothing on the page promises a check now.
    for (const [from, drafted] of [["off", undefined], ["block", "off"]] as const) {
      const lines = say({ action: drafted, kinds: { EMAIL: true, STRIPE_KEY: false } }, { action: from }).lines
      expect(lines.slice(-2)).toEqual(["Will not be checked when the guardrail is on again: Stripe key", "Will be checked when the guardrail is on again: email address"])
      expect(lines.length).toBe(drafted ? 3 : 2)
    }
    expect(say({ kinds: { STRIPE_KEY: false, AI_KEY: false } }, { action: "off" }).lines.join()).not.toContain("still checked")
    // The last kind of an old policy that checks personal data only.
    const last = saved.map((r) => ({ ...r, checked: r.category === "EMAIL", selected: r.category === "EMAIL" }))
    expect(say({ kinds: { EMAIL: false } }, { rules: last }).lines).toContain("Nothing is checked any more. The provider receives everything members send.")
    expect(say({ kinds: { EMAIL: false } }, { rules: last }, "zh-CN").lines).toContain("不再检查任何内容，成员发送的内容会原样发给供应商。")
  })

  it("moves a kind that is off to the box of what is not checked, and shows an example that is true", () => {
    const show = (over: Partial<GuardrailPolicy>) => renderToStaticMarkup(createElement(I18nProvider, null, createElement(GuardrailsSection, {
      policyState: { data: policy(over), loading: false, error: null, reload: () => {} },
    })))
    const box = (html: string) => html.slice(html.indexOf("guardrail-not-checked"))
    expect(box(show({}))).not.toContain("AI provider key")
    const off = show({ rules: saved.map((r) => r.category === "AI_KEY" ? { ...r, checked: false, selected: false, turned_off_by: "Alice", turned_off_at: "2026-12-23T06:00:00Z" } : r) })
    expect(box(off)).toContain("AI provider key")
    expect(off).toContain("Checked: 2 of 3 kinds of keys")
    expect(off).toContain("Turned off by Alice")
    expect(off).not.toContain("TOLLARCH_SECRET_AI_KEY")
    expect(off).toContain("TOLLARCH_SECRET_TOLLARCH_KEY")
    const none = show({ rules: saved.map((r) => ({ ...r, checked: false, selected: false })) })
    expect(none).toContain("Nothing is checked")
    expect(none).not.toContain("Reversible redaction is on")
    // The summary names personal data only when it is checked.
    const summary = (html: string) => html.slice(html.indexOf("guardrail-state"), html.indexOf("radiogroup"))
    expect(summary(show({}))).toContain("Checks chat requests for 3 kinds of keys, replacing what it finds")
    const both = summary(show({ rules: saved.map((r) => r.category === "EMAIL" ? { ...r, checked: true, selected: true } : r) }))
    expect(both).toContain("for 3 kinds of keys and 1 of 2 personal data formats, replacing what it finds")
    const every = { custom_patterns: ["a", "b"], rules: [...saved.map((r) => ({ ...r, checked: true, selected: true })), rule("CUSTOM", { can_turn_off: false })] }
    expect(summary(show({ ...every, action: "block" }))).toContain("for 3 kinds of keys, 2 personal data formats and 2 custom patterns, refusing any request with a match.")
    expect(summary(show({ ...every, action: "audit" }))).toContain("and 2 custom patterns. The provider still receives")
    expect(t("zh-CN")("settings.guardSummary.redact_restore", t("zh-CN")("settings.countLast", "9 类密钥", t("zh-CN")("settings.countPersonalOf", 4, 8)))).toBe("在对话请求里查找 9 类密钥和 8 种个人信息格式中的 4 种，换成占位符后再发出。")
    for (const action of ["block", "audit"] as const) expect(summary(show({ action }))).not.toMatch(/secret|personal/i)
    expect(summary(show({ rules: saved.map((r) => ({ ...r, checked: !r.can_turn_off, selected: !r.can_turn_off })) }))).toContain("for 1 kind of key, replacing")
    expect(summary(show({ rules: undefined }))).not.toContain("Checks chat requests")
    // While the guardrail is off, no kind is checked, so none is singled out.
    const guardOff = box(show({ action: "off", rules: saved.map((r) => ({ ...r, checked: false, selected: r.selected && r.category !== "STRIPE_KEY" })) }))
    expect(guardOff).toContain("Every kind of key and personal data")
    expect(guardOff.slice(0, guardOff.indexOf("</ul>"))).not.toContain("Stripe key")
    // The live region is there before it has anything to say.
    expect(show({})).toMatch(/<div role="status"[^>]*><\/div>/)
  })

  it("says in the selected zone when a kind was turned off", () => {
    vi.useFakeTimers({ now: new Date("2026-12-23T12:00:00Z") })
    const rules = [rule("AI_KEY"), rule("STRIPE_KEY", { checked: false, selected: false, turned_off_by: "Alice", turned_off_at: "2026-12-22T10:41:07Z" })]
    const show = (utc: boolean) => {
      vi.stubGlobal("localStorage", { getItem: (key: string) => key === "tollarch-time-zone" && utc ? "utc" : "" })
      return renderToStaticMarkup(createElement(I18nProvider, null, createElement(TimeZoneProvider, { local: "Asia/Shanghai", children: createElement(GuardrailsSection, {
        policyState: { data: policy({ rules }), loading: false, error: null, reload: () => {} },
      }) }))).replace(/<[^>]+>/g, "")
    }
    expect(show(false)).toContain("Turned off by Alice · Yesterday 18:41 UTC+8")
    expect(show(true)).toContain("Turned off by Alice · Yesterday 10:41 UTC")
  })

  it("gives a switch that is off 3:1 contrast with the page in both themes", () => {
    const css = readFileSync(join(__dirname, "../../index.css"), "utf8")
    const light = (hex: string) => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255)
      .map((c) => c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4)
      .reduce((sum, c, i) => sum + c * [0.2126, 0.7152, 0.0722][i], 0.05)
    const token = (name: string) => [...css.matchAll(new RegExp(`--${name}: (#[0-9a-f]{6});`, "g"))].map((m) => light(m[1]))
    const control = token("control"), page = token("background")
    expect(control).toHaveLength(2)
    control.forEach((c, i) => expect(Math.max(c, page[i]) / Math.min(c, page[i])).toBeGreaterThanOrEqual(3))
    const classes = readFileSync(join(__dirname, "../../components/ui/switch.tsx"), "utf8")
    expect(classes).toContain(" data-unchecked:bg-control ")
    // A locked switch keeps its full color, so that on and off stay apart.
    expect(classes).not.toContain("opacity")
    for (const part of ["data-checked:border-primary", "data-checked:bg-primary", "data-unchecked:border-control", "data-unchecked:bg-control"]) expect(classes).toContain(`data-disabled:${part}`)
  })

  it("validates and filters configuration audit events for the settings audit tab", () => {
    const events: ConfigAuditEvent[] = [
      {
        id: "evt_1",
        created_at: "2026-12-15T06:00:00Z",
        actor: "alice",
        auth_method: "oidc",
        action: "budget_pool.update",
        target_kind: "group",
        target_id: "eng",
        changed_fields: ["shared_pool_enabled", "shared_pool_monthly_micros"],
        summary: "enabled=true monthly=200000000",
        request_id: "req_pool_1",
      },
      {
        id: "evt_2",
        timestamp: "2026-12-15T07:00:00Z",
        actor: "bob",
        action: "settings.guardrails.update",
        target_kind: "guardrails_policy",
        target_id: "gateway",
        detail: "action=redact_restore",
      },
    ]
    expect(validConfigAudit({ events, matched: 2 })).toBe(true)
    expect(validConfigAudit({ config_events: events })).toBe(true)
    expect(validConfigAudit({ events: [{ actor: "alice", action: "x" } as ConfigAuditEvent] })).toBe(false)
    expect(extractAuditEvents({ events })).toHaveLength(2)
  })

  it("enforces zero inline style=, zero width overrides, and md:/lg:-only breakpoints across Track 3 pages", () => {
    const dir = join(__dirname, "..")
    const track3Files = [
      "people.tsx",
      "people/access.tsx",
      "people/actions.tsx",
      "settings.tsx",
      "changes/audit.tsx",
      "settings/diagnostics.tsx",
      "settings/editor.tsx",
      "settings/guardrails.tsx",
      "settings/instance.tsx",
    ]
    for (const rel of track3Files) {
      const content = readFileSync(join(dir, rel), "utf8")
      expect(content, rel).not.toMatch(/\bstyle=/)
      expect(content, rel).not.toMatch(/\bmax-w-(?:2xl|5xl)\b/)
      expect(content, rel).not.toMatch(/\b(?:sm|xl|2xl):/)
    }
  })

  it("generates mergeable configurations for OpenCode, Pi, and DeepSeek Harness (dsh)", () => {
    const models: Model[] = [
      { id: "tollarch/coding", protocols: ["openai-chat", "openai-responses"], claude: false },
    ]
    const base = "https://gateway.example.test"
    const oc = settings("opencode", models, {}, "unix", base)!.config
    expect(configPath(oc)).toBe("~/.config/opencode/opencode.json")
    expect(JSON.parse(manual(oc, "")).provider.tollarch.options.baseURL).toBe(base + "/v1")

    const pi = settings("pi", models, {}, "unix", base)!.config
    expect(configPath(pi)).toBe("~/.pi/agent/models.json")
    expect(JSON.parse(manual(pi, "")).providers.tollarch.api).toBe("openai-responses")

    const dsh = settings("dsh", models, {}, "windows", base)!.config
    expect(configPath(dsh)).toBe("%USERPROFILE%\\.dsh\\cordis.patch.yml")
    expect(manual(dsh, "")).toContain("apiKeyEnv: TOLLARCH_API_KEY")
  })

  it("accepts optional Day-2 forensic metadata on trace audit rows", () => {
    expect(validAudit({
      matched: 1,
      rows: [{
        request_id: "req_1",
        time: "2026-12-14T00:00:00Z",
        user: "alex",
        capability: "model:tollarch/coding",
        status: "ok",
        guardrail_action: "redact_restore",
        redacted_count: 2,
        adjustments: [{ items: [{ kind: "sampling_thinking", effect: "answer", codes: ["auto_stripped_sampling_params_for_thinking"] }] }],
        billed_service_tier: "priority",
        context_tier_applied: 1,
      }],
    })).toBe(true)
  })

  it("distinguishes damaged stored policy repair panel from transient 503 read errors", () => {
    const renderErr = (err: PortalError) => renderToStaticMarkup(createElement(I18nProvider, null, createElement(GuardrailsSection, {
      policyState: { data: undefined, loading: false, error: err, reload: () => {} },
    })))

    const blockedHtml = renderErr(new PortalError(503, "dmg-1", "", "guardrail_policy_unusable", { revision: 7, enforced: "blocked" }))
    expect(blockedHtml).toContain('data-testid="guardrail-repair"')
    expect(blockedHtml).toContain("Every model request is refused until the policy is replaced")
    expect(blockedHtml).toContain("Replace, and refuse requests with a match")
    expect(blockedHtml).toContain("Replace, and redact what is found")
    expect(blockedHtml).not.toMatch(/revision|7</)
    expect(blockedHtml).not.toContain('data-testid="guardrail-state"')
    expect(blockedHtml).not.toContain('data-testid="guardrail-rules"')
    expect(blockedHtml).not.toContain('data-testid="guardrail-save"')

    const prevHtml = renderErr(new PortalError(503, "dmg-2", "", "guardrail_policy_unusable", { revision: 9, enforced: "previous_valid" }))
    expect(prevHtml).toContain('data-testid="guardrail-repair"')
    expect(prevHtml).toContain("Requests are checked by the last valid policy")

    const transientHtml = renderErr(new PortalError(503, "unread-1"))
    expect(transientHtml).toContain("cannot be read at the moment")
    // It is not replaced by the default policy.
    expect(transientHtml).not.toMatch(/default policy|damaged/)
    expect(transientHtml).not.toContain('data-testid="guardrail-repair"')
  })

  it("names what a replacement keeps and what it loses before it is confirmed", () => {
    const say = (saved?: GuardrailRemains, locale: "en" | "zh-CN" = "en") => remainsLines(saved, t(locale))
    expect(say()).toEqual({ read: [], lost: ["Nothing. If it had custom patterns, they are lost. Add them again afterwards through the API."] })
    expect(say({ action: "block", enable_secrets: true, enable_pii: true, off_kinds: [], exempt_private_channel: false, min_score: 0.8, patterns_kept: 1, patterns_damaged: [2, 4] })).toEqual({
      read: ["Mode: Refuse request", "Every kind of key and personal data was checked", "1 custom pattern, which stays"],
      lost: ["The lowest score for a match was 0.8. It is lost, so the new policy counts every match. Set it again afterwards through the API.",
        "Damaged custom patterns, by their place in the list: 2, 4. They are lost. Add them again afterwards through the API."],
    })
    expect(say({ enable_secrets: true, enable_pii: false, off_kinds: ["STRIPE_KEY"], exempt_private_channel: true, min_score: 0, patterns_kept: 0, patterns_damaged: [3] }, "zh-CN")).toEqual({
      read: ["没有检查：Stripe 密钥、个人信息", "发给内网供应商的请求不检查", "读不出来：处理方式"],
      lost: ["有 1 条自定义规则损坏，是列表中的第 3 条。替换后会丢失，请之后通过 API 重新添加。"],
    })
    // A field that cannot be read is never shown as off.
    const unread = say({ action: "audit" })
    expect(unread.read).toEqual(["Mode: Record only", "Cannot be read: which kinds were checked, whether internal providers were checked, the lowest score for a match"])
    expect(unread.lost).toEqual(["Custom patterns cannot be read. If there were any, they are lost. Add them again afterwards through the API."])
  })

  it("tells a damaged policy from one that cannot be read, each with a next step", () => {
    const show = (alert: GuardrailAlertData) => renderToStaticMarkup(createElement(I18nProvider, null, createElement(GuardrailAlert, { alert })))
    const repair = 'href="/settings?tab=guardrails"'
    for (const [alert, says] of [
      [{ state: "unusable", enforced: "blocked" }, "Every model request is refused until the policy is replaced"],
      [{ state: "unusable", enforced: "previous_valid" }, "Requests are checked by the last valid policy"],
      [{ state: "unusable", enforced: "blocked", other_process: true }, "Another process of the gateway refuses every model request"],
    ] as const) {
      const html = show(alert)
      for (const text of ["damaged", says, repair]) expect(html).toContain(text)
    }
    for (const [alert, says] of [
      [{ state: "unreadable", enforced: "blocked" }, "Every model request that does not get it in time is refused. Tollarch tries again with each one. Check the database and how fast it answers."],
      [{ state: "unreadable", enforced: "previous_valid" }, "Check the database"],
      [{ state: "unreadable", enforced: "blocked", other_process: true }, "Check the log of that process"],
    ] as const) {
      const html = show(alert)
      expect(html).toContain(says)
      // The page cannot repair it, so nothing leads there.
      for (const text of ["damaged", repair]) expect(html).not.toContain(text)
    }
    expect(renderToStaticMarkup(createElement(I18nProvider, null, createElement(GuardrailAlert, {})))).toBe("")
  })

  it("preserves controlled drafts across remounts, flags conflicts without discarding edits, and rebases safely", () => {
    const rev1 = policy({ revision: 1 })
    const rev2 = policy({
      revision: 2,
      action: "block",
      rules: saved.map((r) => r.category === "EMAIL" ? { ...r, checked: true, selected: true } : r),
    })
    const edited: GuardrailEdited = { revision: 1, kinds: { STRIPE_KEY: false } }

    expect(hasGuardrailEdits(undefined)).toBe(false)
    expect(hasGuardrailEdits({ kinds: {} })).toBe(false)
    expect(hasGuardrailEdits(edited)).toBe(true)
    expect(guardrailHasUnsaved(rev1, undefined, t("en"))).toBe(false)
    expect(guardrailHasUnsaved(rev1, edited, t("en"))).toBe(true)
    expect(guardrailHasUnsaved(rev1, { revision: 1, action: "redact_restore", kinds: {} }, t("en"))).toBe(false)
    expect(guardrailHasUnsaved(rev2, edited, t("en"))).toBe(true)
    expect(guardrailHasUnsaved(undefined, edited, t("en"))).toBe(true)

    expect(guardrailConflictState(rev1, edited, false)).toEqual({ conflict: false, revisionChanged: false })
    expect(guardrailConflictState(rev1, edited, true)).toEqual({ conflict: true, revisionChanged: false })
    expect(guardrailConflictState(rev2, edited, false)).toEqual({ conflict: true, revisionChanged: true })
    expect(guardrailConflictState(rev2, undefined, false)).toEqual({ conflict: false, revisionChanged: false })

    // Rebase keeps the user's draft choice on rev2 while dropping no-op conflicts.
    expect(rebaseGuardrailDraft(rev2, edited, t("en"))).toEqual({ revision: 2, action: undefined, kinds: { STRIPE_KEY: false } })
    expect(rebaseGuardrailDraft(rev2, { revision: 1, kinds: { EMAIL: true } }, t("en"))).toBeUndefined()

    const renderControlled = (data: GuardrailPolicy, draft?: GuardrailEdited, conflict?: GuardrailConflict) =>
      renderToStaticMarkup(createElement(I18nProvider, null, createElement(GuardrailsSection, {
        policyState: { data, loading: false, error: null, reload: () => {} },
        edited: draft,
        onEditedChange: () => {},
        conflict,
        onConflictChange: () => {},
      })))

    // Simulates switching away and back with the parent-owned draft on the same revision.
    const remounted = renderControlled(rev1, edited)
    expect(remounted).toContain("1 change not saved")
    expect(remounted).toContain("Stripe key")
    expect(remounted).not.toContain('data-testid="guardrail-conflict"')

    // When the live policy advances to revision 2, the draft stays visible for comparison,
    // Save is blocked, and both Discard and Keep changes actions are offered.
    const conflicted = renderControlled(rev2, edited)
    expect(conflicted).toContain('data-testid="guardrail-conflict"')
    expect(conflicted).toContain('data-action="block"')
    expect(conflicted).toContain("Latest policy")
    expect(conflicted).toContain('data-guardrail-action="block"')
    expect(conflicted).toContain("Discard changes")
    expect(conflicted).toContain("Keep changes on latest policy")
    expect(conflicted).toContain("Will not be checked, sent to the provider as it is: Stripe key")
    expect(conflicted).toMatch(/<button[^>]*disabled=""[^>]*>Save guardrail policy<\/button>/)
    expect(conflicted).not.toMatch(/revision\s*[12]/i)
    // Multi-line sandbox uses a 3-row textarea primitive instead of a single-line input.
    const sandbox = conflicted.slice(conflicted.indexOf("Try it"))
    expect(sandbox).toContain("<textarea")
    expect(sandbox).toContain('data-slot="textarea"')
    expect(sandbox).toContain('rows="3"')
    expect(sandbox).toContain('aria-label="Sample text"')
    expect(sandbox).toContain('placeholder="Paste a sample token to preview redaction"')
    expect(sandbox).not.toContain("<input")

    // Controlled 409 conflict survives remount even when the backend revision has not moved yet.
    const carriedConflict = renderControlled(rev1, edited, { requestId: "req-409-tab" })
    expect(carriedConflict).toContain('data-testid="guardrail-conflict"')
    expect(carriedConflict).toContain("req-409-tab")
    expect(carriedConflict).toContain("Reload latest policy")
    expect(carriedConflict).toMatch(/<button[^>]*disabled=""[^>]*>Keep changes on latest policy<\/button>/)
    expect(carriedConflict).toMatch(/<button[^>]*disabled=""[^>]*>Save guardrail policy<\/button>/)

    // Post-409 reload keeps showing the newer written policy until a fresh read arrives.
    const rev1Fresh = policy({ revision: 1 })
    const rev3 = policy({ revision: 3, action: "audit" })
    expect(resolveGuardrailData(rev1, null, rev2)).toBe(rev2)
    expect(resolveGuardrailData(rev1, null, rev2, { baseline: rev1 })).toBe(rev2)
    expect(resolveGuardrailData(rev3, null, rev2, { baseline: rev1 })).toBe(rev3)
    expect(resolveGuardrailData(rev1Fresh, null, rev2, { baseline: rev1 })).toBe(rev1Fresh)
    expect(resolveGuardrailData(rev1, new Error("boom"), rev2, { baseline: rev1 })).toBeUndefined()
  })

  it("groups personal data into four region-neutral switches with examples, partly-off state, and both locales", () => {
    const grouped: GuardrailRule[] = [
      rule("AI_KEY"),
      rule("TOLLARCH_KEY", { can_turn_off: false }),
      rule("EMAIL", { personal: true, group: "email", checked: true, selected: true }),
      rule("CN_PHONE", { personal: true, group: "phone", checked: true, selected: true }),
      rule("INTL_PHONE", { personal: true, group: "phone", checked: false, selected: false }),
      rule("US_PHONE", { personal: true, group: "phone", checked: false, selected: false }),
      rule("CN_ID", { personal: true, group: "id_number", checked: true, selected: true }),
      rule("US_SSN", { personal: true, group: "id_number", checked: false, selected: false }),
      rule("BANK_CARD", { personal: true, group: "bank_account", checked: true, selected: true }),
      rule("IBAN", { personal: true, group: "bank_account", checked: false, selected: false }),
    ]
    const render = (locale: "en" | "zh-CN", rules: GuardrailRule[]) => {
      vi.stubGlobal("localStorage", { getItem: (k: string) => k === LOCALE_KEY ? locale : "" })
      return renderToStaticMarkup(createElement(I18nProvider, null, createElement(GuardrailsSection, {
        policyState: { data: policy({ rules }), loading: false, error: null, reload: () => {} },
      })))
    }

    const enHtml = render("en", grouped)
    // 部分个人信息格式开启时，顶部摘要写清“N of M personal data formats”。
    expect(enHtml).toContain("4 of 8 personal data formats")
    // 四个通用分组开关均存在，且无单一地区命名的开关。
    for (const id of ["email", "phone", "id_number", "bank_account"]) expect(enHtml).toContain(`data-kind="${id}"`)
    for (const label of ["Email address", "Phone number", "ID number", "Bank card and account"]) expect(enHtml).toContain(label)
    // 每行展示格式示例，且“不会检查”提示其他格式的电话、证件以及 IBAN 以外的银行账号不识别。
    for (const example of ["name@example.com", "+44 20 7946 0958", "(415) 555-0123", "123-45-6789", "DE89 3704 0044 0532 0130 00"]) expect(enHtml).toContain(example)
    expect(enHtml).toContain("Phone and ID numbers in other formats, and bank account numbers other than IBAN")
    // 单格式分组（Email address）无格式明细说明。
    const emailBlock = enHtml.slice(enHtml.indexOf('data-kind="email"'), enHtml.indexOf('data-kind="phone"'))
    expect(emailBlock).not.toContain("Checks:")
    expect(emailBlock).not.toContain("Does not check:")
    // 部分开启使用中性徽章、开关第三视觉态（aria-checked 仍为 false）、现在时说明、下次点击提示，且未检查芯片按顺序置淡。
    expect(enHtml).toContain('data-kind="phone" data-partial="true"')
    const phoneBlock = enHtml.slice(enHtml.indexOf('data-kind="phone"'), enHtml.indexOf('data-kind="id_number"'))
    expect(phoneBlock).toMatch(/data-variant="secondary"[^>]*>Partly on</)
    expect(phoneBlock).toContain("Checks: mainland China mobile number. Does not check: international phone number, North American phone number.")
    expect(phoneBlock).toContain("The switch turns on every format.")
    expect(phoneBlock).toContain('data-slot="switch"')
    expect(phoneBlock).toContain('data-partial=""')
    expect(phoneBlock).toContain('aria-checked="false"')
    expect(phoneBlock).not.toContain('aria-checked="true"')
    expect(phoneBlock).not.toContain("turned off by")
    expect(phoneBlock).toMatch(/139…<\/code>[\s\S]*data-dimmed="true"[^>]*>\+44 20 7946 0958<\/code>/)
    expect(phoneBlock).not.toMatch(/data-dimmed="true"[^>]*>139…<\/code>/)

    // 全开与全关的多格式分组也显示单边现在时说明。
    const allOnEn = render("en", grouped.map((r) => r.personal ? { ...r, checked: true, selected: true } : r))
    expect(allOnEn).toContain("8 personal data formats")
    expect(allOnEn).toContain("Checks: mainland China mobile number, international phone number, North American phone number.")
    expect(allOnEn).not.toContain("Does not check:")
    const allOffEn = render("en", grouped.map((r) => r.personal ? { ...r, checked: false, selected: false } : r))
    expect(allOffEn).toContain("Does not check: mainland China mobile number, international phone number, North American phone number.")

    // 示例与说明同序：检查的格式在前，未检查的在后并置淡。
    const secondOn = render("en", grouped.map((r) => r.group === "phone" ? { ...r, checked: r.category === "US_PHONE", selected: r.category === "US_PHONE" } : r))
    const reordered = secondOn.slice(secondOn.indexOf('data-kind="phone"'), secondOn.indexOf('data-kind="id_number"'))
    expect(reordered).toContain("Checks: North American phone number. Does not check: mainland China mobile number, international phone number.")
    const chips = [...reordered.matchAll(/<code( data-dimmed="true")?[^>]*>([^<]*)<\/code>/g)].map((m) => [m[2], !m[1]])
    const shapes = (category: string, active: boolean) => RULE_SHAPE[category].split("  ").map((part) => [part, active])
    expect(chips).toEqual([...shapes("US_PHONE", true), ...shapes("CN_PHONE", false), ...shapes("INTL_PHONE", false)])

    // 护栏关闭时，说明写的是开启后的结果。
    vi.stubGlobal("localStorage", { getItem: (k: string) => k === LOCALE_KEY ? "en" : "" })
    const guardOff = renderToStaticMarkup(createElement(I18nProvider, null, createElement(GuardrailsSection, {
      policyState: { data: policy({ action: "off", rules: grouped.map((r) => ({ ...r, checked: false })) }), loading: false, error: null, reload: () => {} },
    })))
    expect(guardOff).toContain("When on, checks: mainland China mobile number. Does not check: international phone number, North American phone number.")

    // 中文界面同样呈现四个分组、部分开启状态、中国大陆手机号/中国大陆身份证号标签与说明文案。
    const zhHtml = render("zh-CN", grouped)
    for (const label of ["8 种个人信息格式中的 4 种", "邮箱", "电话号码", "身份证件号", "银行卡与账户", "部分开启", "中国大陆手机号", "中国大陆身份证号", "其他格式的电话号码、身份证件号，以及 IBAN 以外的银行账号", "点开关会开启全部格式。"]) {
      expect(zhHtml).toContain(label)
    }
    expect(zhHtml).toContain("会检查：中国大陆手机号。不检查：国际电话号码、北美电话号码。")
    expect(zhHtml).not.toContain("已检查：")
    const zhEmailBlock = zhHtml.slice(zhHtml.indexOf('data-kind="email"'), zhHtml.indexOf('data-kind="phone"'))
    expect(zhEmailBlock).not.toContain("会检查：")
    expect(zhEmailBlock).not.toContain("不检查：")

    // 仅部分格式有操作人关闭记录时，逐格式显示关闭人，不归因整个分组，也不把无关闭人的升级规则项算到人头上。
    const attributed: GuardrailRule[] = [
      rule("TOLLARCH_KEY", { can_turn_off: false }),
      rule("BANK_CARD", { personal: true, group: "bank_account", checked: true, selected: true }),
      rule("IBAN", { personal: true, group: "bank_account", checked: false, selected: false, turned_off_by: "Alice", turned_off_at: "2026-12-22T10:41:07Z" }),
      rule("CN_PHONE", { personal: true, group: "phone", checked: false, selected: false, turned_off_by: "Bob", turned_off_at: "2026-12-22T10:41:07Z" }),
      rule("INTL_PHONE", { personal: true, group: "phone", checked: false, selected: false }),
      rule("US_PHONE", { personal: true, group: "phone", checked: false, selected: false }),
    ]
    const attrEn = render("en", attributed)
    expect(attrEn).toContain("IBAN: turned off by Alice")
    expect(attrEn).toContain("Mainland China mobile number: turned off by Bob")
    expect(attrEn).not.toContain("Turned off by Bob")
    const attrZh = render("zh-CN", attributed)
    expect(attrZh).toContain("国际银行账号（IBAN）：由 Alice 关闭")
    expect(attrZh).toContain("中国大陆手机号：由 Bob 关闭")
    expect(attrZh).not.toContain(">由 Bob 关闭")

    // 不动部分开启的分组时，保存保留原有 off_kinds；点开分组后该组全部开启。
    expect(guardrailChoice(grouped, { kinds: {} })).toEqual({
      enable_secrets: true,
      enable_pii: true,
      off_kinds: ["INTL_PHONE", "US_PHONE", "US_SSN", "IBAN"],
    })
    expect(guardrailChoice(grouped, { kinds: { INTL_PHONE: true, US_PHONE: true } })).toEqual({
      enable_secrets: true,
      enable_pii: true,
      off_kinds: ["US_SSN", "IBAN"],
    })
    // 把全关的分组一次全开时，变更栏合并按组名提示且只记 1 处修改。
    const allOff = grouped.map((r) => r.personal ? { ...r, checked: false, selected: false } : r)
    expect(guardrailChanges(policy({ rules: allOff }), { kinds: { CN_PHONE: true, INTL_PHONE: true, US_PHONE: true } }, t("en"))).toEqual({
      count: 1,
      lines: ["Will be checked: phone number"],
    })
    expect(guardrailChanges(policy({ rules: allOff }), { kinds: { CN_PHONE: true, INTL_PHONE: true, US_PHONE: true } }, t("zh-CN"))).toEqual({
      count: 1,
      lines: ["将会检查：电话号码"],
    })
  })

  it("cycles a saved partly-on group through all on, all off, and back to partly on without discarding other edits", () => {
    const partialRules: GuardrailRule[] = [
      rule("STRIPE_KEY"),
      rule("TOLLARCH_KEY", { can_turn_off: false }),
      rule("CN_PHONE", { personal: true, group: "phone", checked: true, selected: true }),
      rule("INTL_PHONE", { personal: true, group: "phone", checked: false, selected: false }),
      rule("US_PHONE", { personal: true, group: "phone", checked: false, selected: false }),
    ]
    const phoneGroup = { id: "phone", rules: partialRules.filter((r) => r.group === "phone") }
    const basePolicy = policy({ revision: 3, rules: partialRules })
    const chosenOf = (kinds: Record<string, boolean>) => (r: GuardrailRule) => kinds[r.category] ?? r.selected
    const renderSaveBar = (kinds: Record<string, boolean>) => {
      const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(GuardrailsSection, {
        policyState: { data: basePolicy, loading: false, error: null, reload: () => {} },
        edited: { revision: 3, kinds },
        onEditedChange: () => {},
      })))
      return {
        html,
        saveBar: html.slice(html.indexOf('data-testid="guardrail-save"'), html.indexOf("Try it")),
      }
    }

    // 保留另一项未保存改动（STRIPE_KEY 关闭）。
    let kinds: Record<string, boolean> = { STRIPE_KEY: false }
    const step0 = renderSaveBar(kinds)
    expect(step0.html).toContain("The switch turns on every format.")

    // 第 1 次点击：部分开启 -> 全开；未保存的选择只说保存后的情况，不用现在时
    kinds = applyGuardrailKindsPatch(kinds, nextPersonalGroupPatch(phoneGroup, chosenOf(kinds), true))
    expect(kinds).toEqual({ STRIPE_KEY: false, CN_PHONE: true, INTL_PHONE: true, US_PHONE: true })
    const step1 = renderSaveBar(kinds)
    expect(step1.html).toContain("After saving, checks: mainland China mobile number, international phone number, North American phone number.")
    expect(step1.html).not.toContain(">Checks: mainland China mobile number, international")
    expect(step1.saveBar).toContain("2 changes not saved")
    expect(step1.saveBar).toContain("Will not be checked, sent to the provider as it is: Stripe key")
    expect(step1.saveBar).toContain("Will be checked: international phone number, North American phone number")

    // 第 2 次点击：全开 -> 全关，提示再点恢复已保存的选择，并列出格式名
    kinds = applyGuardrailKindsPatch(kinds, nextPersonalGroupPatch(phoneGroup, chosenOf(kinds), false))
    expect(kinds).toEqual({ STRIPE_KEY: false, CN_PHONE: false, INTL_PHONE: false, US_PHONE: false })
    const step2 = renderSaveBar(kinds)
    expect(step2.html).toContain("The switch goes back to the saved choice: mainland China mobile number.")
    expect(step2.html).not.toContain("Does not check: mainland China mobile number")
    expect(step2.html).toContain("After saving: sent to the provider as it is (mainland China mobile number, international phone number, North American phone number).")
    expect(step2.saveBar).toContain("2 changes not saved")
    expect(step2.saveBar).toContain("Will not be checked, sent to the provider as it is: Stripe key, mainland China mobile number")

    // 第 3 次点击：全关 -> 回到已保存的部分开启（移除 phone 组草稿键，保留 STRIPE_KEY 改动）
    kinds = applyGuardrailKindsPatch(kinds, nextPersonalGroupPatch(phoneGroup, chosenOf(kinds), true))
    expect(kinds).toEqual({ STRIPE_KEY: false })
    const step3 = renderSaveBar(kinds)
    expect(step3.html).toContain('data-kind="phone" data-partial="true"')
    expect(step3.html).toContain("The switch turns on every format.")
    expect(step3.saveBar).toContain("1 change not saved")
    expect(step3.saveBar).toContain("Will not be checked, sent to the provider as it is: Stripe key")
    expect(step3.saveBar).not.toContain("phone number")
    expect(step3.saveBar).not.toContain("mobile number")

    // 中文界面同样给出这些提示。
    vi.stubGlobal("localStorage", { getItem: (k: string) => k === LOCALE_KEY ? "zh-CN" : "" })
    const zhStep1 = renderSaveBar({ STRIPE_KEY: false, CN_PHONE: true, INTL_PHONE: true, US_PHONE: true })
    expect(zhStep1.html).toContain("保存后会检查：中国大陆手机号、国际电话号码、北美电话号码。")
    expect(zhStep1.html).not.toContain(">会检查：中国大陆手机号、国际电话号码")
    const zhStep2 = renderSaveBar({ STRIPE_KEY: false, CN_PHONE: false, INTL_PHONE: false, US_PHONE: false })
    expect(zhStep2.html).toContain("再点开关会恢复已保存的选择：中国大陆手机号。")
    expect(zhStep2.html).toContain("保存后会原样发给供应商（中国大陆手机号、国际电话号码、北美电话号码）。")
  })

  it("states in the present tense only what is in force while the mode is changed and not saved", () => {
    const names = "mainland China mobile number, international phone number, North American phone number"
    const phone = (checked: boolean, selected = true) => ["CN_PHONE", "INTL_PHONE", "US_PHONE"].map((c) => rule(c, { personal: true, group: "phone", checked, selected }))
    const row = (saved: Partial<GuardrailPolicy>, edited: { action?: GuardrailPolicy["action"]; kinds: Record<string, boolean> }, locale = "en") => {
      vi.stubGlobal("localStorage", { getItem: (k: string) => k === LOCALE_KEY ? locale : "" })
      const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(GuardrailsSection, {
        policyState: { data: policy({ revision: 3, ...saved }), loading: false, error: null, reload: () => {} },
        edited: { revision: 3, ...edited },
        onEditedChange: () => {},
      })))
      const from = html.indexOf('data-kind="phone"')
      return html.slice(from, html.indexOf("</div></div>", html.indexOf("-info", from)))
    }

    // 已保存为关闭、草稿切到可逆脱敏：现在什么都不检查，说明只能说保存后。
    const savedOff = { action: "off" as const, rules: [rule("STRIPE_KEY", { checked: false }), ...phone(false)] }
    const turningOn = row(savedOff, { action: "redact_restore", kinds: {} })
    expect(turningOn).toContain(`After saving, checks: ${names}.`)
    expect(turningOn).not.toContain(`>Checks: ${names}.`)
    expect(row(savedOff, { action: "redact_restore", kinds: {} }, "zh-CN")).toContain("保存后会检查：中国大陆手机号、国际电话号码、北美电话号码。")
    // 草稿仍为关闭时，说明是有条件的。
    expect(row(savedOff, { kinds: {} })).toContain(`When on, checks: ${names}.`)

    // 已保存为可逆脱敏且在检查、草稿切到关闭并关掉分组：现在仍在检查，不能写“不检查”。
    const savedOn = { action: "redact_restore" as const, rules: [rule("STRIPE_KEY"), ...phone(true)] }
    const turningOff = row(savedOn, { action: "off", kinds: { CN_PHONE: false, INTL_PHONE: false, US_PHONE: false } })
    expect(turningOff).toContain(`When on, does not check: ${names}.`)
    expect(turningOff).not.toContain(`>Does not check: ${names}.`)
    expect(turningOff).not.toContain("Not checked when the guardrail is on.")
    expect(row(savedOn, { action: "off", kinds: { CN_PHONE: false, INTL_PHONE: false, US_PHONE: false } }, "zh-CN")).toContain("开启后不检查：中国大陆手机号、国际电话号码、北美电话号码。")
    // 没有改动时，正在生效的检查用现在时。
    expect(row(savedOn, { kinds: {} })).toContain(`>Checks: ${names}.`)
    // 已保存为关闭且分组全关、草稿切到开启：保存前后都不检查，现在时成立。
    const savedOffNone = { action: "off" as const, rules: [rule("STRIPE_KEY", { checked: false }), ...phone(false, false)] }
    expect(row(savedOffNone, { action: "redact_restore", kinds: {} })).toContain(`>Does not check: ${names}.`)
  })
})
