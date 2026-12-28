import * as React from "react"

import { readPref, writePref, THEME_KEY } from "@/lib/prefs"

type Mode = "light" | "dark" | ""
type Theme = { effective: "light" | "dark"; toggle: () => void }

const ThemeContext = React.createContext<Theme | null>(null)
const query = "(prefers-color-scheme: dark)"

function storedMode(): Mode {
  const v = readPref(THEME_KEY)
  return v === "light" || v === "dark" ? v : ""
}

// Follows the system until the viewer picks a theme.
export function ThemeProvider({ children }: { children: React.ReactNode }) {
  const [mode, setMode] = React.useState<Mode>(storedMode)
  const [systemDark, setSystemDark] = React.useState(() => window.matchMedia(query).matches)
  React.useEffect(() => {
    const mql = window.matchMedia(query)
    const onChange = () => setSystemDark(mql.matches)
    const onStorage = (e: StorageEvent) => {
      if (e.key === THEME_KEY) setMode(storedMode())
    }
    mql.addEventListener("change", onChange)
    window.addEventListener("storage", onStorage)
    return () => {
      mql.removeEventListener("change", onChange)
      window.removeEventListener("storage", onStorage)
    }
  }, [])
  const effective = mode || (systemDark ? "dark" : "light")
  React.useEffect(() => {
    document.documentElement.classList.toggle("dark", effective === "dark")
    document.documentElement.style.colorScheme = effective
  }, [effective])
  const value = React.useMemo<Theme>(
    () => ({
      effective,
      toggle: () => {
        const next = effective === "dark" ? "light" : "dark"
        writePref(THEME_KEY, next)
        setMode(next)
      },
    }),
    [effective],
  )
  return <ThemeContext.Provider value={value}>{children}</ThemeContext.Provider>
}

export function useTheme(): Theme {
  const value = React.useContext(ThemeContext)
  if (!value) throw new Error("useTheme outside ThemeProvider")
  return value
}
