package gateway

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/quota"
)

// BudgetDetail carries the amounts in the budget's own currency.
type BudgetDetail = quota.BudgetDetail

// ErrUnpricedModel is returned when a price is required to admit a model call.
var ErrUnpricedModel = quota.ErrUnpriced

type errorCopy struct{ message, next string }
type errorTranslations map[string]errorCopy

// safeRequestHint selects a fixed message; it cannot carry a request value.
type safeRequestHint uint8

const (
	hintRequestReason safeRequestHint = iota + 1
	hintUnknownCapability
	hintAlreadyGranted
	hintSelfOffboard
	hintConnectFields
	hintPublicURL
	hintConnectStorage
	hintInvalidTo
	hintInvalidFrom
	hintTimeOrder
	hintHistoryRange
	hintStatsWindow
	hintRenewConnectCode
	hintMetricsAccess
	hintAvailableModel
	hintReportUnreadable
	hintReportInvalid
)

var requestHints = map[safeRequestHint]map[string]string{
	hintAvailableModel:    {"en": "Choose an available model in Models & limits.", "zh-CN": "请在「模型与额度」选择可用模型。"},
	hintRequestReason:     {"en": "Say what you need it for.", "zh-CN": "请填写申请用途。"},
	hintUnknownCapability: {"en": "Choose a capability you can request. Open Models & limits for models, or Personal keys for tools and skills.", "zh-CN": "请选择可申请的能力。模型请查看「模型与额度」，工具和技能请查看「个人密钥」。"},
	hintAlreadyGranted:    {"en": "You already have access to this capability.", "zh-CN": "你已有此项权限。"},
	hintSelfOffboard:      {"en": "Ask another administrator to disable your account.", "zh-CN": "请让另一位管理员停用你的账号。"},
	hintConnectFields:     {"en": "Provide a hostname, client, and connect code.", "zh-CN": "请填写主机名、客户端和接入码。"},
	hintPublicURL:         {"en": "Configure a valid Tollarch public URL.", "zh-CN": "请配置有效的 Tollarch 对外地址。"},
	hintConnectStorage:    {"en": "Configure persistent storage to enable command-line sign-in.", "zh-CN": "请配置持久化存储以启用命令行登录。"},
	hintInvalidTo:         {"en": "Enter a valid end time in RFC 3339 format.", "zh-CN": "请按 RFC 3339 格式填写结束时间。"},
	hintInvalidFrom:       {"en": "Enter a valid start time in RFC 3339 format.", "zh-CN": "请按 RFC 3339 格式填写开始时间。"},
	hintTimeOrder:         {"en": "Choose a start time before the end time.", "zh-CN": "请选择早于结束时间的开始时间。"},
	hintHistoryRange:      {"en": "Choose a time range of at most 90 days.", "zh-CN": "请选择不超过 90 天的时间范围。"},
	hintStatsWindow:       {"en": "Omit from and to, and choose a window of at most 24 hours that is a positive multiple of the whole-minute bucket.", "zh-CN": "请省略 from 和 to，选择不超过 24 小时的时间窗口；窗口须为分桶时长的正整数倍，分桶按整分钟设置。"},
	hintMetricsAccess:     {"en": "Configure a metrics token or connect from the server itself.", "zh-CN": "请配置指标访问令牌，或从服务器本机访问。"},
	hintRenewConnectCode:  {"en": "This connect code is invalid, expired or already used. Install the current tollarch from the Command line page, then run tollarch login.", "zh-CN": "接入码无效、已过期或已使用。请在「命令行工具」页安装新版 tollarch，再运行 tollarch login。"},
	hintReportUnreadable:  {"en": "The usage report file could not be read. Check that reports/<source>.usage.json exists, is readable by Tollarch, and is at most 32 KB.", "zh-CN": "无法读取用量报告文件。请确认 reports/<source>.usage.json 存在、Tollarch 有读取权限且不超过 32 KB。"},
	hintReportInvalid:     {"en": "The usage report file is not valid for this plugin. Check that it contains valid usage report JSON matching this plugin.", "zh-CN": "用量报告文件内容不符合此插件要求。请确认其中包含适用于此插件的有效用量报告 JSON。"},
}

func (h safeRequestHint) Error() string { return requestHints[h][serverFallbackLocale] }
func (h safeRequestHint) Unwrap() error {
	if h == hintRenewConnectCode || h == hintMetricsAccess {
		return access.ErrUnauthenticated
	}
	return errBadRequest
}

type hintText string

type badRequestError struct {
	hint  hintText
	param string // the refused input by its API name, when a page explains it
	cause error
}

func (e badRequestError) Error() string        { return string(e.hint) }
func (e badRequestError) Is(target error) bool { return target == errBadRequest }
func (e badRequestError) Unwrap() error        { return e.cause }

func badRequestHint(h hintText) error { return badRequestError{hint: h} }

func badRequestCause(h hintText, cause error) error {
	slog.Debug("invalid request", "hint", string(h), "cause_type", fmt.Sprintf("%T", cause))
	return badRequestError{hint: h, cause: cause}
}

var consoleInvalidRequest = errorTranslations{
	"en":    {"The request contains invalid data.", "Review the form and try again."},
	"zh-CN": {"请求数据有误。", "请检查表单后再试。"},
}

// guardrailPolicyUnread belongs to guardrail_policy_unavailable while the policy
// only could not be read. Nobody has to replace it then.
var guardrailPolicyUnread = errorTranslations{
	"en":    {"Tollarch could not read the guardrail policy for this attempt.", "Try again shortly. If the problem continues, share the request ID with your administrator."},
	"zh-CN": {"Tollarch 暂时读不到护栏策略，已停止本次尝试。", "请稍后重试。如果问题持续，请把请求 ID 发给管理员。"},
}

var guardrailPolicyAfterAttempt = errorTranslations{
	"en":    {"Tollarch could not read the guardrail policy. An earlier provider may have received the request.", "Check the request ID with your administrator before sending it again."},
	"zh-CN": {"Tollarch 暂时读不到护栏策略。之前的供应商可能已收到请求。", "请先把请求 ID 交给管理员核实，避免重复发送。"},
}

