// The state of the providers, as the gateway judges it.
export const en = {
  "health.failures": "{0} of {1} requests failed in the last 24 hours ({2})",
  "health.model_failures": "{3}: {0} of {1} requests failed in the last 24 hours ({2})",
  "health.all_failures": "{0} of {1} requests to all providers failed in the last 24 hours ({2})",
  "health.few": "Too few requests to assess provider health · Model requests used for this check in the last 24 hours ({0})",
  "health.unknown": "The request records cannot be read, so the state of the providers is not known",
  "health.top_cause": "Top cause: {0}",
  "health.now": "Providers work now · {0} of the requests in this period failed",
  "health.view_failed": "View failed requests",
}

export const zhCN = {
  "health.failures": "最近 24 小时 {1} 次请求中有 {0} 次失败（{2}）",
  "health.model_failures": "{3}：最近 24 小时 {1} 次请求中有 {0} 次失败（{2}）",
  "health.all_failures": "最近 24 小时发给所有供应商的 {1} 次请求中有 {0} 次失败（{2}）",
  "health.few": "近 24 小时有 {0} 次模型请求计入供应商状态评估，样本不足",
  "health.unknown": "读不到请求记录，供应商状态未知",
  "health.top_cause": "主要原因：{0}",
  "health.now": "供应商现在正常 · 所选时间内 {0} 的请求失败",
  "health.view_failed": "查看失败的请求",
}
