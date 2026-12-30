import { usePortal } from "./portal"
import { CLI_MANIFEST } from "./portal-reads"

// One downloadable build of the tollarch CLI, as the gateway lists it.
export type Build = { os: string; arch: string; filename: string; url: string }

// Accept only what the gateway's download list is allowed to contain.
export function validBuilds(data: { available: unknown; targets: unknown }) {
  return typeof data?.available === "boolean" && Array.isArray(data.targets) && data.targets.every((b: Build) =>
    /^[a-z0-9]+$/.test(b?.os) && /^[a-z0-9]+$/.test(b?.arch) && /^[A-Za-z0-9._-]+$/.test(b?.filename) &&
    b.url === `/connect/bin/${b.os}/${b.arch}`)
}

export type Manifest = { available: boolean; targets: Build[]; version?: string }
export type ManifestQuery = ReturnType<typeof usePortal<Manifest>>
export const validManifest = (data: Manifest) => validBuilds(data) &&
  (data.version === undefined || /^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/.test(data.version))

export function useCliManifest(enabled = true) {
  return usePortal<Manifest>(enabled ? CLI_MANIFEST : null, 0, validManifest)
}

export function cliAvailable(data?: Manifest) {
  return data?.available === true && data.targets.length > 0
}