var errorCatalog = map[string]errorTranslations{
	demoVisitorLimit: {
		"en":    {"You have used your daily traffic allowance for this demo.", "Visit again at 00:00 UTC."},
		"zh-CN": {"你今天的演示流量已用完。", "请在 00:00 UTC 后再来。"},
	},
	demoDayLimit: {
		"en":    {"The demo has used its daily traffic allowance.", "Visit again at 00:00 UTC."},
		"zh-CN": {"演示站今天的流量已用完。", "请在 00:00 UTC 后再来。"},
	},
	demoUnavailable: {
		"en":    {"This action is unavailable in the shared demo. Alice and Bob must keep their roles. Only simulated providers are reachable.", "Use the local demo for other actions."},
		"zh-CN": {"共享演示不支持此操作。Alice 和 Bob 须保留原有身份。演示只能访问模拟供应商。", "请在本地演示中尝试其他操作。"},
	},
	demoFull: {
		"en":    {"The shared demo has no room for more changes of this kind.", "It resets regularly. Try again later or use the local demo."},
		"zh-CN": {"共享演示的名额已用完，暂时无法继续添加或修改。", "数据定期重置，请稍后再试，或使用本地演示。"},
	},
	secretDetected: {
		"en":    {"Tollarch blocked this attempt because the request appears to contain a credential.", "Remove the credential from the request and try again."},
		"zh-CN": {"请求中可能含有密钥，Tollarch 已阻止本次尝试。", "请移除密钥后重试。"},
	},
	"unauthenticated": {
		"en":    {"You are not signed in, or your key or account is no longer valid.", "Sign in again or create a personal key in Personal keys. If your account is disabled, contact your administrator."},
		"zh-CN": {"你尚未登录，或密钥无效、已撤销，也可能是账号已停用。", "请重新登录，或在「个人密钥」创建个人密钥。如果账号已停用，请联系管理员。"},
	},
	"origin_mismatch": {
		"en":    {"This address does not match Tollarch's public URL.", "Open the configured address or ask your administrator to correct it."},
		"zh-CN": {"当前地址与 Tollarch 的对外地址不一致。", "请打开配置的地址，或联系管理员更正对外地址。"},
	},
	"not_entitled": {
		"en":    {"Your account does not have access to this resource.", "Open Models & limits to request model access. For other permissions, contact your administrator."},
		"zh-CN": {"你的账号没有使用此资源的权限。", "请在「模型与额度」申请模型权限。其他权限请联系管理员。"},
	},
	"conflict": {
		"en":    {"These settings changed after you loaded them.", "Reload the settings and reapply your change."},
		"zh-CN": {"这些设置已更新。", "请重新加载设置，再应用你的修改。"},
	},
	"not_found": {
		"en":    {"The requested settings target could not be found.", "Refresh the list and try again."},
		"zh-CN": {"找不到要设置的对象。", "请刷新列表后重试。"},
	},
	"reservation_released": {
		"en":    {"An administrator released the spending hold for this request.", "Send a new request."},
		"zh-CN": {"管理员已释放这次请求的额度预留。", "请重新发送请求。"},
	},
	"budget_exhausted": {
		"en":    {"You have reached a spending budget.", "Wait for the budget to reset or ask your administrator to adjust it."},
		"zh-CN": {"你的花费已达预算上限。", "请等预算重置，或联系管理员调整上限。"},
	},
	"quota_exhausted": {
		"en":    {"You have reached your daily usage limit.", "Try again after the daily limit resets."},
		"zh-CN": {"你已达到每日用量上限。", "请等每日用量上限重置后再试。"},
	},
	"invalid_request": {
		"en":    {"The request contains invalid data or an unavailable model name.", "Check the request format and choose a model listed in Models & limits."},
		"zh-CN": {"请求数据有误，或填写了不可用的模型名称。", "请检查请求格式，并从「模型与额度」选择可用模型。"},
	},
	"request_too_large": {
		"en":    {"The request is too large.", "Shorten the input or remove attachments and try again."},
		"zh-CN": {"请求过大。", "请缩短输入或移除附件后再试。"},
	},
	"unsupported_content_encoding": {
		"en":    {"This request uses a Content-Encoding that Tollarch does not support.", "Send the body uncompressed or compressed with gzip."},
		"zh-CN": {"此请求使用了 Tollarch 不支持的 Content-Encoding 编码。", "请改为不压缩发送，或改用 gzip 压缩后再试。"},
	},
	"upload_incomplete": {
		"en":    {"The request did not arrive completely.", "Check the network between your client and Tollarch, or send a shorter request, and try again."},
		"zh-CN": {"请求没有完整传到。", "请检查客户端到 Tollarch 的网络，或缩短请求后重试。"},
	},
	"ledger_unavailable": {
		"en":    {"Tollarch could not check your access or usage at the moment.", "Try again shortly. If the problem continues, share the request ID with your administrator."},
		"zh-CN": {"Tollarch 暂时无法核实你的权限或用量。", "请稍后重试。如果问题持续，请把请求 ID 发给管理员。"},
	},
	"session_not_ended": {
		"en":    {"This browser is signed out, but Tollarch could not end the session on its side.", "If somebody else may have a copy of the session, sign in again, open Account and choose Sign out everywhere else."},
		"zh-CN": {"这个浏览器已经退出登录，但 Tollarch 没能在服务端结束这个会话。", "如果担心会话被别人拿到，请重新登录，在「账号」页面选择「退出其他登录」。"},
	},
	"guardrail_policy_unavailable": {
		"en":    {"Tollarch could not load the saved guardrail policy for this attempt.", "Ask your administrator to repair or replace the guardrail policy in Settings -> Guardrails."},
		"zh-CN": {"无法加载已保存的护栏策略，已停止本次尝试。", "请让管理员在「设置 › 安全护栏」修复或替换护栏策略。"},
	},
	"guardrail_policy_unusable": {
		"en":    {"The saved guardrail policy is damaged or invalid and cannot be displayed.", "Replace it with a valid policy in Settings -> Guardrails."},
		"zh-CN": {"已保存的护栏策略已损坏或无效，无法显示。", "请在「设置 › 安全护栏」替换为有效策略。"},
	},
	"no_vendor": {
		"en":    {"No service is available for this request.", "Choose another option or ask your administrator to check availability."},
		"zh-CN": {"目前没有可处理此请求的服务。", "请选择其他可用选项，或请管理员检查服务状态。"},
	},
	pauseCode: {
		"en":    {"This task is paused. No request was sent to the provider.", "Go to My usage → Task sessions to resume the task, or wait for the pause to expire."},
		"zh-CN": {"任务已暂停，本次请求未发送给供应商。", "请在「我的用量 › 任务会话」恢复任务，或等暂停到期。"},
	},
	"rate_limited": {
		"en":    {"All eligible services are temporarily paused.", "Wait until the estimated recovery time before trying again."},
		"zh-CN": {"可处理此请求的服务都已暂停。", "请等到预计恢复时间后再试。"},
	},
	"principal_rate_limited": {
		"en":    {"Too many requests are running at the same time.", "Wait for active requests to finish and try again."},
		"zh-CN": {"当前同时运行的请求过多。", "请等待正在运行的请求完成后再试。"},
	},
	"batch_throttled": {
		"en":    {"Remaining model capacity is reserved for interactive sessions.", "Wait until capacity resets before retrying this batch request."},
		"zh-CN": {"当前剩余模型容量已预留给交互式会话。", "请等待容量重置后再重试此批量请求。"},
	},
	"zdr_policy_blocked": {
		"en":    {"No zero-data-retention service is available for this request.", "Choose another model or ask your administrator to check compliance settings."},
		"zh-CN": {"目前没有符合零数据留存要求的服务可处理此请求。", "请选择其他模型，或请管理员检查合规设置。"},
	},
	"missing_exchange_rate": {
		"en":    {"A required exchange rate is missing.", "Ask your administrator to add the rate in Settings."},
		"zh-CN": {"缺少额度计算所需的汇率。", "请联系管理员在设置中添加该汇率。"},
	},
	"request_cost_unbounded": {
		"en":    {"Tollarch could not estimate the maximum cost under your spending limit. The blocked attempt was not sent to the provider.", "Set a valid output token limit for your API. If the input cannot be estimated, try a text-only request without provider-run tools."},
		"zh-CN": {"Tollarch 无法估算本次调用的最高费用来核对额度，已拦截此次尝试，未发送给供应商。", "请按所用 API 设置有效的输出 Token 上限。若输入仍无法估算，请改用纯文本，并移除由供应商运行的工具。"},
	},
	"unpriced_model": {
		"en":    {"This model has no price configured.", "Ask your administrator to set a price or choose another model."},
		"zh-CN": {"此模型尚未设置价格。", "请联系管理员设置价格，或选择其他模型。"},
	},
	"setup_required": {
		"en":    {"Tollarch setup is incomplete.", "Ask your administrator to complete setup at /setup."},
		"zh-CN": {"Tollarch 尚未完成初始化。", "请联系管理员在 /setup 完成设置。"},
	},
	"upstream_credential_rejected": {
		"en":    {"The model provider could not sign in with the configured account.", "Ask your administrator to update the provider account."},
		"zh-CN": {"模型供应商未能验证已配置的账号。", "请联系管理员更新供应商账号。"},
	},
	"upstream_forbidden": {
		"en":    {"The configured provider account cannot use this model.", "Ask your administrator to check the provider account's access."},
		"zh-CN": {"已配置的供应商账号无权使用此模型。", "请联系管理员检查供应商账号的权限。"},
	},
	"upstream_model_unavailable": {
		"en":    {"The provider does not offer this model at the configured endpoint.", "Choose another model or ask your administrator to check the model configuration."},
		"zh-CN": {"供应商未在已配置的地址提供此模型。", "请选择其他模型，或请管理员检查模型配置。"},
	},
	"unsupported_request_format": {
		"en":    {"Tollarch cannot translate this request to a format the model accepts.", "Choose another model, or remove what this model cannot take, such as tool settings. The API reference shows the API formats each model accepts."},
		"zh-CN": {"Tollarch 无法将此请求转换成模型接受的格式。", "请换一个模型，或去掉此模型不支持的内容，例如工具设置。「API 参考」列出每个模型支持的接口格式。"},
	},
	"invalid_session_pin": {
		"en":    {"This session pin cannot be used for this request.", "Send the X-Tollarch-Session-Pin value from a recent reply of this model with no provider filter that excludes it, or send the request without a pin."},
		"zh-CN": {"此会话固定令牌不能用于本次请求。", "请回传本模型近期回复中的 X-Tollarch-Session-Pin 值，且不要用供应商筛选排除它；也可以不带固定令牌重新发送。"},
	},
	"provider_conflict": {
		"en":    {"The provider in the model name conflicts with the routing policy.", "Use matching provider filters or remove the conflicting filter."},
		"zh-CN": {"模型名称指定的供应商与供应商路由策略冲突。", "请使用一致的供应商筛选条件，或移除冲突的筛选条件。"},
	},
	"session_pin_required": {
		"en":    {"This conversation contains model history that only the service which produced it can read.", "Send the X-Tollarch-Session-Pin value from that reply with this request, or start a new conversation."},
		"zh-CN": {"此会话包含只有原服务才能读取的模型历史。", "请在本次请求中带上那次回复的 X-Tollarch-Session-Pin 值，或开始新的会话。"},
	},
	"unsupported_model_input": {
		"en":    {"This model does not accept part of the request input.", "Open Models & limits to check which input formats this model supports."},
		"zh-CN": {"此模型不接受请求中的部分输入。", "请在「模型与额度」查看此模型支持的输入格式。"},
	},
	"image_input_disabled": {
		"en":    {"For this model, image input is disabled.", "Remove the image or choose a model that accepts images."},
		"zh-CN": {"此模型未开启图片输入。", "请移除图片，或选择支持图片输入的模型。"},
	},
	"video_input_disabled": {
		"en":    {"For this model, video input is turned off.", "Remove the clip or choose a model that accepts video in Models & limits."},
		"zh-CN": {"此模型未开启视频输入。", "请移除视频，或在「模型与额度」选择接受视频的模型。"},
	},
	"video_link_unsupported": {
		"en":    {"The address of the video is not a public web link, or it names an uploaded file.", "Use an http or https address that is open to everyone and holds no user name, or put the clip into the request as base64 data, up to 8 MiB. Members share the account at the provider, so Tollarch passes on no file IDs."},
		"zh-CN": {"视频地址不是公网链接，或者指向已上传的文件。", "请使用公网可以打开、不含用户名的 http 或 https 地址，或把视频以 base64 数据放进请求，最大 8 MiB。供应商账号由成员共用，因此 Tollarch 不转发文件 ID。"},
	},
	"video_type_unsupported": {
		"en":    {"The clip is not base64 data with a video type.", "Name the type of the file and send it as base64, for example data:video/mp4;base64, and then the data."},
		"zh-CN": {"视频不是带有视频类型的 base64 数据。", "请写明文件类型并以 base64 发送，例如 data:video/mp4;base64, 后接数据。"},
	},
	"video_too_large": {
		"en":    {"The clip is larger than 8 MiB.", "Shorten it, or lower its resolution or frame rate, and try again."},
		"zh-CN": {"视频超过 8 MiB。", "请剪短视频，或降低分辨率、帧率后再试。"},
	},
	"invalid_decision_output": {
		"en":    {"The model did not answer in the required form.", "Simplify the question or its options, or choose another model."},
		"zh-CN": {"模型没有按要求的格式回复。", "请简化问题或选项，或选择其他模型。"},
	},
	"upstream_error": {
		"en":    {"The model provider could not complete the request.", "Share the request ID with your administrator to check what happened."},
		"zh-CN": {"模型供应商未能完成此请求。", "请把请求 ID 发给管理员查询原因。"},
	},
}

