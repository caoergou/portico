package echo

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const mark = "[#]"

func mask(t testing.TB, reply string, known []string, sources ...Source) string {
	t.Helper()
	spans, err := Find(reply, known, sources...)
	if err != nil {
		t.Fatalf("not compared: %v", err)
	}
	return Replace(reply, spans, mark)
}

func body(content string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"model": "team-model", "max_completion_tokens": 200000, "temperature": 0.7,
		"messages": []any{map[string]any{"role": "user", "content": content}},
	})
	return raw
}

func quoted(s string) string { raw, _ := json.Marshal(s); return string(raw) }

const prompt = "Our merger with Umbra Labs closes on 14 March,\n\tsay \"nothing\" to C:\\new\\plan.txt & 张伟的手机号是 13800138000 <b>ü</b> 🙂🙃🙂🙃"

// Every way a provider is known to quote a request.
func TestQuotesAreFound(t *testing.T) {
	python := strings.NewReplacer("\n", `\n`, "\t", `\t`, "\\", `\\`, "'", `\'`).Replace(prompt)
	var ascii, utf16, hexed strings.Builder
	for _, r := range prompt {
		ascii.WriteString(strings.Trim(strconv.QuoteToASCII(string(r)), `"`))
		if r > 0xFFFF {
			fmt.Fprintf(&utf16, `\u%04x\u%04x`, 0xD800+(r-0x10000)>>10, 0xDC00+(r-0x10000)&0x3FF)
		} else {
			fmt.Fprintf(&utf16, `\u%04x`, r)
		}
	}
	for _, b := range []byte("张伟的手机号是") {
		fmt.Fprintf(&hexed, `\x%02x`, b)
	}
	for name, quote := range map[string]string{
		"plain":            prompt,
		"JSON":             quoted(prompt),
		"JSON twice":       quoted(quoted(prompt)),
		"JSON three times": quoted(quoted(quoted(prompt))),
		"Python repr":      "'" + python + "'",
		"Go ASCII":         ascii.String(),
		"UTF-16 escapes":   utf16.String(),
		"UTF-8 bytes":      "b'" + hexed.String() + "'",
		"HTML":             html.EscapeString(prompt),
		"HTML twice":       html.EscapeString(html.EscapeString(prompt)),
		"percent encoded":  url.QueryEscape(prompt),
		"upper case":       strings.ToUpper(prompt),
		"spaces collapsed": strings.Join(strings.Fields(prompt), " "),
		"spaces removed":   strings.Join(strings.Fields(prompt), ""),
		"spaces added":     strings.Join(strings.Split("Our merger with Umbra Labs", ""), " "),
		"line wrapped":     strings.ReplaceAll(prompt, " ", "\n    "),
		"shortened":        "Our merger with Um...",
		"very short":       "Our mer...",
		"short middle":     "...rger wi...",
		"middle":           "...er with Umbra La...",
		"both ends":        "Our merger wi…13800138000",
		"quoted start":     `'Our mer...'`,
		"quoted word":      `"Umbra"`,
		"cut quote":        `value 'Umbra`,
		"after a colon":    "invalid value: Umbra",
		"phone number":     "13800138000",
		"formatted number": "138-0013-8000",
		"Chinese name":     "「张伟」",
		"Chinese run":      "张伟的手机号",
	} {
		t.Run(name, func(t *testing.T) {
			for shape, reply := range map[string]string{
				"message": `{"error":{"message":` + quoted("cannot parse input "+quote) + `,"type":"invalid_request_error"}}`,
				"text":    "<html><p>cannot parse input " + quote,
			} {
				for from, source := range map[string]Source{
					"as sent": JSON(body(prompt)),
					"decoded": Value(map[string]any{"messages": []any{map[string]any{"content": []any{map[string]any{"type": "text", "text": prompt}}}}}),
				} {
					got := mask(t, reply, nil, source)
					if !strings.Contains(got, mark) || !strings.Contains(got, "cannot parse") {
						t.Errorf("%s, %s: %s", shape, from, got)
					}
					plain := strings.ToLower(got)
					for _, piece := range []string{"umbra", "merger", "张", "138", "nothing", "plan"} {
						if strings.Contains(plain, piece) {
							t.Errorf("%s, %s: %q stayed in %s", shape, from, piece, got)
						}
					}
				}
			}
		})
	}
}

