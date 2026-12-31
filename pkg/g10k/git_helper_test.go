package g10k

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func newGitTestRuntime(t *testing.T) *Runtime {
	t.Helper()
	cacheDir := t.TempDir()
	rt := NewRuntime(Options{Quiet: true})
	rt.Config = ConfigSettings{
		CacheDir:        cacheDir,
		ModulesCacheDir: filepath.Join(cacheDir, "modules"),
		EnvCacheDir:     filepath.Join(cacheDir, "environments"),
		Timeout:         30,
	}
	require.NoError(t, os.MkdirAll(rt.Config.ModulesCacheDir, 0755))
	require.NoError(t, os.MkdirAll(rt.Config.EnvCacheDir, 0755))
	return rt
}