var missingExchangeRateMessages = map[string]string{
	"en":    "The exchange rate for %s is missing.",
	"zh-CN": "缺少 %s 的汇率。",
}

var rateLimitedRecoveryMessages = map[string]string{
	"en":    " Estimated recovery: %s.",
	"zh-CN": "预计恢复时间为 %s。",
}

var unsupportedTranslationFormats = map[string]string{
	"en":    "Tollarch cannot translate a request that uses %s.",
	"zh-CN": "Tollarch 无法转换包含%s的请求。",
}

var unknownModelMessages = map[string]string{
	"en":    `There is no model "%s".`,
	"zh-CN": `没有名为「%s」的模型。`,
}

var unknownModelSuggestions = map[string]string{
	"en":    ` Did you mean "%s"?`,
	"zh-CN": `你是不是想用「%s」？`,
}

var errorMessageSeparators = map[string]string{"en": " ", "zh-CN": ""}

// writeContextTooLongError answers an unaccepted context_too_long rejection in
// the caller's own API wire format with Tollarch's own gateway message and
// gateway request_id so coding clients compact history and continue (#286).
func writeContextTooLongError(w http.ResponseWriter, api modelAPI, requestID string) {
	if requestID == "" {
		requestID = w.Header().Get("X-Tollarch-Request-Id")
	}
	if requestID == "" {
		requestID = newID()
	}
	w.Header().Set("X-Tollarch-Request-Id", requestID)
	w.Header().Del("X-Request-Id")
	setRetryAdvice(w.Header(), retryUseless)
	switch api {
	case messagesAPI:
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"type":       "error",
			"request_id": requestID,
			"error": map[string]string{
				"type":    "invalid_request_error",
				"message": "prompt is too long: request exceeds the model context window (request_id: " + requestID + ")",
			},
		})
	case geminiAPI:
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{
				"code":    http.StatusBadRequest,
				"message": "Request exceeds the model context window. Reduce the prompt or conversation history and try again. (request_id: " + requestID + ")",
				"status":  "INVALID_ARGUMENT",
			},
		})
	case responsesAPI:
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{
				"message": "Your input exceeds the context window of this model. Please adjust your input and try again. (request_id: " + requestID + ")",
				"type":    "invalid_request_error",
				"param":   "input",
				"code":    "context_length_exceeded",
			},
		})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{
				"message": "This model's maximum context length was exceeded. Reduce the prompt or message history and try again. (request_id: " + requestID + ")",
				"type":    "invalid_request_error",
				"param":   "messages",
				"code":    "context_length_exceeded",
			},
		})
	}
}

