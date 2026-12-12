package domain

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestArgsHash(t *testing.T) {
	// The agent service pins the same value (agent/tests/test_actions.py): change both or neither.
	got := hex.EncodeToString(ArgsHash(ActionSaveDraft, DraftArgs{Title: "Reply", Content: "Hello"}))
	const want = "0968b04dafdfa5409540398ea639910dc1a9421d865a26ef2b5181da0d2c33c5"
	if got != want {
		t.Fatalf("ArgsHash = %s, want %s", got, want)
	}

	t.Run("field boundaries matter", func(t *testing.T) {
		a := ArgsHash(ActionSaveDraft, DraftArgs{Title: "ab", Content: "c"})
		b := ArgsHash(ActionSaveDraft, DraftArgs{Title: "a", Content: "bc"})
		if hex.EncodeToString(a) == hex.EncodeToString(b) {
			t.Fatal("moving a character between fields must change the hash")
		}
	})
}

func TestDraftDocumentID(t *testing.T) {
	task := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	// Pinned: a changed namespace or name format would orphan every saved draft's replay.
	if got := DraftDocumentID(task, "a1").String(); got != "b05a5e07-70f7-5f04-bf32-1f966969e441" {
		t.Fatalf("DraftDocumentID = %s", got)
	}
	if DraftDocumentID(task, "a1") == DraftDocumentID(task, "a2") {
		t.Fatal("different actions must give different IDs")
	}
}

func TestCleanGoal(t *testing.T) {
	for name, goal := range map[string]string{"empty": "", "blank": "  \n", "too long": strings.Repeat("x", 2001)} {
		t.Run(name, func(t *testing.T) {
			if _, err := CleanGoal(goal); err == nil {
				t.Fatal("want an error")
			}
		})
	}
	if got, err := CleanGoal("  find it "); err != nil || got != "find it" {
		t.Fatalf("CleanGoal = %q, %v", got, err)
	}
}
