package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTokenTTL(t *testing.T) {
	tests := []struct {
		name    string
		days    int
		want    time.Duration
		wantErr bool
	}{
		{"zero uses the default", 0, DefaultTokenTTL, false},
		{"one day", 1, 24 * time.Hour, false},
		{"the maximum", 90, MaxTokenTTL, false},
		{"over the maximum", 91, 0, true},
		{"negative", -1, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := TokenTTL(tt.days)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidInput) {
					t.Fatalf("err = %v, want ErrInvalidInput", err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("TokenTTL(%d) = %v, %v; want %v", tt.days, got, err, tt.want)
			}
		})
	}
}

func TestCleanName(t *testing.T) {
	if got, err := CleanName("  Claude Desktop  "); err != nil || got != "Claude Desktop" {
		t.Fatalf("CleanName = %q, %v", got, err)
	}
	for _, name := range []string{"", "   ", strings.Repeat("é", 101)} {
		if _, err := CleanName(name); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("CleanName(%q) err = %v, want ErrInvalidInput", name, err)
		}
	}
}

func TestHasTokenPrefix(t *testing.T) {
	tests := map[string]bool{
		TokenPrefix + "ABC":         true,
		TokenPrefix:                 false,
		"enclave-dev-gateway-token": false,
		"eyJhbGciOiJFZERTQSJ9.x.y":  false,
	}
	for secret, want := range tests {
		if got := HasTokenPrefix(secret); got != want {
			t.Errorf("HasTokenPrefix(%q) = %v, want %v", secret, got, want)
		}
	}
}
