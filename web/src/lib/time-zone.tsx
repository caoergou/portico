import * as React from "react"

import { useI18n } from "@/i18n"
import { readPref, writePref, TIME_ZONE_KEY } from "@/lib/prefs"
import { age, axisTime, browserZone, clockTime, dayHeading, dayName, dayOf, fullTime, listTime, minuteTime, relativeTime, rowTime, showsClock, UTC, zoneName, zoneNames, type Instant } from "@/lib/time"

type Zones = { zone: string; local: string; utc: boolean; toggle: () => void }

const ZoneContext = React.createContext<Zones | null>(null)
const storedUTC = () => readPref(TIME_ZONE_KEY) === "utc"

// The browser's zone until the reader picks UTC. `local` replaces it in tests.
export function TimeZoneProvider({ local: given, children }: { local?: string; children: React.ReactNode }) {
  const [detected] = React.useState(browserZone)
  const local = given ?? detected
  const [chosen, setUTC] = React.useState(storedUTC)
  React.useEffect(() => {
    const onStorage = (e: StorageEvent) => {
      if (e.key === TIME_ZONE_KEY) setUTC(storedUTC())
    }
    window.addEventListener("storage", onStorage)
    return () => window.removeEventListener("storage", onStorage)
  }, [])
  const value = React.useMemo<Zones>(() => ({
    zone: chosen ? UTC : local,
    local,
    // A browser in UTC has only this clock.
    utc: chosen || local === UTC,
    toggle: () => {
      writePref(TIME_ZONE_KEY, chosen ? "" : "utc")
      setUTC(!chosen)
    },
  }), [chosen, local])
  return <ZoneContext.Provider value={value}>{children}</ZoneContext.Provider>
}

/** The selected zone and every format in it. */
export function useTime() {
  const { locale, t } = useI18n()
  const provided = React.useContext(ZoneContext)
  // A part of a page drawn on its own, as tests do, has no switch.
  const [detected] = React.useState<Zones>(() => ({ zone: browserZone(), local: browserZone(), utc: browserZone() === UTC, toggle: () => {} }))
  const zones = provided ?? detected
  return React.useMemo(() => {
    const { zone } = zones
    return {
      ...zones,
      today: (now: Instant = Date.now()) => dayOf(now, zone),
      day: (at: Instant) => dayOf(at, zone),
      row: (at: Instant) => rowTime(at, zone),
      list: (at: Instant) => listTime(at, zone),
      full: (at: Instant) => fullTime(at, zone),
      minute: (at: Instant) => minuteTime(at, zone),
      clock: (at: Instant) => clockTime(at, zone),
      axis: (at: Instant) => axisTime(at, zone, locale),
      heading: (at: Instant, now: number) => dayHeading(dayOf(at, zone), dayOf(now, zone), locale, t),
      date: (at: Instant, now: Instant = Date.now()) => dayOf(at, zone) && dayName(dayOf(at, zone), dayOf(now, zone), locale),
      relative: (at: Instant, now: number) => relativeTime(at, now, zone, locale, t),
      showsClock: (at: Instant, now: number) => showsClock(at, now, zone),
      age: (at: Instant, now: number) => age(at, now, t),
      zoneName: (at: Instant = Date.now()) => zoneName(at, zone),
      localName: (at: Instant = Date.now()) => zoneName(at, zones.local),
      zoneNames: (at: readonly Instant[]) => zoneNames(at, zone),
    }
  }, [zones, locale, t])
}

/** Calls `follow` with the zone before, once the reader has switched to another.
 * While `ready` is false it waits, so that a hidden filter changes when it is shown again. */
export function useZoneChange(follow: (before: string) => void, ready = true) {
  const { zone } = useTime()
  const last = React.useRef(zone)
  const run = React.useEffectEvent(follow)
  React.useEffect(() => {
    if (!ready || last.current === zone) return
    const before = last.current
    last.current = zone
    run(before)
  }, [zone, ready])
}
