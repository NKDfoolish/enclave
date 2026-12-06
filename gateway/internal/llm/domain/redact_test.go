package domain

import "testing"

func TestRedactPII(t *testing.T) {
	tests := []struct {
		name, in, want string
		count          int
	}{
		{"email", "Write to an.nguyen@example.com today.", "Write to [EMAIL] today.", 1},
		{"card that passes Luhn", "Card 4111 1111 1111 1111 was charged.", "Card [CARD_NUMBER] was charged.", 1},
		{"long number that fails Luhn", "Order 4111 1111 1111 1112 shipped.", "Order 4111 1111 1111 1112 shipped.", 0},
		{"Vietnamese mobile", "Call 0912 345 678 or 0912345678.", "Call [PHONE] or [PHONE].", 2},
		{"international phone", "Office: +84 28 3822 1234.", "Office: [PHONE].", 1},
		{"citizen ID", "CCCD 001203004567 issued 2021.", "CCCD [ID_NUMBER] issued 2021.", 1},
		{"US SSN", "SSN 123-45-6789.", "SSN [ID_NUMBER].", 1},
		{"amounts and dates stay", "Pay 12000000 VND by 2026-12-06, refund 14 days.", "Pay 12000000 VND by 2026-12-06, refund 14 days.", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, count := RedactPII(tt.in)
			if got != tt.want || count != tt.count {
				t.Fatalf("RedactPII(%q) = %q, %d; want %q, %d", tt.in, got, count, tt.want, tt.count)
			}
		})
	}
}

func TestRedactMessagesLeavesTheOriginalUnchanged(t *testing.T) {
	original := []Message{{Role: RoleUser, Content: "Mail me at a@b.io"}}
	redacted, count := RedactMessages(original)
	if count != 1 || redacted[0].Content != "Mail me at [EMAIL]" || original[0].Content != "Mail me at a@b.io" {
		t.Fatalf("redacted %v (%d), original %v", redacted, count, original)
	}
}
