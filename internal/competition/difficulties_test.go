package competition

import "testing"

func TestFixedDifficultyValidation(t *testing.T) {
	s, ctx := setup(t)
	x := draft()
	x.Questions[0].Difficulty = "HARD+1"
	saved := saveDraft(t, s, ctx, x)
	if saved.Questions[0].Difficulty != "HARD+1" {
		t.Fatal(saved.Questions[0].Difficulty)
	}
	x = draft()
	x.Questions[0].Difficulty = "UNKNOWN"
	if _, err := s.Save(ctx, "admin", x); err == nil {
		t.Fatal("unknown difficulty accepted")
	}
}

func TestSubtaskDifficulty(t *testing.T) {
	s, ctx := setup(t)
	x := draft()
	x.Questions[0].Subtasks[0].Difficulty = "MEDIUM-1"
	x = saveDraft(t, s, ctx, x)
	if got := x.Questions[0].Subtasks[0].Difficulty; got != "MEDIUM-1" {
		t.Fatalf("saved subtask difficulty = %q", got)
	}

	x.Questions[0].Subtasks[0].Difficulty = "UNKNOWN"
	if _, err := s.Save(ctx, "admin", x); err == nil {
		t.Fatal("unknown subtask difficulty accepted")
	}

	x.Questions[0].Subtasks[0].Difficulty = ""
	x = saveDraft(t, s, ctx, x)
	if got := x.Questions[0].Subtasks[0].Difficulty; got != "" {
		t.Fatalf("cleared subtask difficulty = %q", got)
	}
}
