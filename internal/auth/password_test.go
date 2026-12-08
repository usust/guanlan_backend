package auth

import (
	"strings"
	"testing"
)

func TestRegistrationPasswordPolicy(t *testing.T) {
	personalInfo := []string{"orchid.927", "林澜", "观澜大学"}
	for _, tc := range []struct {
		name, password string
		want           error
	}{
		{"below minimum", "vQ7!jR2", ErrPasswordTooShort},
		{"minimum", "vQ7!jR2z", nil},
		{"seven characters including emoji", "🌿Q7!jR2", ErrPasswordTooShort},
		{"eight characters including emoji reach composition check", "🌿Q7!JR2P", ErrPasswordComposition},
		{"maximum", strings.Repeat("杉", 39) + "vQ7!jR2zX4$", nil},
		{"over maximum", strings.Repeat("杉", 43), ErrPasswordTooLong},
		{"common with suffix", "Password123!", ErrWeakPassword},
		{"missing digit", "vQx!jRzp", ErrPasswordComposition},
		{"missing lowercase", "VQ7!JR2P", ErrPasswordComposition},
		{"missing uppercase", "vq7!jr2p", ErrPasswordComposition},
		{"keyboard sequence", "Qwerty123", ErrWeakPassword},
		{"repeated", "Ab3Ab3Ab3Ab3", ErrWeakPassword},
		{"repeated Unicode", strings.Repeat("密Ab3", 4), ErrWeakPassword},
		{"padded", "   Ab12345678   ", ErrWeakPassword},
		{"username", "Orchid.927!", ErrWeakPassword},
		{"organization", "观澜大学Ab3!", ErrWeakPassword},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := checkRegistrationPassword(tc.password, personalInfo); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
