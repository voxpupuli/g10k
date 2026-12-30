package g10k

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestResolvePuppetEnvironmentContinuesOnPuppetfileError deploys a control repo where one branch has an invalid
// Puppetfile and checks that the other branch still gets its modules, like r10k does.
func TestResolvePuppetEnvironmentContinuesOnPuppetfileError(t *testing.T) {
	tmp := t.TempDir()
	module := filepath.Join(tmp, "module")
	require.NoError(t, os.MkdirAll(filepath.Join(module, "manifests"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(module, "manifests", "init.pp"), []byte("class example {}\n"), 0644))
	runGit(t, module, "init", "-q", "-b", "main")
	runGit(t, module, "add", "-A")
	runGit(t, module, "commit", "-q", "-m", "initial")

	control := filepath.Join(tmp, "control")
	require.NoError(t, os.MkdirAll(control, 0755))
	runGit(t, control, "init", "-q", "-b", "good")
	require.NoError(t, os.WriteFile(filepath.Join(control, "Puppetfile"), []byte("mod 'example', :git => '"+module+"'\n"), 0644))
	runGit(t, control, "add", "-A")
	runGit(t, control, "commit", "-q", "-m", "good")
	runGit(t, control, "checkout", "-q", "-b", "broken")
	require.NoError(t, os.WriteFile(filepath.Join(control, "Puppetfile"), []byte("mod 'example', :git => '"+module+"', :bogus => 'x'\n"), 0644))
	runGit(t, control, "commit", "-q", "-am", "broken")

	cache := filepath.Join(tmp, "cache")
	basedir := filepath.Join(tmp, "environments")
	rt := NewRuntime(Options{Quiet: true})
	rt.Config = ConfigSettings{
		CacheDir:         cache,
		ForgeCacheDir:    filepath.Join(cache, "forge"),
		ModulesCacheDir:  filepath.Join(cache, "modules"),
		EnvCacheDir:      filepath.Join(cache, "environments"),
		Sources:          map[string]Source{"control": {Remote: control, Basedir: basedir, AutoCorrectEnvironmentNames: "correct"}},
		Timeout:          30,
		Maxworker:        10,
		MaxExtractworker: 10,
		PurgeLevels:      []string{"deployment", "puppetfile"},
	}
	for _, dir := range []string{rt.Config.ForgeCacheDir, rt.Config.ModulesCacheDir, rt.Config.EnvCacheDir} {
		require.NoError(t, os.MkdirAll(dir, 0755))
	}

	require.NoError(t, rt.resolvePuppetEnvironment(false, ""))

	require.FileExists(t, filepath.Join(basedir, "good", "modules", "example", "manifests", "init.pp"))
	require.Equal(t, []string{"broken"}, rt.FailedEnvironments)
	dr := rt.readDeployResultFile(filepath.Join(basedir, "broken", ".g10k-deploy.json"))
	require.False(t, dr.DeploySuccess)
}
