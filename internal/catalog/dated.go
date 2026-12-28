package catalog

import "strings"

// UndatedModel returns the name of the model that id is a dated version of, such
// as model-max for model-max-0902, model-max-20260902 and model-max-2026-09-02.
// A number that is no date, such as 4096, is part of the name.
func UndatedModel(id string) (string, bool) {
	m := datedVersionRe.FindStringSubmatch(id)
	if m == nil || m[1] == "" {
		return "", false
	}
	month, day := m[2]+m[4], m[3]+m[5] // one of the two forms matched
	if month < "01" || month > "12" || day < "01" || day > "31" {
		return "", false
	}
	return m[1], true
}

// IsDatedVersion reports whether id is a dated version of model.
func IsDatedVersion(id, model string) bool {
	undated, ok := UndatedModel(strings.TrimSpace(id))
	return ok && undated == strings.TrimSpace(model)
}
