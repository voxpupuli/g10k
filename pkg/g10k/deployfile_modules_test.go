package g10k

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeTestForgeModule(t *testing.T, dir, author, name, version string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	metadata := fmt.Sprintf(`{"name": "%s-%s", "version": "%s", "author": "%s"}`, author, name, version, author)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(metadata), 0o644))
}

func TestDeployForgeModuleStates(t *testing.T) {
	dir := t.TempDir()
	rt := NewRuntime(Options{ReportModules: true})
	rt.LatestForgeModules.m["puppetlabs-stdlib"] = "9.0.0"
	rt.LatestForgeModules.m["puppetlabs-apt"] = "8.0.0"

	writeTestForgeModule(t, filepath.Join(dir, "modules", "stdlib"), "puppetlabs", "stdlib", "8.5.0")
	writeTestForgeModule(t, filepath.Join(dir, "modules", "apt"), "puppetlabs", "apt", "8.0.0")
	writeTestForgeModule(t, filepath.Join(dir, "modules", "ntp"), "puppetlabs", "ntp", "6.0.0")
	writeTestForgeModule(t, filepath.Join(dir, "modules", "concat"), "puppetlabs", "concat", "7.0.0")

	tests := []struct {
		name     string
		fm       ForgeModule
		state    string
		deployed string
		latest   string
	}{
		{"pinned version differs", ForgeModule{name: "stdlib", author: "puppetlabs", version: "9.0.0"}, DeployStateOutdated, "8.5.0", "9.0.0"},
		{"latest, older deployed", ForgeModule{name: "stdlib", author: "puppetlabs", version: "latest"}, DeployStateOutdated, "8.5.0", "9.0.0"},
		{"latest, up to date", ForgeModule{name: "apt", author: "puppetlabs", version: "latest"}, DeployStateDeployed, "8.0.0", "8.0.0"},
		{"pinned, matching", ForgeModule{name: "ntp", author: "puppetlabs", version: "6.0.0"}, DeployStateDeployed, "6.0.0", ""},
		{"present accepts any version", ForgeModule{name: "concat", author: "puppetlabs", version: "present"}, DeployStateDeployed, "7.0.0", ""},
		{"present ignores a newer latest", ForgeModule{name: "stdlib", author: "puppetlabs", version: "present"}, DeployStateDeployed, "8.5.0", "9.0.0"},
		{"not installed", ForgeModule{name: "firewall", author: "puppetlabs", version: "1.0.0"}, DeployStateMissing, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.fm.moduleDir = "modules"
			rm := rt.buildDeployForgeModule(tt.fm, dir)
			require.Equal(t, tt.state, rm.State)
			require.Equal(t, tt.deployed, rm.DeployedVersion)
			require.Equal(t, tt.latest, rm.LatestVersion)
			require.Equal(t, DeployTypeForge, rm.Type)
			require.Equal(t, "puppetlabs", rm.Author)
			require.Equal(t, tt.fm.version, rm.DeclaredVersion)
		})
	}
}

func TestDeployGitModuleStates(t *testing.T) {
	dir := t.TempDir()
	rt := NewRuntime(Options{ReportModules: true})
	pf := Puppetfile{workDir: dir, controlRepoBranch: "production"}

	deployed := filepath.Join(dir, "modules", "deployed")
	require.NoError(t, os.MkdirAll(deployed, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(deployed, ".latest_commit"), []byte("abc123"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "modules", "localmod"), 0o755))

	rt.recordResolvedGitRef(deployed, "v1")
	rm := rt.buildDeployGitModule("deployed", GitModule{git: "https://example.com/d.git", tag: "v1", moduleDir: "modules"}, pf, dir)
	require.Equal(t, DeployStateDeployed, rm.State)
	require.Equal(t, "abc123", rm.Commit)
	require.Equal(t, "v1", rm.Ref)

	rm = rt.buildDeployGitModule("gone", GitModule{git: "https://example.com/g.git", moduleDir: "modules"}, pf, dir)
	require.Equal(t, DeployStateMissing, rm.State)
	require.Empty(t, rm.Commit)

	rm = rt.buildDeployGitModule("localmod", GitModule{local: true, moduleDir: "modules"}, pf, dir)
	require.Equal(t, DeployStateLocal, rm.State)
}

func TestCollectDeployModulesFiltersByModule(t *testing.T) {
	dir := t.TempDir()
	pf := Puppetfile{
		workDir:      dir,
		gitModules:   map[string]GitModule{"mygit": {git: "https://example.com/m.git", moduleDir: "modules"}},
		forgeModules: map[string]ForgeModule{"stdlib": {name: "stdlib", author: "puppetlabs", version: "9.0.0", moduleDir: "modules"}},
	}

	// only the -module filtered module is collected
	rt := NewRuntime(Options{ReportModules: true, Module: "stdlib"})
	modules := rt.collectDeployModules(pf)
	require.Len(t, modules, 1)
	require.Equal(t, "stdlib", modules[0].Name)
	require.Equal(t, DeployTypeForge, modules[0].Type)

	// option off: nothing is collected
	require.Nil(t, NewRuntime(Options{}).collectDeployModules(pf))

	// no filter: every module, sorted by type then name (forge before git)
	all := NewRuntime(Options{ReportModules: true}).collectDeployModules(pf)
	require.Len(t, all, 2)
	require.Equal(t, DeployTypeForge, all[0].Type)
	require.Equal(t, DeployTypeGit, all[1].Type)
}

