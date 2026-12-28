export const demoVersion = typeof document === "undefined" ? undefined :
  (document.getElementsByName?.("portico-public-demo")[0] as HTMLMetaElement | undefined)?.content
