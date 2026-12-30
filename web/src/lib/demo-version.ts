export const demoVersion = typeof document === "undefined" ? undefined :
  (document.getElementsByName?.("tollarch-public-demo")[0] as HTMLMetaElement | undefined)?.content
