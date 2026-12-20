package protocol_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"agent-cli/internal/protocol"
)

func TestUnknownKeysRedactedBeforeLengthLimit(t *testing.T) {
	secret := "SECRET-ABCDEFGHIJ"
	redactor := protocol.NewRedactor([]string{secret})
	unknownKey := strings.Repeat("k", 120) + secret
	cases := []struct {
		name string
		tool string
		args map[string]any
	}{
		{
			name: "read_file",
			tool: protocol.ToolReadFile,
			args: map[string]any{"path": "note.txt", unknownKey: true},
		},
		{
			name: "write_file",
			tool: protocol.ToolWriteFile,
			args: map[string]any{"path": "note.txt", "content": "after\n", unknownKey: true},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			raw, err := json.Marshal(testCase.args)
			if err != nil {
				t.Fatalf("encode arguments: %v", err)
			}
			sanitized := protocol.SanitizeToolArgumentsWithRedactor(testCase.tool, raw, redactor)
			if bytes.Contains(sanitized, []byte(secret)) || bytes.Contains(sanitized, []byte(secret[:8])) {
				t.Fatalf("sanitized arguments leaked the truncation-boundary secret: %s", sanitized)
			}
		})
	}
}
