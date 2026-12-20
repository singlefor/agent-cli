package protocol_test

import (
	"bytes"
	"strings"
	"testing"

	"agent-cli/internal/protocol"
)

func TestRedactorMarkerDoesNotContainShortSecrets(t *testing.T) {
	secrets := []string{"RED", "*", "D", "a"}
	redactor := protocol.NewRedactor(secrets)
	marker := redactor.Marker()
	if marker == "" {
		t.Fatalf("redactor produced an empty marker")
	}
	for _, secret := range secrets {
		if strings.Contains(marker, secret) {
			t.Fatalf("marker %q contains secret %q", marker, secret)
		}
	}
	output := redactor.String("prefix RED * D a suffix")
	for _, secret := range secrets {
		if strings.Contains(output, secret) {
			t.Fatalf("redacted output %q contains secret %q", output, secret)
		}
	}
	data := []byte("prefix RED * D a suffix")
	masked, changed := redactor.PreserveLength(data)
	if !changed || len(masked) != len(data) {
		t.Fatalf("preserved-length redaction changed=%v len=%d want=%d", changed, len(masked), len(data))
	}
	for _, secret := range secrets {
		if bytes.Contains(masked, []byte(secret)) {
			t.Fatalf("preserved-length output %q contains secret %q", masked, secret)
		}
	}
}