// Text the member sends outside the messages, in every client format.
func TestEveryPlaceTheMemberCanWriteIsCompared(t *testing.T) {
	const secret = "blue heron protocol"
	reply := `{"error":{"message":"bad value blue heron protocol here","details":[{"field":"blue_heron_protocol"}]}}`
	for name, request := range map[string]string{
		"chat system":         `{"messages":[{"role":"system","content":"%s"}]}`,
		"chat tool arguments": `{"messages":[{"role":"assistant","tool_calls":[{"function":{"name":"f","arguments":"{\"q\":\"%s\"}"}}]}]}`,
		"chat tool result":    `{"messages":[{"role":"tool","tool_call_id":"x","content":"%s"}]}`,
		"tool description":    `{"tools":[{"type":"function","function":{"name":"f","description":"%s"}}]}`,
		"tool property name":  `{"tools":[{"input_schema":{"properties":{"%s":{"type":"string"}}}}]}`,
		"messages system":     `{"system":[{"type":"text","text":"%s"}]}`,
		"messages tool input": `{"messages":[{"content":[{"type":"tool_use","input":{"deep":[{"q":"%s"}]}}]}]}`,
		"messages result":     `{"messages":[{"content":[{"type":"tool_result","content":[{"type":"text","text":"%s"}]}]}]}`,
		"responses input":     `{"input":"%s"}`,
		"responses items":     `{"instructions":"%s","input":[{"type":"function_call_output","output":"x"}]}`,
		"gemini":              `{"contents":[{"parts":[{"text":"%s"}]}]}`,
		"gemini call":         `{"contents":[{"parts":[{"functionCall":{"args":{"%s":1}}}]}]}`,
		"metadata":            `{"metadata":{"note":"%s"}}`,
		"unknown field":       `{"%s":true}`,
		"user name":           `{"user":"%s"}`,
		"split parts":         `{"messages":[{"content":[{"type":"text","text":"blue her"},{"type":"text","text":"on proto"},{"type":"text","text":"col"}]}]}`,
	} {
		raw := strings.ReplaceAll(request, "%s", secret)
		var decoded any
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Fatal(err)
		}
		for from, source := range map[string]Source{"as sent": JSON([]byte(raw)), "decoded": Value(decoded)} {
			if got := mask(t, reply, nil, source); strings.Contains(got, "heron") || !strings.Contains(got, "bad value") {
				t.Errorf("%s, %s: %s", name, from, got)
			}
		}
	}
}

func TestShortCodes(t *testing.T) {
	request := JSON(body("hunter2 is my word, 1113 my number, timeout too"))
	got := mask(t, `{"error":{"code":"hunter2","type":"hunter"},"status":1113,"x":{"code":"1113","type":"timeout"}}`, nil, request)
	if want := `{"error":{"code":"[#]","type":"[#]"},"status":1113,"x":{"code":"1113","type":"timeout"}}`; got != want {
		t.Errorf("got %s", got)
	}
}

func TestQuoteSplitAcrossReplyFields(t *testing.T) {
	reply := `{"error":{"message":"rejected"},"tokens":["blue","hero","npro","toco","l"],"blue heron protocol":["bad"],"n":[13800,138000]}`
	got := mask(t, reply, nil, JSON(body("blue heron protocol 13800138000")))
	for _, piece := range []string{"blue", "hero", "npro", "toco", "138"} {
		if strings.Contains(got, piece) {
			t.Errorf("%q stayed in %s", piece, got)
		}
	}
	if !strings.Contains(got, "rejected") {
		t.Errorf("the reason is gone: %s", got)
	}
}

