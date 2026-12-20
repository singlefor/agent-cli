package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-cli/internal/policy"
	"agent-cli/internal/protocol"
	"agent-cli/internal/providers"
	"agent-cli/internal/runtime"
)

type cliApprover struct{}

func (cliApprover) Approve(context.Context, runtime.ApprovalRequest) (runtime.ApprovalDecision, error) {
	return runtime.ApprovalDecision{
		Approved:  true,
		ExpiresAt: time.Now().Add(time.Minute),
	}, nil
}

func TestVersionFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{"--version"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || stdout.String() != "agent-cli v0.1.0\n" || stderr.Len() != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestCLIApprovedRunUsesExplicitStdinApproval(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	home := filepath.Join(root, "state")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "note.txt"), []byte("before\n"), 0o600); err != nil {
		t.Fatalf("write note: %v", err)
	}
	script := map[string]any{
		"steps": []any{
			map[string]any{"tool_calls": []any{
				map[string]any{"id": "call_read", "name": "read_file", "arguments": map[string]any{"path": "note.txt"}},
			}},
			map[string]any{"tool_calls": []any{
				map[string]any{"id": "call_write", "name": "write_file", "arguments": map[string]any{
					"path":    "note.txt",
					"content": "after\n",
				}},
			}},
			map[string]any{"content": "Updated note.txt."},
		},
	}
	scriptBytes, err := json.Marshal(script)
	if err != nil {
		t.Fatalf("encode script: %v", err)
	}
	scriptPath := filepath.Join(root, "script.json")
	if err := os.WriteFile(scriptPath, scriptBytes, 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	t.Setenv("AGENT_CLI_HOME", home)
	t.Setenv("AGENT_CLI_MOCK_SCRIPT", scriptPath)
	t.Setenv("AGENT_CLI_OPENAI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	var stdout, stderr bytes.Buffer
	code := runCLI(
		context.Background(),
		[]string{
			"run",
			"--workspace", workspace,
			"--mode", "act",
			"--provider", "mock",
			"--model", "mock-v1",
			"Update note.txt",
		},
		strings.NewReader("y\n"),
		&stdout,
		&stderr,
	)
	if code != 0 {
		t.Fatalf("exit code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if stdout.String() != "Updated note.txt.\n" {
		t.Fatalf("stdout=%q", stdout.String())
	}
	content, err := os.ReadFile(filepath.Join(workspace, "note.txt"))
	if err != nil {
		t.Fatalf("read note: %v", err)
	}
	if string(content) != "after\n" {
		t.Fatalf("note content=%q", string(content))
	}
	for _, expected := range []string{
		"One-time write approval required",
		"--- a/note.txt",
		"+++ b/note.txt",
		"-before",
		"+after",
		`"kind":"user_approved"`,
		`"kind":"tool_prepared"`,
		`"kind":"tool_settled"`,
		`"kind":"run_finished"`,
	} {
		if !strings.Contains(stderr.String(), expected) {
			t.Fatalf("stderr does not contain %q:\n%s", expected, stderr.String())
		}
	}
}

func TestCLINonInteractiveWriteDenied(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	home := filepath.Join(root, "state")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "note.txt"), []byte("before\n"), 0o600); err != nil {
		t.Fatalf("write note: %v", err)
	}
	script := `{"steps":[{"tool_calls":[{"id":"call_write","name":"write_file","arguments":{"path":"note.txt","content":"after\n"}}]}]}`
	scriptPath := filepath.Join(root, "script.json")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	t.Setenv("AGENT_CLI_HOME", home)
	t.Setenv("AGENT_CLI_MOCK_SCRIPT", scriptPath)
	t.Setenv("AGENT_CLI_OPENAI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	var stdout, stderr bytes.Buffer
	code := runCLI(
		context.Background(),
		[]string{"run", "--workspace", workspace, "--mode", "act", "--non-interactive", "Update note.txt"},
		strings.NewReader(""),
		&stdout,
		&stderr,
	)
	if code != 3 {
		t.Fatalf("exit code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "approval_unavailable") {
		t.Fatalf("stderr=%q", stderr.String())
	}
	content, err := os.ReadFile(filepath.Join(workspace, "note.txt"))
	if err != nil {
		t.Fatalf("read note: %v", err)
	}
	if string(content) != "before\n" {
		t.Fatalf("note content changed to %q", string(content))
	}
}

func TestCLIResumeReportsAppliedWriteWithoutReplay(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	home := filepath.Join(root, "state")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	notePath := filepath.Join(workspace, "note.txt")
	if err := os.WriteFile(notePath, []byte("before\n"), 0o600); err != nil {
		t.Fatalf("write note: %v", err)
	}
	t.Setenv("AGENT_CLI_HOME", home)
	t.Setenv("AGENT_CLI_OPENAI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	arguments, err := json.Marshal(map[string]any{"path": "note.txt", "content": "after\n"})
	if err != nil {
		t.Fatalf("encode arguments: %v", err)
	}
	provider, err := providers.NewScript([]protocol.CompletionResponse{{
		ToolCalls: []protocol.ToolCall{{
			ID:        "call_write",
			Name:      protocol.ToolWriteFile,
			Arguments: arguments,
		}},
	}})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	rt, err := runtime.New(runtime.Options{
		Home:     home,
		Approver: cliApprover{},
		Redactor: protocol.NewRedactor(nil),
		Hooks: runtime.Hooks{
			AfterToolRenamed: func() error { return runtime.ErrSimulatedCrash },
		},
	})
	if err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	crashed, err := rt.Run(context.Background(), runtime.RunSpec{
		WorkspaceDir: workspace,
		Mode:         policy.ModeAct,
		Task:         "Update note.txt",
		Provider:     provider,
		ProviderName: "mock",
		Model:        "mock-v1",
	})
	if !errors.Is(err, runtime.ErrSimulatedCrash) {
		t.Fatalf("crash error = %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLI(
		context.Background(),
		[]string{"resume", crashed.SessionID, "--non-interactive"},
		strings.NewReader(""),
		&stdout,
		&stderr,
	)
	if code != runtime.ExitCodeNeedsAttention {
		t.Fatalf("resume exit code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("unexpected resume stdout=%q", stdout.String())
	}
	for _, expected := range []string{
		"applied_without_receipt:",
		`"kind":"recovery_recorded"`,
		`"state":"applied_without_receipt"`,
		`"kind":"run_finished"`,
	} {
		if !strings.Contains(stderr.String(), expected) {
			t.Fatalf("resume stderr does not contain %q:\n%s", expected, stderr.String())
		}
	}
	content, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatalf("read note: %v", err)
	}
	if string(content) != "after\n" {
		t.Fatalf("resume changed note to %q", string(content))
	}
	sessionBytes, err := os.ReadFile(filepath.Join(home, "sessions", crashed.SessionID+".jsonl"))
	if err != nil {
		t.Fatalf("read session: %v", err)
	}
	if strings.Contains(string(sessionBytes), `"kind":"tool_settled"`) {
		t.Fatalf("resume produced a normal tool_settled receipt")
	}
}
