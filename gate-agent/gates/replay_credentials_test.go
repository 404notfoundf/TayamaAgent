package gate

import (
	"strings"
	"testing"
)

func TestReplayCredentialScanSkipsTestFixturesButKeepsHighConfidenceSecrets(t *testing.T) {
	for _, test := range []struct {
		name    string
		label   string
		body    string
		wantErr bool
	}{
		{
			name:  "test fixture placeholder",
			label: "services/example_test.go",
			body:  `const testSigningSecret = "0123456789abcdef0123456789abcdef"`,
		},
		{
			name:    "token in test fixture",
			label:   "services/example_test.go",
			body:    "api_key=sk-0123456789abcdef0123456789abcdef",
			wantErr: true,
		},
		{
			name:    "plaintext in production config",
			label:   "config/app.yml",
			body:    "api_key=plainvalue",
			wantErr: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := scanReplayCredentialStream(strings.NewReader(test.body), test.label, 4096, 1024)
			if test.wantErr && err == nil {
				t.Fatal("expected replay credential rejection")
			}
			if !test.wantErr && err != nil {
				t.Fatalf("unexpected replay credential rejection: %v", err)
			}
		})
	}
}
