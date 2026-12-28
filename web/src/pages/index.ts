import * as React from "react"

import type { PageId } from "@/lib/routes"

// admin: the server's verdict that this session may administer.
export type PageProps = { hash: string; title: string; admin?: boolean }

const OverviewPage = React.lazy(() => import("./overview"))

export const PAGE_COMPONENTS: Record<PageId, React.ComponentType<PageProps>> = {
  connect: React.lazy(() => import("./connect")),
  "member-tools": React.lazy(() => import("./keys")),
  "member-connect": React.lazy(() => import("./tools")),
  cli: React.lazy(() => import("./cli")),
  usage: React.lazy(() => import("./usage")),
  "member-api": React.lazy(() => import("./reference")),
  account: React.lazy(() => import("./account")),
  home: OverviewPage,
  inbox: React.lazy(() => import("./inbox")),
  vendors: React.lazy(() => import("./vendors")),
  models: React.lazy(() => import("./models")),
  people: React.lazy(() => import("./people")),
  status: React.lazy(() => import("./status")),
  traces: React.lazy(() => import("./traces")),
  plugins: React.lazy(() => import("./plugins")),
  settings: React.lazy(() => import("./settings")),
  changes: React.lazy(() => import("./changes")),
}