func anthropicErrorPath(path string) bool {
	return path == "/v1/messages" || path == "/v1/messages/count_tokens" || path == "/portal/api/try/messages"
}

func anthropicErrorType(status int) string {
	switch status {
	case 400:
		return "invalid_request_error"
	case 401:
		return "authentication_error"
	case 402:
		return "billing_error"
	case 403:
		return "permission_error"
	case 404:
		return "not_found_error"
	case 429:
		return "rate_limit_error"
	default:
		return "api_error"
	}
}

// An originMismatch carries only the canonical, configured public origin.
type originMismatch string

func (originMismatch) Error() string { return "console origin mismatch" }

type catalogErrorBody struct {
	Type         string `json:"type"`
	Message      string `json:"message"`
	Param        *any   `json:"param,omitempty"`
	Code         string `json:"code"`
	RequestID    string `json:"request_id"`
	NextStep     string `json:"next_step"`
	LimitSource  string `json:"limit_source,omitempty"`
	ResetsAt     string `json:"resets_at,omitempty"`
	Reason       string `json:"reason,omitempty"`
	RuleCategory string `json:"rule_category,omitempty"`

	ExpectedOrigin string         `json:"expected_origin,omitempty"`
	BudgetRefusal  *budgetRefusal `json:"budget_refusal,omitempty"`
}

