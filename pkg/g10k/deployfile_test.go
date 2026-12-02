package g10k

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func deployFileTestRuntime(t *testing.T) *Runtime {
	t.Helper()
	rt := NewRuntime(Options{Quiet: true})
	rt.Config.CacheDir = filepath.Join(t.TempDir(), "cache")
	return rt
}

func TestInitAndFinishDeployResultFile(t *testing.T) {
	rt := deployFileTestRuntime(t)
	dir := t.TempDir()
	puppetfilePath := filepath.Join(dir, "Puppetfile")
	content := []byte("forge 'https://forgeapi.puppet.com'\nmod 'puppetlabs/stdlib', '9.0.0'\n")
	require.NoError(t, os.WriteFile(puppetfilePath, content, 0o600))
	expectedChecksum := fmt.Sprintf("%x", sha256.Sum256(content))

	deployFile := filepath.Join(dir, ".g10k-deploy.json")
	startedAt := time.Now().UTC().Truncate(time.Second)

	// no deploy file must be created when finishing a non-existing file
	rt.finishDeployResultFile(filepath.Join(dir, "does-not-exist.json"), "/git/dir", "https://git.example", puppetfilePath, Puppetfile{})
	_, err := os.Stat(filepath.Join(dir, "does-not-exist.json"))
	require.ErrorIs(t, err, os.ErrNotExist)

	// init writes the deployment as not yet successful
	rt.initDeployResultFile(deployFile, "testenv", expectedChecksum, startedAt)
	dr := rt.readDeployResultFile(deployFile)
	assert.Equal(t, "testenv", dr.Name)
	assert.Equal(t, expectedChecksum, dr.Signature)
	assert.False(t, dr.DeploySuccess)
	assert.True(t, dr.FinishedAt.IsZero())
	assert.Equal(t, startedAt, dr.StartedAt)

	// finish marks the deployment successful and records git and Puppetfile details
	rt.finishDeployResultFile(deployFile, "/git/dir", "https://git.example", puppetfilePath, Puppetfile{})
	dr = rt.readDeployResultFile(deployFile)
	assert.True(t, dr.DeploySuccess)
	assert.False(t, dr.FinishedAt.IsZero())
	assert.Equal(t, "/git/dir", dr.GitDir)
	assert.Equal(t, "https://git.example", dr.GitURL)
	assert.Equal(t, expectedChecksum, dr.PuppetfileChecksum)
}

func TestFinishDeployResultFileWithoutPuppetfile(t *testing.T) {
	rt := deployFileTestRuntime(t)
	dir := t.TempDir()
	deployFile := filepath.Join(dir, ".g10k-deploy.json")
	rt.initDeployResultFile(deployFile, "testenv", "somesignature", time.Now())

	rt.finishDeployResultFile(deployFile, "/basedir", "https://git.example/remoterepo", "", Puppetfile{})
	dr := rt.readDeployResultFile(deployFile)
	assert.True(t, dr.DeploySuccess)
	assert.Equal(t, "/basedir", dr.GitDir)
	assert.Equal(t, "https://git.example/remoterepo", dr.GitURL)
	assert.Empty(t, dr.PuppetfileChecksum)
}

