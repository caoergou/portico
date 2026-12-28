import { act, createElement } from "react"
import { createRoot } from "react-dom/client"
import { expect, it, onTestFinished, vi } from "vitest"

import { PortalReads } from "./portal-reads"
import { SessionContext, useLastGood } from "./portal"

it("keeps the last answer only while the same sign-in reads again", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  vi.stubGlobal("document", new EventTarget())
  vi.stubGlobal("window", { document, HTMLIFrameElement: class {} })
  const root = createRoot(Object.assign(new EventTarget(), { nodeType: 1, tagName: "DIV", ownerDocument: document }) as HTMLElement)
  onTestFinished(async () => {
    await act(async () => root.unmount())
    vi.unstubAllGlobals()
  })
  const signIn = () => new PortalReads(async () => ({ value: null, id: "" }), null)
  const [first, second] = [signIn(), signIn()]
  let shown: string | undefined
  function Probe({ data, error }: { data?: string; error: Error | null }) {
    shown = useLastGood({ data, error })
    return null
  }
  const show = async (session: PortalReads, data?: string, error: Error | null = null) => {
    await act(async () => root.render(createElement(SessionContext.Provider, { value: session }, createElement(Probe, { data, error }))))
    return shown
  }
  expect(await show(first, "a")).toBe("a")
  expect(await show(first)).toBe("a")
  expect(await show(first, undefined, new Error("failed"))).toBeUndefined()
  expect(await show(first)).toBeUndefined()
  expect(await show(first, "b")).toBe("b")
  expect(await show(second)).toBeUndefined()
})