// actionableErrorBody also serves inline trials, which use their own ok envelope.
func actionableErrorBody(w http.ResponseWriter, code, typ string, err error) (catalogErrorBody, any) {
	id := w.Header().Get("X-Tollarch-Request-Id")
	if id == "" {
		id = newID()
		w.Header().Set("X-Tollarch-Request-Id", id)
	}
	lang, modelAPI := "en", false
	if sw, ok := w.(*statusWriter); ok {
		lang, modelAPI = sw.errorLang, sw.modelAPI
	}
	w.Header().Add("Vary", "Accept-Language")
	now := time.Now()
	wait := limitEnds(code, err, now)
	_, decided := w.Header()[retryHeader] // by an attempt before this refusal
	setRetryAdvice(w.Header(), adviseRefusal(code, err, wait))
	if wait > 0 && !decided {
		w.Header().Set("Retry-After", retryAfterSeconds(wait))
	}
	texts := errorCatalog[code]
	switch {
	case errors.Is(err, errDemoGemini):
		texts = errorTranslations{
			"en":    {"The shared demo does not support the Gemini API (/v1beta/).", "Use OpenAI-compatible GET /v1/models and POST /v1/chat/completions, or run the local demo for Gemini."},
			"zh-CN": {"共享演示不支持 Gemini 接口（/v1beta/）。", "请使用兼容 OpenAI 的 GET /v1/models 和 POST /v1/chat/completions，或在本地演示中使用 Gemini。"},
		}
	case errors.Is(err, errSlotBindingChanged):
		texts = errorTranslations{
			"en":    {"The model for this name changed before Tollarch sent the request.", "Try the request again."},
			"zh-CN": {"发送请求前，此名称对应的模型已更改。", "请重试。"},
		}
	case code == "invalid_request" && !modelAPI:
		texts = consoleInvalidRequest
	case errors.Is(err, errGuardrailPolicyUnread) && w.Header().Get(retryHeader) != "true":
		texts = guardrailPolicyAfterAttempt
	case errors.Is(err, errGuardrailPolicyUnread):
		texts = guardrailPolicyUnread
	}
	copy := localized(texts, lang)
	body := catalogErrorBody{Type: typ, Code: code, RequestID: id, NextStep: copy.next}
	var paused *pausedSession
	var blocked *egressSecret
	var budget *BudgetDetail
	var over *clipOverLimit
	var missingRate *quota.MissingExchangeRate
	var unknownModel *unknownModelError
	var mismatch originMismatch
	switch {
	case code == "origin_mismatch" && errors.As(err, &mismatch):
		body.ExpectedOrigin = string(mismatch)
	case code == "request_cost_unbounded" && errors.Is(err, errAutomaticSearch):
		copy = localized(errorTranslations{
			"en":    {"This model always searches the web. Tollarch cannot bound its cost under a spending limit.", "Choose another model."},
			"zh-CN": {"此模型每次都会联网搜索，网关无法在花费上限内确定最高费用。", "请选择其他模型。"},
		}, lang)
	case code == "request_cost_unbounded" && errors.Is(err, errProviderTool):
		copy = localized(providerToolRefusal, lang)
	case code == "request_cost_unbounded" && errors.Is(err, errClipUnbounded):
		copy = localized(clipUnboundedRefusal, lang)
	case errors.As(err, &over):
		copy = localized(clipOverLimitRefusal, lang)
		copy.message = fmt.Sprintf(copy.message, over.need(), over.whole())
		body.LimitSource = over.source
		switch {
		case over.output:
			copy.next = localized(clipOverLimitOutput, lang)
		case over.key:
			copy.next = localized(clipOverLimitKey, lang)
		}
	case code == secretDetected && errors.As(err, &blocked):
		body.Type, body.RuleCategory = "invalid_request_error", blocked.category
	case code == pauseCode && errors.As(err, &paused):
		body.Reason = "manual"
		if paused.reason != "" {
			body.Reason = paused.reason
		}
		body.ResetsAt = paused.until.UTC().Format(time.RFC3339Nano)
	case code == "missing_exchange_rate" && errors.As(err, &missingRate) && missingRate != nil:
		cur := missingRate.Currency
		if len(cur) == 3 && strings.Trim(cur, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
			copy.message = fmt.Sprintf(localized(missingExchangeRateMessages, lang), cur)
		}
	case code == "invalid_request" && errors.As(err, &unknownModel) && unknownModel != nil:
		copy.message = fmt.Sprintf(localized(unknownModelMessages, lang), unknownModel.asked)
		if unknownModel.suggestion != "" {
			copy.message += fmt.Sprintf(localized(unknownModelSuggestions, lang), unknownModel.suggestion)
		}
	case errors.As(err, &budget) && budget != nil:
		body.LimitSource = budget.Source()
		if budget.Paused {
			body.Reason, copy = "paused", pausedSpending(*budget, lang)
			break
		}
		if budget.ResetsAt.IsZero() {
			copy.next = localized(keyLimitNext, lang) // only the limit of a key has no period
		} else {
			body.ResetsAt = budget.ResetsAt.Format(time.RFC3339)
		}
		copy.message = budgetMessage(*budget, lang)
	case code == "quota_exhausted":
		body.LimitSource, body.ResetsAt = "group.day", now.Add(wait).UTC().Format(time.RFC3339)
	case code == "rate_limited":
		if seconds, err := strconv.Atoi(w.Header().Get("Retry-After")); err == nil && seconds > 0 {
			body.LimitSource = "provider.cooldown"
			body.ResetsAt = time.Now().Add(time.Duration(seconds) * time.Second).UTC().Format(time.RFC3339)
			copy.message += fmt.Sprintf(localized(rateLimitedRecoveryMessages, lang), body.ResetsAt)
		}
	}
	if code == "budget_exhausted" && errors.As(err, &budget) && budget != nil {
		body.BudgetRefusal = showBudgetRefusal(budget.Refusal, false)
	}
	var param any
	if code == "unsupported_request_format" {
		if item := unsupportedTranslationItem(err); localized(item.names, lang) != "" {
			param = item.param
			copy.message = fmt.Sprintf(localized(unsupportedTranslationFormats, lang), localized(item.names, lang))
			copy.next = cmp.Or(localized(item.next, lang), copy.next)
		}
	}
	var hint safeRequestHint
	if !modelAPI && errors.As(err, &hint) {
		if text, ok := requestHints[hint]; ok {
			copy.next = localized(text, lang)
		}
		switch hint {
		case hintReportUnreadable:
			param = "report_unreadable"
		case hintReportInvalid:
			param = "report_invalid"
		}
	}
	if advice, ok := searchAdvice(err, lang); ok {
		copy = advice
	}
	body.NextStep = copy.next
	body.Message = copy.message
	body.Message += localized(errorMessageSeparators, lang) + copy.next
	var invalid badRequestError
	if !modelAPI && code == "invalid_request" && errors.As(err, &invalid) {
		body.Message = string(invalid.hint)
		body.NextStep = body.Message
		if invalid.param != "" {
			param = invalid.param
		}
	}
	return body, param
}

