package envyaml

import "testing"

func TestRequiredLiteral(t *testing.T) {
	var target struct{ Values []string }
	const secret = "x\": [true]\nextra: abc # &alias ${UNCHANGED}"
	t.Setenv("APP_LITERAL", secret)
	if err := Unmarshal([]byte("values: [!env APP_LITERAL]"), &target); err != nil || len(target.Values) != 1 || target.Values[0] != secret {
		t.Fatalf("required scalar did not survive parsing: %v", err)
	}
	t.Setenv("APP_LITERAL", "")
	if err := Unmarshal([]byte("values: [!env APP_LITERAL]"), &target); err == nil {
		t.Fatal("empty required variable accepted")
	}
}
