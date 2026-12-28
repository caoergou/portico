package catalog

import "testing"

func TestUndatedModel(t *testing.T) {
	for id, want := range map[string]string{
		"model-max-0902": "model-max", "model-max-20260902": "model-max", "model-max-2026-09-02": "model-max",
		"org/model-0131": "org/model", "model-max": "", "model-4096": "", "model-1332": "", "model-0012": "", "model-20261301": "", "0902": "", "-0902": "", "model-max-0902-preview": "",
	} {
		if got, ok := UndatedModel(id); got != want || ok != (want != "") {
			t.Errorf("UndatedModel(%q) = %q %t, want %q", id, got, ok, want)
		}
	}
	if !IsDatedVersion("model-max-0902", "model-max") || IsDatedVersion("model-max-0902", "model") {
		t.Error("a dated version belongs to the same name without its date only")
	}
}
