package generator

import (
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

func TestTierClientPlatformLimiterCopyLocks(t *testing.T) {
	t.Parallel()

	for _, authType := range []string{"bearer_token", "session_handshake"} {
		t.Run(authType, func(t *testing.T) {
			apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "golden", "fixtures", "tier-routing-api.yaml"))
			require.NoError(t, err)
			if authType == "session_handshake" {
				sessionSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "session-handshake.yaml"))
				require.NoError(t, err)
				apiSpec.Auth = sessionSpec.Auth
			}
			outputDir := t.TempDir()
			require.NoError(t, New(apiSpec, outputDir).Generate())

			requireGeneratedCompiles(t, outputDir)
			runGoCommandRequired(t, outputDir, "vet", "./internal/client/")

			body := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
			require.Regexp(t, `platformLimiterMu\s+\*sync\.Mutex`, body)
			require.Contains(t, body, "platformLimiterMu: &sync.Mutex{}")
			require.Contains(t, body, "if c.platformLimiterMu == nil {")
		})
	}
}