func writeActionableError(w http.ResponseWriter, status int, code, typ string, anthropic bool, err error) {
	body, param := actionableErrorBody(w, code, typ, err)
	envelope := struct {
		Type      string           `json:"type,omitempty"`
		Error     catalogErrorBody `json:"error"`
		RequestID string           `json:"request_id"`
	}{Error: body, RequestID: body.RequestID}
	if anthropic {
		envelope.Type = "error"
		envelope.Error.Type = anthropicErrorType(status)
	} else {
		envelope.Error.Param = &param
	}
	writeJSON(w, status, envelope)
}

type translationItem struct {
	names map[string]string
	param string
	next  map[string]string // replaces the next step of the code
}

var unsupportedTranslationItems = map[string]translationItem{
	"video content": {
		names: map[string]string{"en": "a video clip", "zh-CN": "视频"},
		param: "messages",
		next: map[string]string{
			"en":    "Send the clip in the API format of the model. Its page in Models & limits has an example.",
			"zh-CN": "请使用这个模型自己的接口格式发送视频，「模型与额度」中该模型的详情有示例。",
		},
	},
	"image content": {
		names: map[string]string{"en": "image content", "zh-CN": "图片"},
		param: "messages",
	},
	"invalid image source": {
		names: map[string]string{"en": "an invalid image source", "zh-CN": "无效的图片来源"},
		param: "messages",
	},
	"assistant image content": {
		names: map[string]string{"en": "assistant image content", "zh-CN": "助手消息中的图片"},
		param: "messages",
	},
	"tool_result image content": {
		names: map[string]string{"en": "image content inside tool_result", "zh-CN": "工具结果中的图片（tool_result）"},
		param: "messages",
	},
	"document content": {
		names: map[string]string{"en": "document content", "zh-CN": "文档内容块（document）"},
		param: "messages",
	},
	"thinking content": {
		names: map[string]string{"en": "thinking content", "zh-CN": "思考内容块（thinking）"},
		param: "messages",
	},
	"redacted_thinking content": {
		names: map[string]string{"en": "redacted_thinking content", "zh-CN": "已脱敏思考内容块（redacted_thinking）"},
		param: "messages",
	},
	"server_tool_use content": {
		names: map[string]string{"en": "server_tool_use content", "zh-CN": "服务端工具调用块（server_tool_use）"},
		param: "messages",
	},
	"web_search_tool_result content": {
		names: map[string]string{"en": "web_search_tool_result content", "zh-CN": "联网搜索结果块（web_search_tool_result）"},
		param: "messages",
	},
	"mcp_tool content": {
		names: map[string]string{"en": "MCP tool content", "zh-CN": "MCP 工具内容块"},
		param: "messages",
	},
	"code_execution_tool_result content": {
		names: map[string]string{"en": "code_execution_tool_result content", "zh-CN": "代码执行结果块（code_execution_tool_result）"},
		param: "messages",
	},
	"container_upload content": {
		names: map[string]string{"en": "container_upload content", "zh-CN": "容器上传内容块（container_upload）"},
		param: "messages",
	},
	"search_result content": {
		names: map[string]string{"en": "search_result content", "zh-CN": "搜索结果内容块（search_result）"},
		param: "messages",
	},
	"citations": {
		names: map[string]string{"en": "citations", "zh-CN": "引用标记（citations）"},
		param: "messages",
	},
	"text after tool_use": {
		names: map[string]string{"en": "text after a tool_use block", "zh-CN": "工具调用块之后的文本"},
		param: "messages",
	},
	"web_search": {
		names: map[string]string{"en": "web_search", "zh-CN": "联网搜索工具（web_search）"},
		param: "tools",
	},
	"server_tool": {
		names: map[string]string{"en": "server-executed tools", "zh-CN": "服务端执行的工具"},
		param: "tools",
	},
	"thinking": {
		names: map[string]string{"en": "thinking", "zh-CN": "思考设置（thinking）"},
		param: "thinking",
	},
	"output_config": {
		names: map[string]string{"en": "output_config", "zh-CN": "输出配置（output_config）"},
		param: "output_config",
	},
	"top_k": {
		names: map[string]string{"en": "top_k", "zh-CN": "采样参数（top_k）"},
		param: "top_k",
	},
	"service_tier": {
		names: map[string]string{"en": "service_tier", "zh-CN": "服务等级（service_tier）"},
		param: "service_tier",
	},
	"container": {
		names: map[string]string{"en": "container", "zh-CN": "容器配置（container）"},
		param: "container",
	},
	"mcp_servers": {
		names: map[string]string{"en": "mcp_servers", "zh-CN": "MCP 服务器（mcp_servers）"},
		param: "mcp_servers",
	},
	"context_management": {
		names: map[string]string{"en": "context_management", "zh-CN": "上下文管理（context_management）"},
		param: "context_management",
	},
	"is_error": {
		names: map[string]string{"en": "is_error", "zh-CN": "工具结果的错误标记（is_error）"},
		param: "messages",
	},
	"anthropic-beta": {
		names: map[string]string{"en": "anthropic-beta", "zh-CN": "测试功能请求头（anthropic-beta）"},
		param: "anthropic-beta",
	},
	"non-text content": {
		names: map[string]string{"en": "non-text content", "zh-CN": "非文本内容"},
		param: "messages",
	},
	"non-function tools": {
		names: map[string]string{"en": "non-function tools", "zh-CN": "非函数工具"},
		param: "tools",
	},
}

// knownRequestFields are public API fields that a refusal may name. Any other
// name was chosen by the caller and stays out of replies and records.
var knownRequestFields = []string{
	"tool.allowed_callers", "tool.defer_loading", "tool.eager_input_streaming", "tool.input_examples", "tool.strict",
	"diagnostics", "inference_geo", "speed",
}

