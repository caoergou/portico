package model

import (
	"reflect"
	"slices"
	"testing"
)

func TestCompileToolSchema_GeminiDialect(t *testing.T) {
	input := map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"type":                 "object",
		"additionalProperties": false,
		"minProperties":        1,
		"maxProperties":        10,
		"$defs": map[string]any{
			"Address": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"zip": map[string]any{
						"const": "10001",
					},
					"score": map[string]any{
						"type":             "number",
						"exclusiveMinimum": 0,
						"exclusiveMaximum": 100,
					},
					// Property literally named "additionalProperties" inside properties must NOT be deleted!
					"additionalProperties": map[string]any{
						"type": "string",
					},
				},
			},
		},
		"properties": map[string]any{
			"home": map[string]any{
				"$ref":        "#/$defs/Address",
				"description": "Home address",
			},
			"nickname": map[string]any{
				"anyOf": []any{
					map[string]any{"type": "string", "description": "Optional handle"},
					map[string]any{"type": "null"},
				},
			},
			"age": map[string]any{
				"anyOf": []any{
					map[string]any{"type": "null"},
					map[string]any{"type": "integer"},
				},
			},
		},
		"required": []any{"home"},
	}

	compiled, _ := CompileToolSchema(input, "gemini")

	// Original input must not be mutated.
	if input["$schema"] == nil || input["$defs"] == nil {
		t.Fatalf("CompileToolSchema mutated caller input map")
	}

	for _, banned := range []string{"$schema", "additionalProperties", "minProperties", "maxProperties", "$defs", "definitions"} {
		if _, exists := compiled[banned]; exists {
			t.Fatalf("root retained banned Gemini keyword %q: %#v", banned, compiled)
		}
	}

	props := compiled["properties"].(map[string]any)
	home := props["home"].(map[string]any)
	if home["$ref"] != nil {
		t.Fatalf("expected $ref to be inlined, got %#v", home)
	}
	if home["type"] != "object" || home["description"] != "Home address" {
		t.Fatalf("unexpected inlined home schema: %#v", home)
	}
	if _, exists := home["additionalProperties"]; exists {
		t.Fatalf("nested additionalProperties must be stripped: %#v", home)
	}
	homeProps := home["properties"].(map[string]any)
	if homeProps["additionalProperties"] == nil {
		t.Fatalf("user property named 'additionalProperties' inside properties was wrongly stripped!")
	}
	zip := homeProps["zip"].(map[string]any)
	if zip["const"] != nil || !reflect.DeepEqual(zip["enum"], []any{"10001"}) {
		t.Fatalf("expected const -> enum: [10001], got %#v", zip)
	}
	score := homeProps["score"].(map[string]any)
	if score["exclusiveMinimum"] != nil || score["exclusiveMaximum"] != nil || score["type"] != "number" {
		t.Fatalf("expected exclusiveMinimum/Maximum stripped, got %#v", score)
	}

	nick := props["nickname"].(map[string]any)
	if nick["anyOf"] != nil || nick["type"] != "string" || nick["nullable"] != true {
		t.Fatalf("expected anyOf [string, null] -> {type: string, nullable: true}, got %#v", nick)
	}
	age := props["age"].(map[string]any)
	if age["anyOf"] != nil || age["type"] != "integer" || age["nullable"] != true {
		t.Fatalf("expected anyOf [null, integer] -> {type: integer, nullable: true}, got %#v", age)
	}
}

func TestCompileToolSchema_GeminiCycleProtectionMaxDepth16(t *testing.T) {
	cyclic := map[string]any{
		"type": "object",
		"definitions": map[string]any{
			"TreeNode": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":  map[string]any{"type": "string"},
					"child": map[string]any{"$ref": "#/definitions/TreeNode"},
				},
			},
		},
		"properties": map[string]any{
			"root": map[string]any{"$ref": "#/definitions/TreeNode"},
		},
	}

	compiled, _ := CompileToolSchema(cyclic, "gemini")
	// Verify no $ref or definitions remain anywhere in compiled output.
	var assertNoRef func(v any, depth int)
	assertNoRef = func(v any, depth int) {
		if depth > 25 {
			t.Fatalf("schema depth exceeded cycle bound")
		}
		switch m := v.(type) {
		case map[string]any:
			if m["$ref"] != nil || m["definitions"] != nil || m["$defs"] != nil {
				t.Fatalf("dangling ref/definitions at depth %d: %#v", depth, m)
			}
			for _, child := range m {
				assertNoRef(child, depth+1)
			}
		case []any:
			for _, item := range m {
				assertNoRef(item, depth+1)
			}
		}
	}
	assertNoRef(compiled, 0)
}

