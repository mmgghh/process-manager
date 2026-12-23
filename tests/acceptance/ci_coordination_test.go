package acceptance

import "testing"

func TestAcceptanceRunIDValidation(t *testing.T) {
	for _, valid := range []string{"ci-20261223-1234-99", "run_1.2", "A"} {
		if !validAcceptanceRunID(valid) {
			t.Errorf("validAcceptanceRunID(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "-leading", ".hidden", "has space", "has\nnewline", "slash/id", "quote\"id"} {
		if validAcceptanceRunID(invalid) {
			t.Errorf("validAcceptanceRunID(%q) = true, want false", invalid)
		}
	}
}