// Match only exact diagnostics and return fixed, public request field paths.
func unsupportedTranslationItem(err error) translationItem {
	if err == nil {
		return translationItem{}
	}
	item, ok := strings.CutPrefix(err.Error(), "cannot translate ")
	if !ok {
		return translationItem{}
	}
	if strings.HasPrefix(item, "video content to ") {
		return unsupportedTranslationItems["video content"]
	}
	if name, ok := strings.CutSuffix(item, " to OpenAI Chat Completions"); ok {
		switch name {
		case "image content":
			return unsupportedTranslationItems["image content"]
		case "invalid image source":
			return unsupportedTranslationItems["invalid image source"]
		case "assistant image content":
			return unsupportedTranslationItems["assistant image content"]
		case "tool_result image content":
			return unsupportedTranslationItems["tool_result image content"]
		case "document content":
			return unsupportedTranslationItems["document content"]
		case "thinking content":
			return unsupportedTranslationItems["thinking content"]
		case "redacted_thinking content":
			return unsupportedTranslationItems["redacted_thinking content"]
		case "server_tool_use content":
			return unsupportedTranslationItems["server_tool_use content"]
		case "web_search_tool_result content":
			return unsupportedTranslationItems["web_search_tool_result content"]
		case "mcp_tool_use content", "mcp_tool_result content":
			return unsupportedTranslationItems["mcp_tool content"]
		case "code_execution_tool_result content":
			return unsupportedTranslationItems["code_execution_tool_result content"]
		case "container_upload content":
			return unsupportedTranslationItems["container_upload content"]
		case "search_result content":
			return unsupportedTranslationItems["search_result content"]
		case "text.citations":
			return unsupportedTranslationItems["citations"]
		case "text after a tool_use block":
			return unsupportedTranslationItems["text after tool_use"]
		case "server tool web_search_20250305", "server tool web_search_20260209", "server tool web_search_20260318", "server tool web_search":
			return unsupportedTranslationItems["web_search"]
		case "server tool bash_20250124", "server tool bash",
			"server tool text_editor_20250124", "server tool text_editor_20250429", "server tool text_editor_20250728",
			"server tool code_execution_20250522", "server tool code_execution_20250825",
			"server tool computer_20241022", "server tool computer_20250124":
			return unsupportedTranslationItems["server_tool"]
		case "thinking":
			return unsupportedTranslationItems["thinking"]
		case "output_config":
			return unsupportedTranslationItems["output_config"]
		case "top_k":
			return unsupportedTranslationItems["top_k"]
		case "service_tier":
			return unsupportedTranslationItems["service_tier"]
		case "container":
			return unsupportedTranslationItems["container"]
		case "mcp_servers":
			return unsupportedTranslationItems["mcp_servers"]
		case "context_management":
			return unsupportedTranslationItems["context_management"]
		case "tool_result.is_error":
			return unsupportedTranslationItems["is_error"]
		case "anthropic-beta features":
			return unsupportedTranslationItems["anthropic-beta"]
		}
	}
	for _, target := range []string{" to OpenAI Chat Completions", " to OpenAI Responses", " to Google Gemini"} {
		if name, ok := strings.CutSuffix(item, target); ok && slices.Contains(knownRequestFields, name) {
			param := name
			if field, ok := strings.CutPrefix(name, "tool."); ok {
				name, param = field, "tools"
			}
			return translationItem{names: map[string]string{"en": "the field " + name, "zh-CN": "字段 " + name}, param: param}
		}
	}
	for _, suffix := range []string{" to OpenAI Responses", " to Google Gemini"} {
		if name, ok := strings.CutSuffix(item, suffix); ok && name == "anthropic-beta features" {
			return unsupportedTranslationItems["anthropic-beta"]
		}
	}
	if name, ok := strings.CutSuffix(item, " to Anthropic Messages"); ok {
		switch name {
		case "non-text content":
			return unsupportedTranslationItems["non-text content"]
		case "non-function tools":
			return unsupportedTranslationItems["non-function tools"]
		}
	}
	return translationItem{}
}

// errProviderTool is quota.ErrNoBound for a request with a tool that the provider
// runs. It has the same text, which the records and the pages look for.
var errProviderTool error = providerToolError{}
var errAutomaticSearch error = automaticSearchError{}

type automaticSearchError struct{ providerToolError }

func (automaticSearchError) Unwrap() error { return errProviderTool }

type providerToolError struct{}

func (providerToolError) Error() string { return quota.ErrNoBound.Error() }
func (providerToolError) Unwrap() error { return quota.ErrNoBound }

var providerToolRefusal = errorTranslations{
	"en": {"Tollarch could not estimate the maximum cost under your spending limit, because the provider runs a tool of this request, such as web search. The blocked attempt was not sent to the provider.",
		`Turn that tool off in your client and try again. For web search, use POST /v1/search if your group has access. In Codex, set web_search = "disabled" in ~/.codex/config.toml.`},
	"zh-CN": {"请求中有由供应商运行的工具（例如联网搜索），Tollarch 无法估算本次调用的最高费用来核对额度，已拦截此次尝试，未发送给供应商。",
		`请在客户端关闭该工具后重试。如果分组已获搜索权限，可改用 POST /v1/search。Codex 请在 ~/.codex/config.toml 中设置 web_search = "disabled"。`},
}

// errClipUnbounded is quota.ErrNoBound for a clip to a model whose longest input
// is unknown.
var errClipUnbounded error = clipUnboundedError{}

type clipUnboundedError struct{}

func (clipUnboundedError) Error() string { return quota.ErrNoBound.Error() }
func (clipUnboundedError) Unwrap() error { return quota.ErrNoBound }

var clipUnboundedRefusal = errorTranslations{
	"en": {"Tollarch could not estimate the maximum cost of this video under your spending limit, because it does not know the longest input of the model. The blocked attempt was not sent to the provider.",
		"Choose another model that accepts video in Models & limits, or ask your administrator to exclude this model from the limits."},
	"zh-CN": {"Tollarch 不知道此模型的最大输入长度，无法估算这段视频的最高费用来核对额度，已拦截此次尝试，未发送给供应商。",
		"请在「模型与额度」选择其他接受视频的模型，或请管理员把此模型设为不计入额度。"},
}

