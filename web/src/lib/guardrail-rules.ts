import type { useI18n } from "@/i18n"
import { en } from "@/i18n/en"

export type GuardrailRule = {
  category: string; personal?: boolean; group?: string; checked: boolean
  // The choice, which holds while the guardrail is off, and whether it may change.
  selected: boolean; can_turn_off: boolean
  turned_off_by?: string; turned_off_at?: string
}

export type PersonalRuleGroup = {
  id: string
  rules: GuardrailRule[]
}

// 内置规则的格式示例，不包含真实敏感值；检查哪些类别由网关决定。
export const RULE_SHAPE: Record<string, string> = {
  PRIVATE_KEY: "-----BEGIN … PRIVATE KEY-----",
  AWS_ACCESS_KEY: "AKIA…  ASIA…",
  GITHUB_TOKEN: "ghp_…  github_pat_…",
  AI_KEY: "sk-…",
  GOOGLE_KEY: "AIza…",
  SLACK_TOKEN: "xoxb-…  xoxp-…",
  STRIPE_KEY: "sk_live_…  rk_live_…  sk_test_…",
  TOLLARCH_KEY: "tla_…",
  DATABASE_URL: "postgres://user:password@…",
  EMAIL: "name@example.com",
  CN_PHONE: "139…  +86139…",
  INTL_PHONE: "+44 20 7946 0958",
  US_PHONE: "(415) 555-0123  415-555-0123",
  CN_ID: "110000…018X",
  US_SSN: "123-45-6789",
  BANK_CARD: "4111 1111 1111 1111",
  IBAN: "DE89 3704 0044 0532 0130 00",
}

/** A rule's name, or its code when this page does not know it yet. */
export function ruleName(category: string, t: ReturnType<typeof useI18n>["t"]) {
  const key = `guardrail.rule.${category}`
  return key in en ? t(key as keyof typeof en) : category
}

/** The same name at the start of a line. */
export function ruleTitle(category: string, t: ReturnType<typeof useI18n>["t"]) {
  const name = ruleName(category, t)
  return name.charAt(0).toUpperCase() + name.slice(1)
}

/** 个人信息分组名；页面未收录该分组时回退到规则名。 */
export function groupName(group: string, t: ReturnType<typeof useI18n>["t"]) {
  const key = `guardrail.group.${group}`
  return key in en ? t(key as keyof typeof en) : ruleName(group, t)
}

/** 行首使用的个人信息分组标题。 */
export function groupTitle(group: string, t: ReturnType<typeof useI18n>["t"]) {
  const name = groupName(group, t)
  return name.charAt(0).toUpperCase() + name.slice(1)
}

/** 按后端下发的 group 字段聚合个人信息规则，前端不维护独立的类别分组表（INV-13）。 */
export function personalGroups(rules: GuardrailRule[]): PersonalRuleGroup[] {
  const out: PersonalRuleGroup[] = []
  const byId = new Map<string, PersonalRuleGroup>()
  for (const r of rules) {
    if (!r.personal) continue
    const id = r.group || r.category
    let g = byId.get(id)
    if (!g) {
      g = { id, rules: [] }
      byId.set(id, g)
      out.push(g)
    }
    g.rules.push(r)
  }
  return out
}

export const validRules = (rules?: GuardrailRule[]) => rules === undefined || (Array.isArray(rules) &&
  rules.every((r) => typeof r?.category === "string" && [r.checked, r.selected, r.can_turn_off].every((v) => typeof v === "boolean")
    && [r.group, r.turned_off_by, r.turned_off_at].every((v) => v === undefined || typeof v === "string")))
