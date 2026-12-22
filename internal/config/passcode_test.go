package config

import "testing"

func TestValidPasscode(t *testing.T) {
	valid := []int{1, 20202021, 99999998, 12345679}
	for _, p := range valid {
		if !ValidPasscode(p) {
			t.Errorf("%d should be valid", p)
		}
	}
	invalid := []int{-1, 0, 11111111, 22222222, 12345678, 87654321, 99999999, 100000000}
	for _, p := range invalid {
		if ValidPasscode(p) {
			t.Errorf("%d should be invalid", p)
		}
	}
}

func TestGeneratePasscode(t *testing.T) {
	seen := map[int]bool{}
	for i := 0; i < 2000; i++ {
		p := GeneratePasscode()
		if !ValidPasscode(p) {
			t.Fatalf("generated invalid passcode %d", p)
		}
		if len(PasscodeString(p)) != 8 {
			t.Fatalf("passcode %d does not format to 8 digits", p)
		}
		seen[p] = true
	}
	if len(seen) < 1990 {
		t.Fatalf("only %d unique passcodes in 2000 draws", len(seen))
	}
}