func TestInitPuppetfileModeDeployResult(t *testing.T) {
	content := []byte("mod 'puppetlabs/stdlib', '9.0.0'\n")
	checksum := fmt.Sprintf("%x", sha256.Sum256(content))

	dir := t.TempDir()
	puppetfilePath := filepath.Join(dir, "Puppetfile")
	require.NoError(t, os.WriteFile(puppetfilePath, content, 0o600))
	rt := NewRuntime(Options{Quiet: true, PFLocation: "./Puppetfile"})
	pf := Puppetfile{workDir: dir, puppetfilePath: puppetfilePath}

	rt.initPuppetfileModeDeployResult(pf)
	dr := rt.readDeployResultFile(filepath.Join(dir, ".g10k-deploy.json"))
	assert.False(t, dr.DeploySuccess)
	assert.Equal(t, "./Puppetfile", dr.Name)
	assert.Equal(t, checksum, dr.Signature)

	// a custom -puppetfilelocation must be checksummed, not the default ./Puppetfile
	subDir := t.TempDir()
	customPath := filepath.Join(subDir, "custom-name")
	customContent := []byte("mod 'puppetlabs/stdlib', '9.1.0'\n")
	require.NoError(t, os.WriteFile(customPath, customContent, 0o600))
	rt = NewRuntime(Options{Quiet: true, PFLocation: "custom-dir/custom-name"})
	pf = Puppetfile{workDir: subDir, puppetfilePath: customPath}

	rt.initPuppetfileModeDeployResult(pf)
	dr = rt.readDeployResultFile(filepath.Join(subDir, ".g10k-deploy.json"))
	assert.False(t, dr.DeploySuccess)
	assert.Equal(t, "custom-dir/custom-name", dr.Name)
	assert.Equal(t, fmt.Sprintf("%x", sha256.Sum256(customContent)), dr.Signature)

	// nothing must be written in dryrun mode
	dryRunDir := t.TempDir()
	rt = NewRuntime(Options{Quiet: true, DryRun: true, PFLocation: "./Puppetfile"})
	pf = Puppetfile{workDir: dryRunDir, puppetfilePath: puppetfilePath}

	rt.initPuppetfileModeDeployResult(pf)
	_, err := os.Stat(filepath.Join(dryRunDir, ".g10k-deploy.json"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestPuppetfileModeDeployResultAfterSync(t *testing.T) {
	archive := testTarball(t, archiveEntry{name: "manifests/init.pp", content: "class apache {}"})
	digest := fmt.Sprintf("%x", sha256.Sum256(archive))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer server.Close()

	rt := tarballTestRuntime(t, Options{Quiet: true, PFMode: true})
	dir := t.TempDir()
	content := fmt.Sprintf("moduledir 'vendor'\nmod 'puppetlabs-apache', type: 'tarball', source: '%s/archive', version: '%s'\n", server.URL, digest)
	pf := parseTestTarballPuppetfile(t, rt, dir, content)
	pf.puppetfilePath = filepath.Join(dir, "Puppetfile")

	// an unmanaged module directory must be removed by the puppetfile purge level,
	// which proves the purge level actually ran in this test
	unmanaged := filepath.Join(dir, "vendor", "unmanaged-module")
	require.NoError(t, os.MkdirAll(unmanaged, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(unmanaged, "init.pp"), []byte("class unmanaged {}"), 0o644))

	// mimic the -puppetfile mode lifecycle of Run(): init before, finish during resolvePuppetfile
	rt.initPuppetfileModeDeployResult(pf)
	require.NoError(t, rt.resolvePuppetfile(map[string]Puppetfile{"cmdlineparam": pf}))

	_, err := os.Stat(unmanaged)
	require.ErrorIs(t, err, os.ErrNotExist, "the unmanaged module directory must have been purged")

	// the deploy file must still exist after the puppetfile purge level ran
	dr := rt.readDeployResultFile(filepath.Join(dir, ".g10k-deploy.json"))
	assert.True(t, dr.DeploySuccess)
	assert.False(t, dr.FinishedAt.IsZero())
	assert.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(content))), dr.PuppetfileChecksum)
	assert.Empty(t, dr.GitDir)
	assert.Empty(t, dr.GitURL)
}

func TestPuppetfileModeDeployResultFailedSync(t *testing.T) {
	archive := testTarball(t, archiveEntry{name: "manifests/init.pp", content: "class apache {}"})
	wrongDigest := fmt.Sprintf("%x", sha256.Sum256([]byte("not the archive content")))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer server.Close()

	rt := tarballTestRuntime(t, Options{Quiet: true, PFMode: true})
	dir := t.TempDir()
	content := fmt.Sprintf("moduledir 'vendor'\nmod 'puppetlabs-apache', type: 'tarball', source: '%s/archive', version: '%s'\n", server.URL, wrongDigest)
	pf := parseTestTarballPuppetfile(t, rt, dir, content)
	pf.puppetfilePath = filepath.Join(dir, "Puppetfile")

	// mimic the -puppetfile mode lifecycle of Run(): init before the failing deployment
	rt.initPuppetfileModeDeployResult(pf)
	require.Error(t, rt.resolvePuppetfile(map[string]Puppetfile{"cmdlineparam": pf}))

	// the deploy file must remain with deploy_success false when the deployment fails
	dr := rt.readDeployResultFile(filepath.Join(dir, ".g10k-deploy.json"))
	assert.False(t, dr.DeploySuccess)
	assert.True(t, dr.FinishedAt.IsZero())
	assert.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(content))), dr.Signature)
}

