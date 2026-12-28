// Layer 2: Target-Aware JSON Schema Compiler for cross-protocol tool normalization.
package model

import (
	"maps"
	"slices"
	"strings"
)

const (
	// WarnDowngradedIncompatibleStrictSchema is emitted when an OpenAI strict: true
	// schema cannot satisfy OpenAI's closed-object / complete-required invariants
	// and is safely downgraded to strict: false.
	WarnDowngradedIncompatibleStrictSchema = "downgraded_incompatible_strict_schema"
	// MaxGeminiSchemaRefDepth bounds local $defs / definitions $ref expansion.
	MaxGeminiSchemaRefDepth = 16
)

var geminiStrippedSchemaKeys = map[string]bool{
	"$schema":              true,
	"additionalProperties": true,
	"exclusiveMinimum":     true,
	"exclusiveMaximum":     true,
	"minProperties":        true,
	"maxProperties":        true,
	"$defs":                true,
	"definitions":          true,
}

// CompileToolSchema compiles a JSON Schema object for targetProtocol without
// mutating the caller's input map, returning the compiled schema and any
// compatibility warnings.
func CompileToolSchema(schema map[string]any, targetProtocol string) (map[string]any, []string) {
	target := strings.ToLower(strings.TrimSpace(targetProtocol))
	switch target {
	case "gemini":
		if schema == nil {
			return map[string]any{"type": "object", "properties": map[string]any{}}, nil
		}
		defs := collectLocalSchemaDefs(schema)
		var warnings []string
		compiled := compileGeminiSchemaNode(schema, defs, 0, map[string]bool{}, &warnings)
		return compiled, warnings

	case "openai-strict":
		if schema == nil {
			return map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"required":             []any{},
				"additionalProperties": false,
			}, nil
		}
		cloned := deepCloneSchemaMap(schema)
		var warnings []string
		if !validateAndNormalizeOpenAIStrict(cloned, collectLocalSchemaDefs(cloned), 0) {
			warnings = appendUniqueWarning(warnings, WarnDowngradedIncompatibleStrictSchema)
			if _, hasStrict := cloned["strict"]; hasStrict {
				cloned["strict"] = false
			}
		}
		return cloned, warnings

	case "openai", "openai-chat", "openai-responses":
		if schema == nil {
			return map[string]any{"type": "object", "properties": map[string]any{}}, nil
		}
		if schema["strict"] == true {
			return CompileToolSchema(schema, "openai-strict")
		}
		return deepCloneSchemaMap(schema), nil

	case "anthropic", "messages":
		if schema == nil {
			return map[string]any{"type": "object", "properties": map[string]any{}}, nil
		}
		cloned := deepCloneSchemaMap(schema)
		if t, _ := cloned["type"].(string); t != "object" {
			cloned["type"] = "object"
		}
		return cloned, nil

	default:
		if schema == nil {
			return map[string]any{"type": "object", "properties": map[string]any{}}, nil
		}
		return deepCloneSchemaMap(schema), nil
	}
}

// NormalizeOpenAIFunctionTool validates a flat Responses or nested Chat function tool's
// strict: true schema, downgrading strict: false with WarnDowngradedIncompatibleStrictSchema
// when the parameters schema is non-recoverable under OpenAI strict mode.
func NormalizeOpenAIFunctionTool(tool map[string]any) (map[string]any, []string) {
	if tool == nil {
		return nil, nil
	}
	out := maps.Clone(tool)
	if fn, ok := out["function"].(map[string]any); ok {
		fnCopy := maps.Clone(fn)
		var warnings []string
		if fnCopy["strict"] == true {
			params, _ := fnCopy["parameters"].(map[string]any)
			compiled, w := CompileToolSchema(params, "openai-strict")
			warnings = append(warnings, w...)
			if slices.Contains(w, WarnDowngradedIncompatibleStrictSchema) {
				fnCopy["strict"] = false
			} else {
				fnCopy["parameters"] = compiled
			}
		}
		out["function"] = fnCopy
		return out, warnings
	}

	var warnings []string
	if out["strict"] == true {
		params, _ := out["parameters"].(map[string]any)
		compiled, w := CompileToolSchema(params, "openai-strict")
		warnings = append(warnings, w...)
		if slices.Contains(w, WarnDowngradedIncompatibleStrictSchema) {
			out["strict"] = false
		} else {
			out["parameters"] = compiled
		}
	}
	return out, warnings
}

