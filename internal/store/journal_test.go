package store

import (
	"strings"
	"testing"

	"agent-cli/internal/protocol"
)

func TestOpenJournalRejectsConcurrentWriter(t *testing.T) {
	home := t.TempDir()
	journal, err := CreateJournal(home, protocol.NewRedactor(nil))
	if err != nil {
		t.Fatalf("create journal: %v", err)
	}
	if _, err := journal.Append("run_test", protocol.EventRunStarted, "ctx_test", protocol.RunStartedPayload{
		Trigger: "test",
		Mode:    "plan",
	}); err != nil {
		t.Fatalf("append event: %v", err)
	}
	sessionID := journal.SessionID()
	if err := journal.Close(); err != nil {
		t.Fatalf("close journal: %v", err)
	}

	first, err := OpenJournal(home, sessionID, protocol.NewRedactor(nil))
	if err != nil {
		t.Fatalf("open journal first time: %v", err)
	}
	if _, err := OpenJournal(home, sessionID, protocol.NewRedactor(nil)); err == nil ||
		!strings.Contains(err.Error(), "already in use") {
		_ = first.Close()
		t.Fatalf("concurrent open error = %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first journal: %v", err)
	}
	reopened, err := OpenJournal(home, sessionID, protocol.NewRedactor(nil))
	if err != nil {
		t.Fatalf("reopen after close: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close reopened journal: %v", err)
	}
}

func TestOpenJournalForResumeLocksBeforeSnapshot(t *testing.T) {
	home := t.TempDir()
	journal, err := CreateJournal(home, protocol.NewRedactor(nil))
	if err != nil {
		t.Fatalf("create journal: %v", err)
	}
	if _, err := journal.Append("run_test", protocol.EventRunStarted, "ctx_test", protocol.RunStartedPayload{
		Trigger: "test",
		Mode:    "plan",
	}); err != nil {
		t.Fatalf("append run_started: %v", err)
	}
	if _, err := journal.Append("run_test", protocol.EventRunFinished, "ctx_test", protocol.RunFinishedPayload{
		Status: "completed",
	}); err != nil {
		t.Fatalf("append run_finished: %v", err)
	}
	sessionID := journal.SessionID()
	if err := journal.Close(); err != nil {
		t.Fatalf("close journal: %v", err)
	}

	locked, state, err := OpenJournalForResume(home, sessionID, protocol.NewRedactor(nil))
	if err != nil {
		t.Fatalf("open journal for resume: %v", err)
	}
	defer locked.Close()
	if state.Runs["run_test"] == nil || state.Runs["run_test"].Status != "completed" {
		t.Fatalf("resume snapshot state = %+v", state)
	}
	if _, _, err := OpenJournalForResume(home, sessionID, protocol.NewRedactor(nil)); err == nil ||
		!strings.Contains(err.Error(), "already in use") {
		t.Fatalf("concurrent resume open error = %v", err)
	}
}