// The provider's own words stay, also when the request uses the same fields and
// a long prompt mentions the model.
func TestProviderWordsStay(t *testing.T) {
	// Descheduling during a long comparison must not change the masking result.
	// TestHostileRepliesAreBounded measures elapsed time on the real clock.
	synctest.Test(t, checkProviderWords)
}

func checkProviderWords(t *testing.T) {
	request := body("You are powered by the model vendor/team-model-v4. " + strings.Repeat("Read the file before you edit it. ", 3000))
	for _, reply := range []string{
		`{"error":{"message":"model not enabled for this workspace","type":"invalid_request_error","param":"model","code":"InvalidParameter"}}`,
		`{"error":{"message":"Unsupported parameter: 'max_completion_tokens' is not supported with this model.","param":"max_completion_tokens"}}`,
		`{"error":{"message":"max_completion_tokens: 200000 > 8192","type":"invalid_request_error"}}`,
		`{"error":{"message":"The model vendor/team-model-v4 does not exist"}}`,
		`{"error":{"message":"Unsupported value: 'user'. Supported values are: 'low', 'medium' and 'high'."}}`,
		`{"error":{"message":"messages[3].content is not valid"}}`,
		`{"error":{"message":"Requests rate limit exceeded","code":"limit_requests"}}`,
		`<html><head><title>502 Bad Gateway</title></head></html>`,
		``,
	} {
		if got := mask(t, reply, []string{"vendor/team-model-v4"}, JSON(request)); got != reply {
			t.Errorf("%s\nbecame %s", reply, got)
		}
	}
}

// Advance virtual time deliberately on either side of the 500 ms comparison budget.
func TestComparisonDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := JSON(body("a small request"))
		for _, tc := range []struct {
			delay time.Duration
			want  error
		}{
			{499 * time.Millisecond, nil},
			{501 * time.Millisecond, ErrNotCompared},
		} {
			_, err := Find("not enabled", nil, func(m *matcher) error {
				time.Sleep(tc.delay)
				return src(m)
			})
			if err != tc.want {
				t.Errorf("after %v got %v, want %v", tc.delay, err, tc.want)
			}
		}
	})
}

func TestReplyIsNotComparedWhenItCannotBe(t *testing.T) {
	const reply = `{"error":{"message":"no"}}`
	for name, tc := range map[string]struct {
		reply  string
		source Source
	}{
		"request is not JSON": {reply, JSON([]byte("--boundary\r\nContent-Disposition: form-data"))},
		"reply is not UTF-8":  {"\xff\xfe{\x00", JSON(body("x"))},
		"reply is UTF-16":     {"n\x00o\x00", JSON(body("x"))},
		"request is too big":  {reply, JSON(body(strings.Repeat("a ", MaxSource/2+1)))},
	} {
		if spans, err := Find(tc.reply, nil, tc.source); err == nil {
			t.Errorf("%s: compared, %v", name, spans)
		}
	}
	old := time.Now().Add(-time.Second)
	m := &matcher{min: minRun, deadline: old}
	m.load(reply, 0, len(reply), Text{}, nil)
	m.index()
	if _ = JSON(body("x"))(m); !m.failed {
		t.Error("the time limit was ignored")
	}
}

