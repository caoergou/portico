package guardrails

import (
	"regexp/syntax"
	"unicode/utf8"
)

const (
	// PublicDemoMaxCustomPatterns 限制公开演示模式下的自定义护栏正则条数。
	PublicDemoMaxCustomPatterns = 20
	// PublicDemoMaxPatternLength 限制单条自定义正则的最大字符数。
	PublicDemoMaxPatternLength = 256
	// PublicDemoMaxRepeatDepth 限制重复量词的最大嵌套深度（1 表示不允许重复内再嵌套重复）。
	PublicDemoMaxRepeatDepth = 1
	// PublicDemoMaxRepeatCost 限制单条正则的预估 NFA 展开规模，防止编译阶段内存放大。
	PublicDemoMaxRepeatCost = 1000
)

// ValidatePublicDemoPatterns 在公开演示模式下校验自定义护栏正则的数量、长度与嵌套重复复杂度。
// 必须在 regexp.Compile 之前调用，避免恶意嵌套重复在编译期消耗大量 CPU 与内存。
func ValidatePublicDemoPatterns(patterns []string) error {
	if len(patterns) > PublicDemoMaxCustomPatterns {
		return ErrInvalidPattern
	}
	for _, expr := range patterns {
		if expr == "" || utf8.RuneCountInString(expr) > PublicDemoMaxPatternLength || len(expr) > PublicDemoMaxPatternLength*4 {
			return ErrInvalidPattern
		}
		re, err := syntax.Parse(expr, syntax.Perl)
		if err != nil {
			return ErrInvalidPattern
		}
		if _, ok := checkPatternComplexity(re, 0); !ok {
			return ErrInvalidPattern
		}
	}
	return nil
}

func checkPatternComplexity(re *syntax.Regexp, repeatDepth int) (int, bool) {
	if re == nil {
		return 0, true
	}
	switch re.Op {
	case syntax.OpRepeat:
		repeatDepth++
		if repeatDepth > PublicDemoMaxRepeatDepth {
			return 0, false
		}
		subCost := 1
		if len(re.Sub) > 0 {
			var ok bool
			subCost, ok = checkPatternComplexity(re.Sub[0], repeatDepth)
			if !ok {
				return 0, false
			}
			if subCost < 1 {
				subCost = 1
			}
		}
		factor := re.Max
		if factor < 0 {
			factor = re.Min + 1
		}
		if factor < 1 {
			factor = 1
		}
		if factor > PublicDemoMaxRepeatCost || subCost > PublicDemoMaxRepeatCost/factor {
			return 0, false
		}
		cost := subCost * factor
		if cost > PublicDemoMaxRepeatCost {
			return 0, false
		}
		return cost, true
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest:
		repeatDepth++
		if repeatDepth > PublicDemoMaxRepeatDepth {
			return 0, false
		}
		subCost := 1
		if len(re.Sub) > 0 {
			var ok bool
			subCost, ok = checkPatternComplexity(re.Sub[0], repeatDepth)
			if !ok {
				return 0, false
			}
		}
		cost := subCost + 1
		if cost > PublicDemoMaxRepeatCost {
			return 0, false
		}
		return cost, true
	case syntax.OpCapture:
		if len(re.Sub) == 0 {
			return 1, true
		}
		return checkPatternComplexity(re.Sub[0], repeatDepth)
	case syntax.OpConcat, syntax.OpAlternate:
		total := 0
		for _, sub := range re.Sub {
			c, ok := checkPatternComplexity(sub, repeatDepth)
			if !ok {
				return 0, false
			}
			total += c
			if total > PublicDemoMaxRepeatCost {
				return 0, false
			}
		}
		if total < 1 {
			total = 1
		}
		return total, true
	default:
		return 1, true
	}
}