var clipOverLimitRefusal = errorTranslations{
	"en": {"A request with this video can cost up to %s, more than the whole spending limit of %s. Tollarch sets aside the price of the longest input of the model, because the provider counts a video only afterwards. The blocked attempt was not sent to the provider.",
		"Choose a cheaper model that accepts video in Models & limits, or ask your administrator to raise the limit."},
	"zh-CN": {"带这段视频的请求最多可能花费 %s，超过了总共 %s 的花费上限。供应商事后才计算视频用量，因此 Tollarch 会先按模型最大输入的费用预留额度。已拦截此次尝试，未发送给供应商。",
		"请在「模型与额度」选择更便宜的、接受视频的模型，或请管理员调高上限。"},
}

// Better next steps than that of clipOverLimitRefusal.
var (
	clipOverLimitOutput = map[string]string{
		"en":    "Set a smaller output limit in the request, for example max_tokens. The video with a short answer fits the limit.",
		"zh-CN": "请在请求里设置更小的输出上限，例如 max_tokens。视频加上较短的回答没有超过花费上限。",
	}
	clipOverLimitKey = map[string]string{
		"en":    "The limit is the amount of this key. Use a key with a higher amount, or choose a cheaper model that accepts video in Models & limits.",
		"zh-CN": "这个上限是当前密钥的金额。请换用金额更高的密钥，或在「模型与额度」选择更便宜的、接受视频的模型。",
	}
)

var budgetLayerNames = map[string]map[string]string{
	"en":    {"group": "group", "person": "personal", "everyone": "default"},
	"zh-CN": {"group": "组", "person": "个人", "everyone": "全员默认"},
}

var budgetPeriodNames = map[string]map[string]string{
	"en":    {"day": "daily", "week": "weekly", "month": "monthly"},
	"zh-CN": {"day": "每日", "week": "每周", "month": "每月"},
}

var budgetMessageFormats = map[string]string{
	"en":    "The %[2]s %[1]s budget is exhausted (%[3]s) and resets at %[4]s.",
	"zh-CN": "%[1]s的%[2]s预算已用完（%[3]s），将于 %[4]s 重置。",
}

var sharedLimitFormats = map[string]string{
	"en":    "The %[2]s shared group limit is exhausted and resets at %[4]s.",
	"zh-CN": "组的%[2]s共用额度已用完，将于 %[4]s 重置。",
}

var keyLimitFormats = map[string]string{
	"en":    "The spending limit of this key is exhausted (%[3]s) and does not reset.",
	"zh-CN": "这把密钥的花费上限已用完（%[3]s），不会重置。",
}

type searchFailure struct{ error }

func (s searchFailure) Unwrap() error { return s.error }

func searchAdvice(err error, lang string) (errorCopy, bool) {
	var s searchFailure
	var b *BudgetDetail
	if !errors.As(err, &s) {
		return errorCopy{}, false
	}
	switch {
	case errors.Is(err, category.ErrSearchInput):
		return localized(searchInvalidInput, lang), true
	case errors.Is(err, quota.ErrNoBound):
		return localized(searchUnpriced, lang), true
	case errors.As(err, &b) && !b.Paused:
		next := searchBudgetNext
		if b.ResetsAt.IsZero() {
			next = searchKeyNext
		}
		return errorCopy{budgetMessage(*b, lang), localized(next, lang)}, true
	}
	return errorCopy{}, false
}

var searchInvalidInput = errorTranslations{
	"en":    {"The search options are not valid for the configured search provider.", "Check max_results, depth, time_range, and include_domains, then try again."},
	"zh-CN": {"搜索选项无效，或当前配置的搜索服务不支持这些选项。", "请检查 max_results、depth、time_range 和 include_domains 后重试。"},
}
var searchUnpriced = errorTranslations{
	"en":    {"The maximum search cost is unknown.", "Ask your administrator to check the search price and supported options."},
	"zh-CN": {"无法确定这次搜索的最高费用。", "请联系管理员核对搜索价格和支持的选项。"},
}
var searchKeyNext = map[string]string{
	"en":    "Use a key with enough budget for this search or ask your administrator for help.",
	"zh-CN": "请换用额度足够的密钥进行搜索，或联系管理员。",
}
var searchBudgetNext = map[string]string{
	"en":    "Wait for the limit to reset before searching again or ask your administrator to raise it.",
	"zh-CN": "请等额度重置后再搜索，或联系管理员提高上限。",
}

var keyLimitNext = map[string]string{
	"en":    "Lower max_tokens, or use a key with a higher limit.",
	"zh-CN": "请调小 max_tokens，或换用上限更高的密钥。",
}

// A pause ends when an administrator resumes spending, never by waiting.
var pausedSpendingCopy = map[bool]errorTranslations{
	false: {
		"en":    {"Your spending is paused.", "Ask an administrator to resume it."},
		"zh-CN": {"你的消费已暂停。", "请联系管理员恢复。"},
	},
	true: {
		"en":    {"Spending is paused for your group.", "Ask an administrator to resume it."},
		"zh-CN": {"你所在组的消费已暂停。", "请联系管理员恢复。"},
	},
}

func pausedSpending(b BudgetDetail, lang string) errorCopy {
	if b.Layer == quota.LayerEveryone {
		return localized(errorTranslations{
			"en":    {"The default spending limit for everyone is zero.", "Ask an administrator to change the default or set a limit for you."},
			"zh-CN": {"全员默认花费上限为零。", "请联系管理员调整默认上限，或为你单独设置上限。"},
		}, lang)
	}
	return localized(pausedSpendingCopy[b.Layer == quota.LayerGroup], lang)
}

func budgetMessage(b BudgetDetail, lang string) string {
	amounts := fmt.Sprintf("%.2f %s / %.2f %s", b.Spent, b.Currency, b.Limit, b.Currency)
	when := b.ResetsAt.Format(time.RFC3339)
	layer, period := b.Layer, b.Period
	if text := localized(budgetLayerNames, lang)[layer]; text != "" {
		layer = text
	}
	if text := localized(budgetPeriodNames, lang)[period]; text != "" {
		period = text
	}
	formats := budgetMessageFormats
	switch b.Layer {
	case "group_pool":
		formats = sharedLimitFormats
	case "key":
		formats = keyLimitFormats
	}
	return fmt.Sprintf(localized(formats, lang), layer, period, amounts, when)
}