func TestFindSecrets(t *testing.T) {
	const key = "sk-live/9fA_2kQ+77Lmn0pQrS"
	for _, reply := range []string{
		`{"error":{"message":"Incorrect API key provided: ` + key + `."}}`,
		`{"error":{"message":"Incorrect API key provided: sk-live/9fA_2k**********QrS"}}`,
		`{"error":{"message":"bad key sk-live\/9fA_2kQ+77Lmn0pQrS"}}`,
		"bad key " + url.QueryEscape(key),
	} {
		got := Replace(reply, FindSecrets(reply, []string{"", "x", key}), mark)
		if strings.Contains(got, "9fA") || strings.Contains(got, "QrS") || !strings.Contains(got, mark) {
			t.Errorf("%s", got)
		}
	}
	if got := FindSecrets("Incorrect API key provided", []string{key}); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

// What the comparison cannot see. The privacy section of the request guide
// says the same. A change that fixes one of these should update both.
func TestKnownLimits(t *testing.T) {
	for name, reply := range map[string]string{
		"reworded":              "the request talks about a company takeover",
		"translated":            "与安布拉实验室的合并",
		"base64":                "T3VyIG1lcmdlciB3aXRo",
		"one short bare word":   "Umbra is not allowed here",
		"phrase, common word":   "say nothing is not allowed here",
		"three CJK characters":  "拒绝张伟的内容",
		"five digits":           "13800 is not allowed here",
		"every letter replaced": "0ur m3rg3r w1th 0mbr@",
	} {
		if got := mask(t, reply, nil, JSON(body(prompt))); got != reply {
			t.Errorf("%s is recognized now: %s", name, got)
		}
	}
}

// A reply made to be slow must not hold up the member's request.
func TestHostileRepliesAreBounded(t *testing.T) {
	distinct := func(format string) string {
		var b strings.Builder
		for i := 0; b.Len() < 64<<10; i++ {
			fmt.Fprintf(&b, format, i)
		}
		return b.String()
	}
	request := body(strings.Repeat("a", 1<<20) + distinct("'%d' "))
	for name, reply := range map[string]string{
		"one letter":   strings.Repeat("a", 64<<10),
		"quotes":       strings.Repeat("'a ", 20<<10),
		"short quotes": distinct("'x%d' "),
		"dots":         strings.Repeat(".", 64<<10),
		"dotted":       distinct("a%d..."),
		"array":        "[" + strings.Repeat(`"a",`, 16<<10) + `"a"]`,
		"brackets":     strings.Repeat("[", 64<<10),
		"backslashes":  strings.Repeat(`\`, 32<<10) + "u0041",
		"entities":     strings.Repeat("&amp;", 13<<10) + "lt;",
		"percent":      strings.Repeat("%25", 21<<10) + "41",
	} {
		start := time.Now()
		_, _ = Find(reply, []string{"aaaa"}, JSON(request))
		FindSecrets(reply, []string{strings.Repeat("a", 4<<10), "a1a2a3a4a5a6"})
		if took := time.Since(start); took > 3*time.Second {
			t.Errorf("%s took %s", name, took)
		} else {
			t.Logf("%s took %s", name, took)
		}
	}
}

func FuzzFind(f *testing.F) {
	f.Add(`{"a":"\\u00`, `{"b":["\ud83d`)
	f.Add(`&amp;amp;#x;%4`, `{"a":"%4\x4"}`)
	f.Add("'\"“", `{"messages":[1,2,`)
	f.Add("%2525%41&amp;amp;lt;", `{"a":"%252541 &amp;lt;"}`)
	f.Fuzz(func(t *testing.T, reply, request string) {
		spans, err := Find(reply, []string{"model-1"}, JSON([]byte(request)), Value(request))
		if err != nil {
			return
		}
		Replace(reply, spans, mark)
		FindSecrets(reply, []string{request})
	})
}

func BenchmarkFind(b *testing.B) {
	request := body(strings.Repeat("Read the file before you edit it, 然后运行测试. ", 200_000))
	reply := `{"error":{"message":` + quoted(strings.Repeat("The value 'abc' at messages[3] is not valid. ", 500)) + `}}`
	b.SetBytes(int64(len(request)))
	for b.Loop() {
		if _, err := Find(reply, nil, JSON(request)); err != nil {
			b.Fatal(err)
		}
	}
}