func TestDeployRedactsCredentials(t *testing.T) {
	tests := map[string]string{
		"https://user:secret@example.com/repo.git":  "https://user:REDACTED@example.com/repo.git",
		"https://example.com/a.tar.gz?token=secret": "https://example.com/a.tar.gz?REDACTED",
		"https://token@example.com/repo.git":        "https://token@example.com/repo.git",
		"git@example.com:org/repo.git":              "git@example.com:org/repo.git",
		"/srv/git/repo":                             "/srv/git/repo",
		"":                                          "",
	}
	for in, want := range tests {
		require.Equal(t, want, redactURL(in), in)
	}
	rm := buildDeployTarballModule("m", TarballModule{name: "m", source: "https://u:p@example.com/m.tgz?sig=abc"}, t.TempDir())
	require.NotContains(t, rm.Source, "abc")
	require.NotContains(t, rm.Source, ":p@")
}

// TestDeployFileModulesPuppetfileMode runs the full -puppetfile lifecycle with
// -report-modules: the .g10k-deploy.json finished by resolvePuppetfile must
// keep the fields of a plain deployment and list the deployed module with its
// checksum and state.
func TestDeployFileModulesPuppetfileMode(t *testing.T) {
	archive := testTarball(t, archiveEntry{name: "manifests/init.pp", content: "class apache {}"})
	digest := fmt.Sprintf("%x", sha256.Sum256(archive))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer server.Close()

	dir := t.TempDir()
	content := fmt.Sprintf("moduledir 'vendor'\nmod 'puppetlabs-apache', type: 'tarball', source: '%s/archive', version: '%s'\n", server.URL, digest)
	checksum := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))

	rt := tarballTestRuntime(t, Options{Quiet: true, PFMode: true, ReportModules: true})
	pf := parseTestTarballPuppetfile(t, rt, dir, content)
	pf.puppetfilePath = filepath.Join(dir, "Puppetfile")
	pfm := map[string]Puppetfile{"cmdlineparam": pf}

	rt.initPuppetfileModeDeployResult(pf)
	require.NoError(t, rt.resolvePuppetfile(pfm))

	deployFile := filepath.Join(pf.workDir, ".g10k-deploy.json")
	dr := rt.readDeployResultFile(deployFile)
	// fields of a plain deployment are unchanged
	require.True(t, dr.DeploySuccess)
	require.Equal(t, checksum, dr.Signature)
	require.Equal(t, checksum, dr.PuppetfileChecksum)
	require.False(t, dr.FinishedAt.IsZero())
	// per-module deploy details
	require.Len(t, dr.Modules, 1)
	rm := dr.Modules[0]
	require.Equal(t, "apache", rm.Name)
	require.Equal(t, DeployTypeTarball, rm.Type)
	require.Equal(t, DeployStateDeployed, rm.State)
	require.Equal(t, server.URL+"/archive", rm.Source)
	require.Empty(t, rm.Version)
	require.Equal(t, digest, rm.Checksum)
}

// TestDeployFileModulesGitRefPuppetfileMode proves the end-to-end wiring of the
// git ref: a real git module deployed by resolvePuppetfile must report the
// branch and commit that were really deployed, not an empty ref.
func TestDeployFileModulesGitRefPuppetfileMode(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(t.TempDir(), "repo")
	require.NoError(t, os.MkdirAll(repo, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "init.pp"), []byte("class mygit {}\n"), 0o644))
	gitCmd := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "init.defaultBranch=main"}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	gitCmd("init")
	gitCmd("add", ".")
	gitCmd("commit", "-m", "init")
	commit := gitCmd("rev-parse", "HEAD")

	content := fmt.Sprintf("moduledir 'modules'\nmod 'mygit', :git => '%s', :branch => 'main'\n", repo)
	checksum := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))

	rt := tarballTestRuntime(t, Options{Quiet: true, PFMode: true, ReportModules: true})
	// mirror what Run() builds for the cache directories, so git modules are
	// not mistaken for control repositories (empty EnvCacheDir matches any srcDir)
	rt.Config.ForgeCacheDir = filepath.Join(rt.Config.CacheDir, "forge")
	rt.Config.ModulesCacheDir = filepath.Join(rt.Config.CacheDir, "modules")
	rt.Config.EnvCacheDir = filepath.Join(rt.Config.CacheDir, "environments")
	pf := parseTestTarballPuppetfile(t, rt, dir, content)
	pf.puppetfilePath = filepath.Join(dir, "Puppetfile")
	pfm := map[string]Puppetfile{"cmdlineparam": pf}

	rt.initPuppetfileModeDeployResult(pf)
	require.NoError(t, rt.resolvePuppetfile(pfm))

	dr := rt.readDeployResultFile(filepath.Join(pf.workDir, ".g10k-deploy.json"))
	require.True(t, dr.DeploySuccess)
	require.Equal(t, checksum, dr.Signature)
	require.Len(t, dr.Modules, 1)
	rm := dr.Modules[0]
	require.Equal(t, "mygit", rm.Name)
	require.Equal(t, DeployTypeGit, rm.Type)
	require.Equal(t, DeployStateDeployed, rm.State)
	require.Equal(t, repo, rm.URL)
	require.Equal(t, "main", rm.Ref)
	require.Equal(t, commit, rm.Commit)
}
