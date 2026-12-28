package guardrails

import (
	"errors"
	"strings"
	"testing"
)

func TestValidatePublicDemoPatterns(t *testing.T) {
	// 正常模式：允许最多 20 条、单条 <= 256 字符、无嵌套重复的规则。
	valid := []string{
		`sk-[A-Za-z0-9]{20,64}`,
		`ACME_[0-9]+_[A-Z]+`,
		`(?:secret|token)=[a-z0-9_-]{8,32}`,
		strings.Repeat("a", PublicDemoMaxPatternLength),
	}
	if err := ValidatePublicDemoPatterns(valid); err != nil {
		t.Fatalf("valid patterns rejected: %v", err)
	}

	// 超过 20 条规则必须拒绝。
	many := make([]string, PublicDemoMaxCustomPatterns+1)
	for i := range many {
		many[i] = `secret_[0-9]+`
	}
	if err := ValidatePublicDemoPatterns(many); !errors.Is(err, ErrInvalidPattern) {
		t.Errorf("21 patterns: err = %v, want ErrInvalidPattern", err)
	}

	// 超过 256 字符必须拒绝。
	if err := ValidatePublicDemoPatterns([]string{strings.Repeat("a", PublicDemoMaxPatternLength+1)}); !errors.Is(err, ErrInvalidPattern) {
		t.Errorf("257-char pattern: err = %v, want ErrInvalidPattern", err)
	}

	// 重复嵌套与大展开量词必须在编译前拒绝。
	for _, bad := range []string{
		`(a+)+`,
		`(a*)*`,
		`(a?)+`,
		`(a{50}){50}`,
		`(a{1000}){1000}`,
		`((a{10}){10}){10}`,
		`a{600}a{600}`,
		``,
	} {
		if err := ValidatePublicDemoPatterns([]string{bad}); !errors.Is(err, ErrInvalidPattern) {
			t.Errorf("pattern %q: err = %v, want ErrInvalidPattern", bad, err)
		}
	}

	// 普通安装的 Policy.Validate 保持不变，仍允许 21 条与嵌套重复。
	pol := Policy{
		Action:         ActionRedactRestore,
		EnableSecrets:  true,
		CustomPatterns: append(many, `(a+)+`),
	}
	if err := pol.Validate(); err != nil {
		t.Fatalf("normal Policy.Validate changed: %v", err)
	}
}
