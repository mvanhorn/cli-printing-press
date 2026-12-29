//go:build !windows

package cartridge

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocalFilesSkipsNamedPipes(t *testing.T) {
	tmp := isolateEnv(t)
	notePath := filepath.Join(tmp, "note.md")
	require.NoError(t, os.WriteFile(notePath, []byte("# Note\nok\n"), 0o600))
	pipePath := filepath.Join(tmp, "pipe.md")
	require.NoError(t, syscall.Mkfifo(pipePath, 0o600))
	// A symlink to a pipe must be skipped too.
	require.NoError(t, os.Symlink(pipePath, filepath.Join(tmp, "link.md")))

	type result struct {
		data any
		err  error
	}
	done := make(chan result, 1)
	go func() {
		data, err := executeLocalFiles(CommandSpec{Driver: DriverLocalFiles, Glob: filepath.Join(tmp, "*.md")}, nil, RunOptions{})
		done <- result{data, err}
	}()

	select {
	case got := <-done:
		require.NoError(t, got.err)
		rows, ok := got.data.([]any)
		require.True(t, ok)
		require.Len(t, rows, 1)
		row, ok := rows[0].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, notePath, row["path"])
	case <-time.After(10 * time.Second):
		t.Fatal("local-files blocked on a named pipe")
	}
}
