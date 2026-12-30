import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"

afterEach(() => {
  vi.unstubAllEnvs()
  vi.unstubAllGlobals()
  vi.doUnmock("./zh-CN")
  vi.resetModules()
})

it("exposes the original dictionaries synchronously to server renders and parity checks", async () => {
  const { LOCALES } = await import("./index")
  expect(LOCALES.en).toBe((await import("./en")).en)
  expect(LOCALES["zh-CN"]).toBe((await import("./zh-CN")).zhCN)
})

async function browser() {
  vi.stubEnv("SSR", false)
  const storage = { getItem: () => "en", setItem: vi.fn() }
  vi.stubGlobal("localStorage", storage)
  const { LOCALES, I18nProvider, useI18n, translate } = await import("./index")
  let select!: ReturnType<typeof useI18n>["setLocale"]
  function Heading() {
    const { setLocale, t } = useI18n()
    select = setLocale
    return t("setup.title")
  }
  function page(preference: string) {
    storage.getItem = () => preference
    return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Heading) }))
  }
  const english = page("en")
  return { page, english, storage, select, LOCALES, translate }
}

it("shows the language name without loading its dictionary or flashing English on a Chinese start", async () => {
  const load = vi.fn(() => vi.importActual("./zh-CN"))
  vi.doMock("./zh-CN", load)
  const { page, english, storage, select, LOCALES, translate } = await browser()
  expect(english).toBe(LOCALES.en["setup.title"])
  expect(LOCALES["zh-CN"]["shell.language_name"]).toBe("中文")
  expect(load).not.toHaveBeenCalled()
  expect(page("zh-CN")).not.toContain(english)
  await select("zh-CN")
  expect(load).toHaveBeenCalledOnce()
  expect(storage.setItem).toHaveBeenCalledWith("tollarch-lang", "zh-CN")
  expect(translate("zh-CN", "shell.request_id", 42)).toBe("请求 ID 42")
  expect(page("zh-CN")).toBe(LOCALES["zh-CN"]["setup.title"])
})

it("ignores a delayed selection after a newer preference", async () => {
  const { storage, select } = await browser()
  const pending = select("zh-CN")
  await select("en")
  await pending
  expect(storage.setItem).toHaveBeenCalledExactlyOnceWith("tollarch-lang", "en")
})

it("keeps the existing preference if a browser import fails", async () => {
  vi.doMock("./zh-CN", () => { throw new Error("offline") })
  const { storage, select } = await browser()
  await select("zh-CN")
  expect(storage.setItem).not.toHaveBeenCalled()
})
