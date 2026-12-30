import { navSections, PAGES, visibleInNav, type NavSectionKey, type PageId } from "@/lib/routes"

// Other words for a page, in both languages whatever the console shows. They are
// never on screen, so they include the words of other gateways.
const PAGE_WORDS: Record<PageId, string> = {
  home: "overview dashboard home start summary statistics cost 概览 首页 主页 仪表盘 总览 看板 统计 花费",
  inbox: "inbox pending to do todo task approval approve access request 待办 待处理 审批 申请 批准",
  status: "system health status monitor monitoring alert incident uptime latency 运行状态 健康 监控 告警 故障 可用性 延迟",
  traces: "request records log logs trace call calls failure error debug reconcile focus 请求记录 日志 调用 追踪 排查 报错 失败 计费分组 对账",
  vendors: "provider vendor supplier channel upstream account credential 供应商 渠道 上游 厂商 服务商 账户 凭证",
  models: "model route alias fixed name price pricing 模型 线路 路由 别名 固定模型名 价格 定价",
  people: "member people user team group budget quota limit invite service account 成员 用户 人员 团队 分组 预算 额度 上限 邀请 服务账号 permission 权限",
  plugins: "plugin plugins extensions add-ons subscription 插件 扩展 订阅",
  settings: "settings configuration preferences system guardrail proxy export billing 系统设置 配置 安全护栏 脱敏 代理 导出 账单 currency exchange rate 币种 货币 汇率",
  changes: "change history audit log 操作审计 变更 修改记录 历史 审计日志",
  connect: "my models available models limit quota balance remaining 模型 可用模型 额度 余额 剩余 上限",
  "member-tools": "personal key api-key apikey token secret 个人密钥 密钥 令牌",
  "member-connect": "client setup connect configure claude code codex cursor opencode gemini sdk 客户端 接入 配置 编辑器",
  cli: "command line cli terminal shell install tollarch 命令行 终端 安装",
  usage: "my usage spend cost bill requests history 我的用量 用量 消费 花费 费用 账单 我的请求",
  "member-api": "api reference docs documentation endpoint curl base url 接口 文档 参考 示例",
  account: "account profile device session sign in password 账号 个人资料 设备 登录 会话 密码",
}

/** How well a query fits: 0 is a name or another word for it, 3 only a part. Null is no match. */
function rank(query: string, label: string, words: string, path: string): number | null {
  const text = query.trim().toLowerCase().replace(/\s+/g, " "), name = label.toLowerCase(), others = ` ${words} `
  // A Latin word counts from its start, so "log" does not find "catalog". Chinese has no spaces to tell.
  const found = (token: string) => (name + " " + path).includes(token) || others.includes(/^[\x20-\x7e]+$/.test(token) ? " " + token : token)
  // "devices" finds "device".
  if (!text.split(" ").every(token => found(token) || token.length > 3 && token.endsWith("s") && found(token.slice(0, -1)))) return null
  if (name === text || others.includes(` ${text} `) || others.includes(` ${text.replace(/s$/, "")} `)) return 0
  return name.startsWith(text) ? 1 : name.includes(text) ? 2 : 3
}

// With the same fit, the page stands before its actions.
const byRank = (a: { rank: number; category?: string }, b: { rank: number; category?: string }) =>
  a.rank - b.rank || Number(a.category === "action") - Number(b.category === "action")

export function destinations(admin: boolean, query: string, title: (id: PageId) => string, request: (id: string) => string, cliAvailable = true) {
  const text = query.trim()
  const pages = PAGES.filter(p => (admin || !p.admin) && (visibleInNav(p, cliAvailable) || p.id === "member-api" || p.id === "account"))
    .sort((a, b) => Number(b.admin) - Number(a.admin))
    .flatMap(p => {
      const label = title(p.id), fit = rank(query, label, PAGE_WORDS[p.id], p.path)
      return fit === null ? [] : [{ path: p.path, label, rank: fit }]
    })
    .sort(byRank)
  // Gateway IDs are 8 hex bytes. Accept both req_ and req- prefixed IDs,
  // but never send an arbitrary pasted string into browser history.
  if (/^(?:[a-f\d]{16}|req[-_][\w.+/-]{1,120})$/i.test(text)) {
    pages.unshift({ path: (admin ? "/traces?id=" : "/usage?record=") + encodeURIComponent(text), label: request(text), rank: 0 })
  }
  return pages
}

export type CommandCategory = "request" | "action" | "page"
export type CommandIconKind = "search" | "plus" | "key" | "setup" | "wallet" | "page"
export type CommandItem = {
  id: string
  category: CommandCategory
  path: string
  label: string
  icon: CommandIconKind
  rank: number
  admin?: boolean
  pageId?: PageId
}

