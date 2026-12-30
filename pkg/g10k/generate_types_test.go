package g10k

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGenerateTypesForEnvironment(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "puppet-generate-types.log")
	stubPuppet := filepath.Join(tmpDir, "puppet")
	script := "#!/bin/sh\necho \"$@\" >> " + logFile + "\n"
	require.NoError(t, os.WriteFile(stubPuppet, []byte(script), 0o755))

	puppetConf := filepath.Join(tmpDir, "puppet.conf")
	require.NoError(t, os.WriteFile(puppetConf, []byte(""), 0o644))

	rt := NewRuntime(Options{Quiet: true})
	rt.Config.GenerateTypes = true
	rt.Config.PuppetPath = stubPuppet
	rt.Config.PuppetConf = puppetConf
	rt.Config.Timeout = 5

	rt.generateTypesForEnvironment("/tmp/example", "example_single")

	content, err := os.ReadFile(logFile)
	require.NoError(t, err)
	require.Contains(t, string(content), "generate types --environment example_single --environmentpath /tmp/example --config "+puppetConf)
}

func TestGenerateTypesForEnvironmentSpacesInPath(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "puppet-generate-types.log")
	stubPuppet := filepath.Join(tmpDir, "puppet")
	script := "#!/bin/sh\nfor a in \"$@\"; do echo \"[$a]\" >> " + logFile + "; done\n"
	require.NoError(t, os.WriteFile(stubPuppet, []byte(script), 0o755))

	puppetConf := filepath.Join(tmpDir, "puppet conf.d", "puppet.conf")
	require.NoError(t, os.MkdirAll(filepath.Dir(puppetConf), 0o755))
	require.NoError(t, os.WriteFile(puppetConf, []byte(""), 0o644))
	basedir := filepath.Join(tmpDir, "env base dir")

	rt := NewRuntime(Options{Quiet: true})
	rt.Config.GenerateTypes = true
	rt.Config.PuppetPath = stubPuppet
	rt.Config.PuppetConf = puppetConf
	rt.Config.Timeout = 5

	rt.generateTypesForEnvironment(basedir, "example_single")

	content, err := os.ReadFile(logFile)
	require.NoError(t, err)
	require.Contains(t, string(content), "["+puppetConf+"]\n")
	require.Contains(t, string(content), "["+basedir+"]\n")
}

func TestGenerateTypesForEnvironmentDisabled(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "puppet-generate-types.log")
	stubPuppet := filepath.Join(tmpDir, "puppet")
	script := "#!/bin/sh\necho \"$@\" >> " + logFile + "\n"
	require.NoError(t, os.WriteFile(stubPuppet, []byte(script), 0o755))

	rt := NewRuntime(Options{Quiet: true})
	rt.Config.GenerateTypes = false
	rt.Config.PuppetPath = stubPuppet

	rt.generateTypesForEnvironment("/tmp/example", "example_single")

	require.False(t, fileExists(logFile), "puppet generate types should not run when generate_types is disabled")
}

func TestGenerateTypesForEnvironmentSkippedOnDryRun(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "puppet-generate-types.log")
	stubPuppet := filepath.Join(tmpDir, "puppet")
	script := "#!/bin/sh\necho \"$@\" >> " + logFile + "\n"
	require.NoError(t, os.WriteFile(stubPuppet, []byte(script), 0o755))

	rt := NewRuntime(Options{Quiet: true, DryRun: true})
	rt.Config.GenerateTypes = true
	rt.Config.PuppetPath = stubPuppet

	rt.generateTypesForEnvironment("/tmp/example", "example_single")

	require.False(t, fileExists(logFile), "puppet generate types should not run during -dryrun")
}

func TestGenerateTypesForEnvironmentMissingPuppet(t *testing.T) {
	rt := NewRuntime(Options{Quiet: true})
	rt.Config.GenerateTypes = true
	rt.Config.PuppetPath = "/does/not/exist/puppet"

	// Should warn and return without crashing g10k
	rt.generateTypesForEnvironment("/tmp/example", "example_single")
}

func TestGenerateTypesForEnvironmentIgnoresGitTimeout(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "puppet-generate-types.log")
	stubPuppet := filepath.Join(tmpDir, "puppet")
	script := "#!/bin/sh\nsleep 2\necho done >> " + logFile + "\n"
	require.NoError(t, os.WriteFile(stubPuppet, []byte(script), 0o755))

	rt := NewRuntime(Options{Quiet: true})
	rt.Config.GenerateTypes = true
	rt.Config.PuppetPath = stubPuppet
	rt.Config.Timeout = 1

	rt.generateTypesForEnvironment("/tmp/example", "example_single")

	content, err := os.ReadFile(logFile)
	require.NoError(t, err, "puppet generate types must not be killed by the git and Forge timeout")
	require.Equal(t, "done\n", string(content))
}

func TestGenerateTypesForEnvironmentTimeout(t *testing.T) {
	tmpDir := t.TempDir()
	stubPuppet := filepath.Join(tmpDir, "puppet")
	require.NoError(t, os.WriteFile(stubPuppet, []byte("#!/bin/sh\nsleep 10\n"), 0o755))

	rt := NewRuntime(Options{Quiet: true})
	rt.Config.GenerateTypes = true
	rt.Config.GenerateTypesTimeout = 1
	rt.Config.PuppetPath = stubPuppet

	start := time.Now()
	rt.generateTypesForEnvironment("/tmp/example", "example_single")
	require.Less(t, time.Since(start), 5*time.Second)

	code, err := rt.finish("test")
	require.Equal(t, 1, code)
	require.EqualError(t, err, "error: puppet generate types timed out after 1s for Puppet environments: example_single")
}

func TestReadConfigGenerateTypesTimeout(t *testing.T) {
	config := filepath.Join(t.TempDir(), "g10k.yaml")
	require.NoError(t, os.WriteFile(config, []byte("---\n:cachedir: '"+t.TempDir()+"'\ndeploy:\n  generate_types: true\n  generate_types_timeout: 300\n"), 0o600))
	cfg, err := NewRuntime(Options{Quiet: true}).readConfigfile(config)
	require.NoError(t, err)
	require.Equal(t, 300, cfg.GenerateTypesTimeout)
}