func TestFinishDeployResultFileAddsModules(t *testing.T) {
	dir := t.TempDir()
	deployFile := filepath.Join(dir, ".g10k-deploy.json")
	rt := NewRuntime(Options{ReportModules: true})

	// git module deployed on disk with its resolved ref
	gitDir := filepath.Join(dir, "modules", "mygit")
	require.NoError(t, os.MkdirAll(gitDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(gitDir, ".latest_commit"), []byte("abc123"), 0o644))
	rt.recordResolvedGitRef(gitDir, "v1")
	// forge module installed with a version differing from the pinned one -> outdated
	writeTestForgeModule(t, filepath.Join(dir, "modules", "stdlib"), "puppetlabs", "stdlib", "8.5.0")
	// tarball module not on disk -> missing

	pf := Puppetfile{
		workDir:        dir,
		gitModules:     map[string]GitModule{"mygit": {git: "https://user:secret@example.com/m.git", tag: "v1", moduleDir: "modules"}},
		forgeModules:   map[string]ForgeModule{"stdlib": {name: "stdlib", author: "puppetlabs", version: "9.0.0", moduleDir: "modules"}},
		tarballModules: map[string]TarballModule{"apache": {name: "apache", source: "https://example.com/a.tgz", checksum: "digest", moduleDir: "modules"}},
	}

	rt.initDeployResultFile(deployFile, "testenv", "somesig", time.Now())
	rt.finishDeployResultFile(deployFile, "/git/dir", "https://git.example", "", pf)
	dr := rt.readDeployResultFile(deployFile)
	require.True(t, dr.DeploySuccess)
	require.Len(t, dr.Modules, 3)
	// sorted by type then name: forge, git, tarball
	stdlib := dr.Modules[0]
	require.Equal(t, DeployTypeForge, stdlib.Type)
	require.Equal(t, DeployStateOutdated, stdlib.State)
	require.Equal(t, "9.0.0", stdlib.DeclaredVersion)
	require.Equal(t, "8.5.0", stdlib.DeployedVersion)
	mygit := dr.Modules[1]
	require.Equal(t, DeployTypeGit, mygit.Type)
	require.Equal(t, DeployStateDeployed, mygit.State)
	require.Equal(t, "v1", mygit.Ref)
	require.Equal(t, "abc123", mygit.Commit)
	require.Equal(t, "https://user:REDACTED@example.com/m.git", mygit.URL)
	apache := dr.Modules[2]
	require.Equal(t, DeployTypeTarball, apache.Type)
	require.Equal(t, DeployStateMissing, apache.State)
	require.Equal(t, "digest", apache.Checksum)
}

func TestFinishDeployResultFileWithoutOptionOmitsModules(t *testing.T) {
	dir := t.TempDir()
	deployFile := filepath.Join(dir, ".g10k-deploy.json")
	rt := deployFileTestRuntime(t)

	pf := Puppetfile{workDir: dir, forgeModules: map[string]ForgeModule{"stdlib": {name: "stdlib", author: "puppetlabs", version: "9.0.0", moduleDir: "modules"}}}
	startedAt := time.Now().UTC().Truncate(time.Second)
	rt.initDeployResultFile(deployFile, "testenv", "somesig", startedAt)
	rt.finishDeployResultFile(deployFile, "/git/dir", "https://git.example", "", pf)
	dr := rt.readDeployResultFile(deployFile)
	require.True(t, dr.DeploySuccess)
	require.Empty(t, dr.Modules)
	// the output must be identical to a deployment of the PR this branch is
	// based on: the same DeployResult without the Modules field, marshaled the
	// same way writeStructJSONFile does
	expected, err := json.MarshalIndent(DeployResult{
		Name:          "testenv",
		Signature:     "somesig",
		StartedAt:     startedAt,
		FinishedAt:    dr.FinishedAt,
		DeploySuccess: true,
		GitDir:        "/git/dir",
		GitURL:        "https://git.example",
	}, "", "  ")
	require.NoError(t, err)
	actual, err := os.ReadFile(deployFile)
	require.NoError(t, err)
	require.JSONEq(t, string(expected), string(actual))
	require.NotContains(t, string(actual), "modules")
}