func TestCompileToolSchema_OpenAIStrictValidationAndDowngrade(t *testing.T) {
	// 1. Valid strict schema passes cleanly with 0 warnings.
	validStrict := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"query": map[string]any{"type": "string"},
			"opts": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"limit": map[string]any{"type": "integer"},
				},
				"required": []any{"limit"},
			},
		},
		"required": []any{"query", "opts"},
	}
	_, warns := CompileToolSchema(validStrict, "openai-strict")
	if len(warns) != 0 {
		t.Fatalf("expected 0 warnings on valid strict schema, got %v", warns)
	}

	// 2. Non-recoverable strict schemas (incomplete required, additionalProperties: true, open map) downgrade with warning.
	badCases := []struct {
		name   string
		schema map[string]any
	}{
		{
			name: "incomplete_required",
			schema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"a": map[string]any{"type": "string"},
					"b": map[string]any{"type": "string"},
				},
				"required": []any{"a"},
			},
		},
		{
			name: "additional_properties_true",
			schema: map[string]any{
				"type":                 "object",
				"additionalProperties": true,
				"properties": map[string]any{
					"a": map[string]any{"type": "string"},
				},
				"required": []any{"a"},
			},
		},
		{
			name: "nested_incomplete_required",
			schema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"nested": map[string]any{
						"type":                 "object",
						"additionalProperties": false,
						"properties": map[string]any{
							"opt": map[string]any{"type": "string"},
						},
					},
				},
				"required": []any{"nested"},
			},
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, w := CompileToolSchema(tc.schema, "openai-strict")
			if !slices.Contains(w, WarnDowngradedIncompatibleStrictSchema) {
				t.Fatalf("expected %s for %s, got %v", WarnDowngradedIncompatibleStrictSchema, tc.name, w)
			}

			tool := map[string]any{
				"type":        "function",
				"name":        "test_fn",
				"strict":      true,
				"parameters":  tc.schema,
				"description": "test",
			}
			outTool, toolWarns := NormalizeOpenAIFunctionTool(tool)
			if outTool["strict"] != false {
				t.Fatalf("expected strict downgraded to false, got %#v", outTool)
			}
			if !slices.Contains(toolWarns, WarnDowngradedIncompatibleStrictSchema) {
				t.Fatalf("expected warning on tool downgrade, got %v", toolWarns)
			}
		})
	}
}

func TestCompileToolSchema_AnthropicTopLevelObjectAndOrder(t *testing.T) {
	compiled, _ := CompileToolSchema(map[string]any{"properties": map[string]any{"x": map[string]any{"type": "string"}}}, "anthropic")
	if compiled["type"] != "object" {
		t.Fatalf("expected top-level type=object for Anthropic, got %#v", compiled)
	}

	emptyCompiled, _ := CompileToolSchema(nil, "anthropic")
	if emptyCompiled["type"] != "object" {
		t.Fatalf("expected nil schema to normalize to type=object for Anthropic, got %#v", emptyCompiled)
	}
}

func TestGeminiTranslators_AutoCompileToolSchemas(t *testing.T) {
	richSchema := map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"type":                 "object",
		"additionalProperties": false,
		"$defs": map[string]any{
			"Filter": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"mode":  map[string]any{"const": "exact"},
					"query": map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
				},
			},
		},
		"properties": map[string]any{
			"filter": map[string]any{"$ref": "#/$defs/Filter"},
		},
	}

	checkGeminiOut := func(name string, out map[string]any) {
		t.Helper()
		tools := out["tools"].([]any)
		decls := tools[0].(map[string]any)["functionDeclarations"].([]any)
		params := decls[0].(map[string]any)["parameters"].(map[string]any)
		if params["$schema"] != nil || params["additionalProperties"] != nil || params["$defs"] != nil {
			t.Fatalf("%s leaked forbidden Gemini schema keys: %#v", name, params)
		}
		filter := params["properties"].(map[string]any)["filter"].(map[string]any)
		if filter["$ref"] != nil || filter["type"] != "object" {
			t.Fatalf("%s failed to inline $ref: %#v", name, filter)
		}
		fProps := filter["properties"].(map[string]any)
		if fProps["mode"].(map[string]any)["enum"] == nil {
			t.Fatalf("%s failed to convert const -> enum: %#v", name, fProps["mode"])
		}
		if fProps["query"].(map[string]any)["nullable"] != true {
			t.Fatalf("%s failed to convert anyOf null -> nullable: %#v", name, fProps["query"])
		}
	}

	// 1. ChatToGemini
	chatOut, err := ChatToGemini(map[string]any{
		"model":    "p",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"tools": []any{map[string]any{
			"type":     "function",
			"function": map[string]any{"name": "search", "parameters": richSchema},
		}},
	})
	if err != nil {
		t.Fatalf("ChatToGemini failed: %v", err)
	}
	checkGeminiOut("ChatToGemini", chatOut)

	// 2. MessagesToGemini
	msgOut, err := MessagesToGemini(map[string]any{
		"model":      "p",
		"max_tokens": float64(64),
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
		"tools": []any{map[string]any{
			"name":         "search",
			"input_schema": richSchema,
		}},
	})
	if err != nil {
		t.Fatalf("MessagesToGemini failed: %v", err)
	}
	checkGeminiOut("MessagesToGemini", msgOut)

	// 3. ResponsesToGemini
	respOut, err := ResponsesToGemini(map[string]any{
		"model": "p",
		"input": "hi",
		"tools": []any{map[string]any{
			"type":       "function",
			"name":       "search",
			"parameters": richSchema,
		}},
	})
	if err != nil {
		t.Fatalf("ResponsesToGemini failed: %v", err)
	}
	checkGeminiOut("ResponsesToGemini", respOut)
}
