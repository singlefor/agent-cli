package app

import (
	"strings"
	"testing"
)

func TestBuildDiffShowsChangedLines(t *testing.T) {
	diff := BuildDiff([]byte("first\nbefore\nlast\n"), []byte("first\nafter\nlast\n"), "note.txt", true, false, false)
	for _, expected := range []string{"--- a/note.txt", "+++ b/note.txt", "-before", "+after", " first"} {
		if !strings.Contains(diff, expected) {
			t.Fatalf("diff does not contain %q:\n%s", expected, diff)
		}
	}
}

func TestApprovalPromptOmitsBinaryDiff(t *testing.T) {
	original := "text\n"
	target := "text\x1b[31mred\n"
	diff := BuildDiff([]byte(original), []byte(target), "note.txt", true, false, false)
	if !strings.Contains(diff, "Diff omitted") {
		t.Fatalf("control-heavy target was rendered:\n%s", diff)
	}
}