func collectLocalSchemaDefs(root map[string]any) map[string]map[string]any {
	defs := map[string]map[string]any{}
	for _, key := range []string{"$defs", "definitions"} {
		raw, ok := root[key].(map[string]any)
		if !ok {
			continue
		}
		for name, v := range raw {
			if m, ok := v.(map[string]any); ok {
				defs[key+"/"+name] = m
				defs[name] = m
			}
		}
	}
	return defs
}

func resolveLocalRef(ref string, defs map[string]map[string]any) (string, map[string]any, bool) {
	for _, prefix := range []string{"#/$defs/", "#/definitions/"} {
		if after, ok := strings.CutPrefix(ref, prefix); ok {
			name := strings.ReplaceAll(strings.ReplaceAll(after, "~1", "/"), "~0", "~")
			key := strings.TrimPrefix(strings.TrimSuffix(prefix, "/"), "#/") + "/" + name
			if m, exists := defs[key]; exists {
				return key, m, true
			}
			if m, exists := defs[name]; exists {
				return name, m, true
			}
		}
	}
	return "", nil, false
}

func compileGeminiSchemaNode(node map[string]any, defs map[string]map[string]any, depth int, active map[string]bool, warnings *[]string) map[string]any {
	if node == nil {
		return map[string]any{}
	}

	// 1. Expand local $ref with max-depth=16 and active-path cycle protection.
	if ref, ok := node["$ref"].(string); ok && ref != "" {
		refKey, target, found := resolveLocalRef(ref, defs)
		var base map[string]any
		if !found || depth >= MaxGeminiSchemaRefDepth || active[refKey] {
			base = map[string]any{"type": "object"}
		} else {
			nextActive := maps.Clone(active)
			nextActive[refKey] = true
			base = compileGeminiSchemaNode(target, defs, depth+1, nextActive, warnings)
		}
		// Preserve non-$ref sibling annotations (such as description) without overwriting base type.
		for k, v := range node {
			if k == "$ref" || geminiStrippedSchemaKeys[k] {
				continue
			}
			if _, exists := base[k]; !exists || k == "description" || k == "title" {
				base[k] = deepCloneSchemaValue(v)
			}
		}
		return base
	}

	// 2. Convert 2-element anyOf / oneOf union with null -> {type: T, nullable: true}.
	for _, unionKey := range []string{"anyOf", "oneOf"} {
		if branches, ok := node[unionKey].([]any); ok && len(branches) == 2 {
			nonNull, ok := extractTwoElementNullableBranch(branches)
			if ok {
				merged := compileGeminiSchemaNode(nonNull, defs, depth, active, warnings)
				for k, v := range node {
					if k == unionKey || geminiStrippedSchemaKeys[k] {
						continue
					}
					if _, exists := merged[k]; !exists {
						merged[k] = deepCloneSchemaValue(v)
					}
				}
				merged["nullable"] = true
				return merged
			}
		}
	}

	out := make(map[string]any, len(node))
	for k, v := range node {
		if geminiStrippedSchemaKeys[k] {
			continue
		}
		switch k {
		case "const":
			out["enum"] = []any{deepCloneSchemaValue(v)}

		case "type":
			// Handle JSON Schema 2020-12 type arrays like ["string", "null"].
			if typeArr, ok := toStringSlice(v); ok && len(typeArr) == 2 {
				if nonNullType, hasNull := splitNullableTypeArray(typeArr); hasNull {
					out["type"] = nonNullType
					out["nullable"] = true
					continue
				}
			}
			out["type"] = deepCloneSchemaValue(v)

		case "properties":
			// Keys inside "properties" are user parameter names — never strip them!
			if props, ok := v.(map[string]any); ok {
				compiledProps := make(map[string]any, len(props))
				for propName, propVal := range props {
					if propMap, ok := propVal.(map[string]any); ok {
						compiledProps[propName] = compileGeminiSchemaNode(propMap, defs, depth, active, warnings)
					} else {
						compiledProps[propName] = deepCloneSchemaValue(propVal)
					}
				}
				out["properties"] = compiledProps
			} else {
				out["properties"] = deepCloneSchemaValue(v)
			}

		case "items":
			switch it := v.(type) {
			case map[string]any:
				out["items"] = compileGeminiSchemaNode(it, defs, depth, active, warnings)
			case []any:
				arr := make([]any, len(it))
				for i, elem := range it {
					if elemMap, ok := elem.(map[string]any); ok {
						arr[i] = compileGeminiSchemaNode(elemMap, defs, depth, active, warnings)
					} else {
						arr[i] = deepCloneSchemaValue(elem)
					}
				}
				out["items"] = arr
			default:
				out["items"] = deepCloneSchemaValue(v)
			}

		case "anyOf", "oneOf", "allOf":
			if list, ok := v.([]any); ok {
				arr := make([]any, len(list))
				for i, elem := range list {
					if elemMap, ok := elem.(map[string]any); ok {
						arr[i] = compileGeminiSchemaNode(elemMap, defs, depth, active, warnings)
					} else {
						arr[i] = deepCloneSchemaValue(elem)
					}
				}
				out[k] = arr
			} else {
				out[k] = deepCloneSchemaValue(v)
			}

		default:
			out[k] = deepCloneSchemaValue(v)
		}
	}
	return out
}

