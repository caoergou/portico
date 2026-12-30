// Preserve the original non-secret preference keys across upgrades.
export const THEME_KEY = "tollarch-theme"
export const LOCALE_KEY = "tollarch-lang"
export const TIME_ZONE_KEY = "tollarch-time-zone"
export const PERSONAL_NAV_KEY = "tollarch-personal-nav"

export function readPref(key: string): string {
  try {
    return localStorage.getItem(key) ?? ""
  } catch {
    return ""
  }
}

export function writePref(key: string, value: string) {
  try {
    if (value) localStorage.setItem(key, value)
    else localStorage.removeItem(key)
  } catch {
    // Storage can be unavailable (private mode); the choice then lasts for this page only.
  }
}
