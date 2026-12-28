package extension

import (
	"encoding/json"
	"strings"
	"testing"
)

const hostEntry = `{"id":"cloud","kind":"provider","subtype":"subscription","contract":1,"name":"TokenHub enterprise","vendor":"tencent-tokenhub","product":"enterprise","regions":["china"],"terms":"https://cloud.tencent.com/document/product/1823/130659","reviewed":"2026-01-01","capabilities":{"inference":{"driver":"host-preset","preset":"tencent-token-plan"}}}`

func TestHostPreset(t *testing.T) {
	valid := func(raw string) bool {
		var m Manifest
		return Decode([]byte(`{"schema":2,"id":"example","publisher":"Test","version":"2.0.0","entries":[`+raw+`]}`), &m) == nil && m.valid()
	}
	if !valid(hostEntry) || !valid(signedProvider+","+hostEntry) {
		t.Error("independent host and reader entries must install separately")
	}
	for _, tc := range [][2]string{
		{"tencent-token-plan", "unreviewed"},
		{"tencent-tokenhub", "tencent"},
		{"enterprise", "personal"},
		{`"product":"enterprise"`, `"product":"personal"`},
		{"china", "global"}, {"china", `china","global`}, {"130659", "other"}, {"host-preset", "script"},
		{`"preset":`, `"source":"export","preset":`},
		{`"preset":`, `"endpoint":"https://unverified.invalid","preset":`},
		{`"inference":`, `"usage.read":{"driver":"local-report-v1","source":"api"},"inference":`},
		{`"usage.read":`, `"inference":`},
	} {
		v := strings.ReplaceAll(hostEntry, tc[0], tc[1])
		if tc[0] == `"usage.read":` {
			v = strings.ReplaceAll(signedProvider, tc[0], tc[1])
		}
		if valid(v) {
			t.Errorf("host accepted unsupported field or permission %s", tc[1])
		}
	}
	var entry Entry
	if err := json.Unmarshal([]byte(hostEntry), &entry); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(entry)
	if strings.Contains(string(encoded), `"source":`) {
		t.Error("inference offer advertised report access")
	}
}