func extractTwoElementNullableBranch(branches []any) (map[string]any, bool) {
	b0, ok0 := branches[0].(map[string]any)
	b1, ok1 := branches[1].(map[string]any)
	if !ok0 || !ok1 {
		return nil, false
	}
	isNull0 := isNullSchemaBranch(b0)
	isNull1 := isNullSchemaBranch(b1)
	if isNull0 && !isNull1 {
		return b1, true
	}
	if isNull1 && !isNull0 {
		return b0, true
	}
	return nil, false
}

func isNullSchemaBranch(m map[string]any) bool {
	t, _ := m["type"].(string)
	return t == "null" && len(m) == 1
}

func toStringSlice(v any) ([]string, bool) {
	switch s := v.(type) {
	case []string:
		return s, true
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			str, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, str)
		}
		return out, true
	default:
		return nil, false
	}
}

func splitNullableTypeArray(types []string) (string, bool) {
	if types[0] == "null" && types[1] != "null" {
		return types[1], true
	}
	if types[1] == "null" && types[0] != "null" {
		return types[0], true
	}
	return "", false
}

func validateAndNormalizeOpenAIStrict(node map[string]any, defs map[string]map[string]any, depth int) bool {
	if node == nil {
		return false
	}
	if depth > MaxGeminiSchemaRefDepth {
		return false
	}
	if node["patternProperties"] != nil {
		return false
	}
	if ref, ok := node["$ref"].(string); ok && ref != "" {
		_, target, found := resolveLocalRef(ref, defs)
		if !found {
			return false
		}
		return validateAndNormalizeOpenAIStrict(target, defs, depth+1)
	}

	// Validate any local $defs / definitions entries referenced by the schema.
	if depth == 0 {
		for _, key := range []string{"$defs", "definitions"} {
			if rawDefs, ok := node[key].(map[string]any); ok {
				for _, defVal := range rawDefs {
					if defMap, ok := defVal.(map[string]any); ok {
						if !validateAndNormalizeOpenAIStrict(defMap, defs, depth+1) {
							return false
						}
					}
				}
			}
		}
	}

	isObject := node["type"] == "object" || node["properties"] != nil
	if typeArr, ok := toStringSlice(node["type"]); ok && slices.Contains(typeArr, "object") {
		isObject = true
	}
	if isObject {
		switch ap := node["additionalProperties"].(type) {
		case nil:
			// Missing additionalProperties on a closed object with explicit properties can be safely set to false.
			if node["properties"] == nil {
				return false
			}
			node["additionalProperties"] = false
		case bool:
			if ap {
				return false
			}
		default:
			// Schema-typed map additionalProperties is incompatible with OpenAI strict mode.
			return false
		}

		props, _ := node["properties"].(map[string]any)
		reqSet := map[string]bool{}
		if reqList, ok := toStringSlice(node["required"]); ok {
			for _, r := range reqList {
				reqSet[r] = true
			}
		} else if len(props) > 0 {
			return false
		}
		for propName, propVal := range props {
			if !reqSet[propName] {
				return false
			}
			if propMap, ok := propVal.(map[string]any); ok {
				if !validateAndNormalizeOpenAIStrict(propMap, defs, depth+1) {
					return false
				}
			}
		}
	}

	if items, ok := node["items"].(map[string]any); ok {
		if !validateAndNormalizeOpenAIStrict(items, defs, depth+1) {
			return false
		}
	}
	for _, comb := range []string{"anyOf", "oneOf", "allOf"} {
		if list, ok := node[comb].([]any); ok {
			for _, elem := range list {
				if elemMap, ok := elem.(map[string]any); ok {
					if !validateAndNormalizeOpenAIStrict(elemMap, defs, depth+1) {
						return false
					}
				}
			}
		}
	}
	return true
}

func deepCloneSchemaMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCloneSchemaValue(v)
	}
	return out
}

func deepCloneSchemaValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return deepCloneSchemaMap(val)
	case []any:
		cp := make([]any, len(val))
		for i, elem := range val {
			cp[i] = deepCloneSchemaValue(elem)
		}
		return cp
	default:
		return val
	}
}
