package access

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBearerKeyHeadersAndPriority(t *testing.T) {
	for _, tc := range []struct {
		name    string
		target  string
		headers map[string]string
		want    string
	}{
		{
			name:   "empty request",
			target: "/v1beta/models",
			want:   "",
		},
		{
			name:    "authorization bearer trimmed",
			target:  "/v1beta/models",
			headers: map[string]string{"Authorization": "  Bearer   tla_bearer_key  "},
			want:    "", // 前导空格导致非 bearer 前缀，不识别
		},
		{
			name:    "authorization bearer case insensitive and trimmed",
			target:  "/v1beta/models",
			headers: map[string]string{"Authorization": "bEaReR   tla_bearer_key  "},
			want:    "tla_bearer_key",
		},
		{
			name:    "x-api-key trimmed",
			target:  "/v1/messages",
			headers: map[string]string{"x-api-key": "  tla_anthropic_key\t "},
			want:    "tla_anthropic_key",
		},
		{
			name:    "x-goog-api-key trimmed",
			target:  "/v1beta/models/gemini:generateContent",
			headers: map[string]string{"x-goog-api-key": "  tla_gemini_key  "},
			want:    "tla_gemini_key",
		},
		{
			name:   "bearer beats x-api-key and x-goog-api-key",
			target: "/v1beta/models",
			headers: map[string]string{
				"Authorization":  "Bearer tla_first",
				"x-api-key":      "tla_second",
				"x-goog-api-key": "tla_third",
			},
			want: "tla_first",
		},
		{
			name:   "x-api-key beats x-goog-api-key",
			target: "/v1beta/models",
			headers: map[string]string{
				"x-api-key":      " tla_second ",
				"x-goog-api-key": " tla_third ",
			},
			want: "tla_second",
		},
		{
			name:   "blank bearer falls through to x-goog-api-key",
			target: "/v1beta/models",
			headers: map[string]string{
				"Authorization":  "Bearer    ",
				"x-goog-api-key": " tla_third ",
			},
			want: "tla_third",
		},
		{
			name:   "query key parameter must be ignored",
			target: "/v1beta/models?key=tla_leaked_in_query",
			want:   "",
		},
		{
			name:    "query key ignored while header key honored",
			target:  "/v1beta/models?key=tla_leaked_in_query",
			headers: map[string]string{"x-goog-api-key": "tla_header_key"},
			want:    "tla_header_key",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.target, nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			if got := BearerKey(req); got != tc.want {
				t.Fatalf("BearerKey() = %q; want %q", got, tc.want)
			}
		})
	}
}