export type ActionId =
  | "add-vendor"
  | "add-model"
  | "manage-budgets"
  | "new-key"
  | "setup-claude"
  | "setup-codex"
  | "setup-cursor"

type ActionSpec = {
  id: ActionId
  admin: boolean
  path: string
  keywords: string
  icon: CommandIconKind
}

const ACTION_SPECS: readonly ActionSpec[] = [
  { id: "add-vendor", admin: true, path: "/vendors?add=1", keywords: "add vendor provider key 添加供应商 新建供应商 接入供应商 供应商 账户", icon: "plus" },
  { id: "add-model", admin: true, path: "/models?add=1", keywords: "add model route fixed name 添加模型 新建线路 固定模型名 模型", icon: "plus" },
  { id: "manage-budgets", admin: true, path: "/people?groups", keywords: "set limits budget pool quota limit group 设置额度 配置预算 成员上限 上限 预算 额度 分组", icon: "wallet" },
  { id: "new-key", admin: false, path: "/keys?new=1", keywords: "create new api-key apikey token 创建密钥 新建密钥 个人密钥 密钥", icon: "key" },
  { id: "setup-claude", admin: false, path: "/connect/tools?client=claude", keywords: "setup claude code connect 配置claude 接入claude 客户端", icon: "setup" },
  { id: "setup-codex", admin: false, path: "/connect/tools?client=codex", keywords: "setup codex connect 配置codex 接入codex 客户端", icon: "setup" },
  { id: "setup-cursor", admin: false, path: "/connect/tools?client=cursor", keywords: "setup cursor connect 配置cursor 接入cursor 客户端", icon: "setup" },
]

export function commandItems(
  admin: boolean,
  query: string,
  title: (id: PageId) => string,
  actionLabel: (id: ActionId) => string,
  request: (id: string) => string,
  cliAvailable = true,
): CommandItem[] {
  const text = query.trim()
  const out: CommandItem[] = []

  let requestPath: string | null = null
  if (/^(?:[a-f\d]{16}|req[-_][\w.+/-]{1,120})$/i.test(text)) {
    requestPath = (admin ? "/traces?id=" : "/usage?record=") + encodeURIComponent(text)
    out.push({
      id: `request:${text}`,
      category: "request",
      path: requestPath,
      label: request(text),
      icon: "search",
      rank: 0,
    })
  }

  for (const spec of ACTION_SPECS) {
    if (spec.admin && !admin) continue
    const label = actionLabel(spec.id), fit = rank(query, label, spec.keywords, spec.path)
    if (fit !== null) {
      out.push({
        id: `action:${spec.id}`,
        category: "action",
        admin: spec.admin,
        path: spec.path,
        label,
        icon: spec.icon,
        rank: fit,
      })
    }
  }

  const pageByPath = new Map(PAGES.map((p) => [p.path, p]))
  const pageDestinations = destinations(admin, query, title, request, cliAvailable)
  for (const p of pageDestinations) {
    if (requestPath && p.path === requestPath) continue
    const page = pageByPath.get(p.path)!
    out.push({
      id: `page:${p.path}`,
      category: "page",
      path: p.path,
      label: p.label,
      icon: "page",
      rank: p.rank,
      pageId: page.id,
      admin: page.admin,
    })
  }

  return out
}

// Before a search an administrator sees every page of the gateway, and of the own
// pages those that start a task. The other pages are in the sidebar and in a search.
const PERSONAL_SUGGESTIONS = ["action:new-key", "page:/connect", "page:/connect/tools"]
const MEMBER_SUGGESTIONS = 4

export type CommandGroup = CommandCategory | NavSectionKey

/** The groups on screen. An administrator's have the names and the order of the sidebar.
 * A search puts the best match first, so that Enter opens it. */
export function commandGroups(admin: boolean, query: string, items: CommandItem[]): { category: CommandGroup; items: CommandItem[] }[] {
  const sections = navSections(true)
  const area = (item: CommandItem): NavSectionKey =>
    sections.find(s => s.pages.some(p => p.id === item.pageId))?.key ?? (item.admin ? "governance" : "personal")
  const order: CommandGroup[] = admin ? ["request", ...sections.map(s => s.key)] : ["request", "action", "page"]
  const groups = order.map(category => {
    const matches = items.filter(item => (admin && item.category !== "request" ? area(item) : item.category) === category)
    if (query.trim()) return { category, items: matches.sort(byRank) }
    if (!admin) return { category, items: matches.slice(0, MEMBER_SUGGESTIONS) }
    return { category, items: category === "personal" ? matches.filter(item => PERSONAL_SUGGESTIONS.includes(item.id)) : matches }
  }).filter(group => group.items.length)
  return query.trim() ? groups.sort((a, b) => a.items[0].rank - b.items[0].rank) : groups
}
