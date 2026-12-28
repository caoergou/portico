package model

import "testing"

func TestProviderErrorReadsDocumentedIdentityOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		typ, code  string
	}{
		{"openai", `{"error":{"message":"m","type":"service_unavailable_error","code":"server_is_overloaded"}}`, "service_unavailable_error", "server_is_overloaded"},
		{"anthropic", `{"type":"error","error":{"type":"overloaded_error","message":"m"}}`, "overloaded_error", ""},
		{"google rpc", `{"error":{"code":503,"message":"m","status":"UNAVAILABLE"}}`, "UNAVAILABLE", ""},
		{"google rpc stream array", `[{"error":{"code":503,"status":"UNAVAILABLE"}}]`, "UNAVAILABLE", ""},
		{"dashscope native", `{"code":"ServiceUnavailable","message":"m","request_id":"r"}`, "", "ServiceUnavailable"},
		{"string status code", `{"error":{"code":"503","type":"server_error"}}`, "server_error", ""},
		{"three-digit code other than the status", `{"error":{"code":"529","type":"server_error"}}`, "server_error", "529"},
		{"numeric provider code", `{"error":{"code":"1302","type":"t"}}`, "t", "1302"},
		{"type equal to the status", `{"error":{"type":"503","code":"busy"}}`, "", "busy"},
		{"top-level code ignored when error object exists", `{"code":"x","error":{"type":"t"}}`, "t", ""},
		{"plain text", `Service Unavailable`, "", ""},
		{"empty", ``, "", ""},
	} {
		e := newProviderError(503, []byte(tc.body))
		if e.Status != 503 || e.Type != tc.typ || e.Code != tc.code || e.Error() != "upstream 503" {
			t.Errorf("%s: got %+v (%q)", tc.name, e, e.Error())
		}
	}
}

func TestProviderErrorNamesOnlyKnownUnsupportedFields(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"error":{"code":"unsupported_parameter","param":null,"message":"Unsupported parameter: 'reasoning.effort' is not supported with this model."}}`, "reasoning.effort"},
		{`{"error":{"code":"unsupported_parameter","param":null,"message":"Model 'gpt-6.1-sol' does not support 'store'."}}`, "store"},
		{`{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: truncation."}}`, "truncation"},
		{`{"error":{"code":"unsupported_parameter","message":"Use 'max_completion_tokens' instead of 'max_tokens'."}}`, "max_completion_tokens,max_tokens"},
		{`{"error":{"code":"unsupported_parameter","message":"'tools[0].function.name' is not supported"}}`, ""},
		{`{"error":{"code":"unsupported_parameter","message":"echoed: 'secretword' 'jane.doe' 'abcdef0123456789'"}}`, ""},
		{`{"error":{"code":"unsupported_parameter","message":"please store the text"}}`, ""},
		{`{"error":{"code":"invalid_value","message":"bad value 'store'"}}`, ""},
	} {
		got := newProviderError(400, []byte(tc.body))
		if got.NamedFields != tc.want || got.Param != "" || got.Signal().Param != "" {
			t.Errorf("NamedFields = %q Param = %q, want %q and no Param for %s", got.NamedFields, got.Param, tc.want, tc.body)
		}
	}
	if got := newProviderError(400, []byte(`{"error":{"code":"unsupported_parameter","param":"max_tokens","message":"Use 'max_completion_tokens' instead."}}`)); got.Param != "max_tokens" || got.NamedFields != "" {
		t.Errorf("a given param must win: %+v", got)
	}
}
