package echo

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
)

// Source feeds what the member sent to the comparison.
type Source func(*matcher) error

var errNotJSON = errors.New("not JSON")

// JSON reads a request body as it was sent. It is not decoded. A body that stops
// early is refused: nobody knows what the rest held.
func JSON(body []byte) Source {
	return func(m *matcher) error {
		values, keys := newStream(m), newStream(m)
		ok, whole := walk(body, func(l leaf) {
			feed(values, keys, l.key, body[l.start:l.end], l.isKey, l.number, l.inArray)
		})
		if !ok || !whole {
			return errNotJSON
		}
		return nil
	}
}

// Value reads a decoded request body.
func Value(v any) Source {
	return func(m *matcher) error {
		values, keys := newStream(m), newStream(m)
		var visit func(v any, key string, inArray bool)
		visit = func(v any, key string, inArray bool) {
			switch v := v.(type) {
			case string:
				feed(values, keys, key, v, false, false, inArray)
			case json.Number:
				feed(values, keys, key, v.String(), false, true, inArray)
			case float64:
				feed(values, keys, key, strconv.FormatFloat(v, 'f', -1, 64), false, true, inArray)
			case []any:
				for _, item := range v {
					visit(item, key, true)
				}
			case []map[string]any:
				for _, item := range v {
					visit(item, key, true)
				}
			case []string:
				for _, item := range v {
					visit(item, key, true)
				}
			case json.RawMessage:
				if JSON(v)(m) != nil {
					m.failed = true
				}
			case map[string]any:
				names := make([]string, 0, len(v))
				for name := range v {
					names = append(names, name)
				}
				slices.Sort(names)
				for _, name := range names {
					feed(values, keys, "", name, true, false, false)
					visit(v[name], name, false)
				}
			case nil, bool:
			default:
				// A type this function does not know may hold text.
				raw, err := json.Marshal(v)
				if err != nil || JSON(raw)(m) != nil {
					m.failed = true
				}
			}
		}
		visit(v, "", false)
		return nil
	}
}

// feed leaves out what the protocol itself puts into a request: field names,
// enumerated values and numeric settings. Everything else is the member's.
func feed[T string | []byte](values, keys *stream, key string, text T, isKey, number, inArray bool) {
	switch {
	case isKey:
		if !protocolWord(text) {
			keys.cut()
			read(keys, text)
		}
	case number && !inArray && protocolWord(key), !number && protocolWord(text):
	default:
		read(values, text)
	}
}

// ProtocolWord reports a field name or enumerated value of the model APIs.
func ProtocolWord(text string) bool { return protocolWord(text) }

func protocolWord[T string | []byte](text T) bool {
	if len(text) == 0 || len(text) > 64 {
		return false
	}
	var word [64]byte
	n, plain := 0, true
	normalize(string(text), func(r rune, _, _ int, _ bool) {
		if r >= 0x80 || n == len(word) {
			plain = false
			return
		}
		word[n] = byte(r)
		n++
	})
	return plain && protocolWords[string(word[:n])]
}

// leaf is one string or number of a JSON text, without its quotes.
type leaf struct {
	start, end int
	key        string // the field that holds it, or the field name itself
	isKey      bool
	number     bool
	inArray    bool
	id         bool // see Text.ID
}

func scan(body []byte) ([]leaf, bool) {
	var leaves []leaf
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	if len(trimmed) == 0 || trimmed[0] != '{' && trimmed[0] != '[' {
		return nil, false
	}
	ok, _ := walk(body, func(l leaf) { leaves = append(leaves, l) })
	return leaves, ok
}

// walk visits the strings and numbers of a JSON text in order without decoding
// it. ok is false for anything that is not JSON. A text that stops early is ok,
// because a reply can be cut, but not whole.
func walk(body []byte, visit func(leaf)) (ok, whole bool) {
	key := ""
	whole = len(bytes.TrimSpace(body)) > 0
	var arrays []bool // one entry per open bracket
	for i := 0; i < len(body); {
		switch c := body[i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ',' || c == ':':
			i++
		case c == '{' || c == '[':
			arrays = append(arrays, c == '[')
			i++
		case c == '}' || c == ']':
			if len(arrays) == 0 {
				return false, false
			}
			arrays = arrays[:len(arrays)-1]
			i++
		case c == '"':
			start := i + 1
			end := start
			for end < len(body) && body[end] != '"' {
				if body[end] == '\\' {
					end++
				}
				end++
			}
			whole = whole && end < len(body)
			end = min(end, len(body))
			i = min(end+1, len(body))
			next := i
			for next < len(body) && (body[next] == ' ' || body[next] == '\t' || body[next] == '\r' || body[next] == '\n') {
				next++
			}
			inArray := len(arrays) > 0 && arrays[len(arrays)-1]
			l := leaf{start: start, end: end, inArray: inArray}
			if next < len(body) && body[next] == ':' && !inArray {
				key = string(body[start:min(end, start+64)])
				l.isKey = true
			}
			l.key = key
			visit(l)
		case c == '-' || c >= '0' && c <= '9':
			start := i
			for i < len(body) && bytes.IndexByte([]byte("+-.eE0123456789"), body[i]) >= 0 {
				i++
			}
			visit(leaf{start: start, end: i, key: key, number: true, inArray: len(arrays) > 0 && arrays[len(arrays)-1]})
		default:
			word := i
			for i < len(body) && body[i] >= 'a' && body[i] <= 'z' {
				i++
			}
			switch literal := string(body[word:i]); {
			case literal == "true", literal == "false", literal == "null":
			case i == len(body) && literal != "" && (bytes.HasPrefix([]byte("true"), body[word:i]) || bytes.HasPrefix([]byte("false"), body[word:i]) || bytes.HasPrefix([]byte("null"), body[word:i])):
				whole = false
			default:
				return false, false
			}
		}
	}
	return true, whole && len(arrays) == 0
}
