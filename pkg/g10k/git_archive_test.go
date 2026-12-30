package g10k

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSyncToModuleDirReportsGitArchiveError(t *testing.T) {
	if mirror := os.Getenv("G10K_TEST_ARCHIVE_MIRROR"); mirror != "" {
		rt := newArchiveTestRuntime(t)
		rt.syncToModuleDir(GitModule{tree: "main"}, mirror, filepath.Join(t.TempDir(), "module"), "env")
		return
	}

	rt := newArchiveTestRuntime(t)
	repo := filepath.Join(t.TempDir(), "module")
	require.NoError(t, os.MkdirAll(repo, 0755))
	runGit(t, repo, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("*.bin filter=broken\n"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "file.bin"), []byte("pointer\n"), 0644))
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "initial")
	mirror := filepath.Join(rt.Config.ModulesCacheDir, "module.git")
	runGit(t, rt.Config.ModulesCacheDir, "clone", "-q", "--mirror", repo, mirror)
	runGit(t, mirror, "config", "filter.broken.smudge", "echo smudge filter failed >&2; exit 1")
	runGit(t, mirror, "config", "filter.broken.required", "true")

	cmd := exec.Command(os.Args[0], "-test.run=^TestSyncToModuleDirReportsGitArchiveError$")
	cmd.Env = append(os.Environ(), "G10K_TEST_ARCHIVE_MIRROR="+mirror)
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "g10k must exit with an error: %s", out)
	require.Contains(t, string(out), "smudge filter failed")
	require.Contains(t, string(out), "git --git-dir "+mirror+" archive main")
}

func newArchiveTestRuntime(t *testing.T) *Runtime {
	t.Helper()
	cacheDir := t.TempDir()
	rt := NewRuntime(Options{Quiet: true})
	rt.Config = ConfigSettings{CacheDir: cacheDir, ModulesCacheDir: filepath.Join(cacheDir, "modules"), Timeout: 30}
	require.NoError(t, os.MkdirAll(rt.Config.ModulesCacheDir, 0755))
	return rt
}
