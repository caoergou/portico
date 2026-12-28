export const allTabs = ["members", "groups", "services"] as const
export type TabKey = (typeof allTabs)[number]

export function peopleTab(query: URLSearchParams): TabKey {
  const panelParam = query.get("panel")
  const panelTab: TabKey = panelParam === "create-group" ? "groups" : panelParam === "new-service" ? "services" : "members"
  return allTabs.find((key) => query.has(key)) || panelTab
}
