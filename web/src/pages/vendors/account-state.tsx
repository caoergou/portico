import type { ProviderHealth } from "../status/health"
import { ProviderDot } from "../status/verdict"
import type { Account, Directory } from "./contract"

type Owner = Pick<Account, "id" | "deployments">

/** The gateway's verdict on an account. Right after a change the directory is
 * older than the account: one whose models are all off is disabled, and one that
 * was just turned on has no verdict yet. */
export function accountHealth({ id, deployments }: Owner, directory: Directory): ProviderHealth | undefined {
  const health = directory.health_verdict?.providers.find((p) => p.connection === id)
  const off = deployments.length > 0 && deployments.every((d) => !d.enabled)
  if (health && off) return { ...health, state: "disabled", cooldown_until: undefined }
  return health?.state === "disabled" && !off ? undefined : health
}

export function AccountDot({ account, directory }: { account: Owner; directory: Directory }) {
  return <ProviderDot health={accountHealth(account, directory)} />
}
