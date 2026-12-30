// Package envyaml reads Tollarch configuration and plugin manifests.
package envyaml

import (
	"fmt"
	"os"
	"regexp"

	"gopkg.in/yaml.v3"
)

var template = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)
var name = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Unmarshal preserves existing ${VAR:-default} templates. A tagged scalar
// !env VAR reads a required literal string after YAML parsing, so secrets
// containing quotes, newlines or other YAML syntax keep their exact value.
func Unmarshal(data []byte, out any) error {
	expanded := template.ReplaceAllStringFunc(string(data), func(s string) string {
		match := template.FindStringSubmatch(s)
		if value := os.Getenv(match[1]); value != "" {
			return value
		}
		return match[3]
	})
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(expanded), &doc); err != nil {
		return err
	}
	if err := resolve(&doc); err != nil {
		return err
	}
	return doc.Decode(out)
}

func resolve(node *yaml.Node) error {
	if node.Tag == "!env" || node.Tag == "!env-optional" {
		if node.Kind != yaml.ScalarNode || !name.MatchString(node.Value) {
			return fmt.Errorf("line %d: %s requires an environment variable name", node.Line, node.Tag)
		}
		value := os.Getenv(node.Value)
		if value == "" && node.Tag == "!env" {
			return fmt.Errorf("line %d: %s is required", node.Line, node.Value)
		}
		node.Tag, node.Value = "!!str", value
	}
	for _, child := range node.Content {
		if err := resolve(child); err != nil {
			return err
		}
	}
	return nil
}
