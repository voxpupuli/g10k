package g10k

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=g10k", "-c", "user.email=g10k@example.com"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// newTestGitRemote creates a non-bare repository with the branches main and feature,
// returning its path and a function that adds a commit to the given branch.
func newTestGitRemote(t *testing.T) (string, func(branch string)) {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	commit := func(branch string) {
		runGit(t, dir, "checkout", "-q", branch)
		if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte(branch+" "+runGit(t, dir, "rev-parse", "HEAD")), 0644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "file.txt")
		runGit(t, dir, "commit", "-q", "-m", "update "+branch)
	}
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("init"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "file.txt")
	runGit(t, dir, "commit", "-q", "-m", "init")
	runGit(t, dir, "branch", "feature")
	return dir, commit
}

func newTestGitRuntime(t *testing.T) *Runtime {
	t.Helper()
	rt := NewRuntime(Options{Quiet: true})
	base := t.TempDir()
	rt.Config = ConfigSettings{
		EnvCacheDir:     filepath.Join(base, "envs-cache"),
		ModulesCacheDir: filepath.Join(base, "modules-cache"),
	}
	return rt
}

func refHash(t *testing.T, gitDir string, ref string) string {
	t.Helper()
	return runGit(t, gitDir, "rev-parse", ref)
}

func TestDoMirrorOrUpdateFetchBranchOnlyUpdatesRequestedBranch(t *testing.T) {
	remote, commit := newTestGitRemote(t)
	rt := newTestGitRuntime(t)
	workDir := filepath.Join(t.TempDir(), "mirror.git")
	gm := GitModule{git: remote}

	if !rt.doMirrorOrUpdate(gm, workDir, "", 0) {
		t.Fatal("initial mirror clone failed")
	}
	oldMain := refHash(t, workDir, "refs/heads/main")
	oldFeature := refHash(t, workDir, "refs/heads/feature")

	commit("main")
	commit("feature")
	newMain := refHash(t, remote, "refs/heads/main")
	newFeature := refHash(t, remote, "refs/heads/feature")

	if !rt.doMirrorOrUpdate(gm, workDir, "feature", 0) {
		t.Fatal("branch fetch of feature failed")
	}
	if got := refHash(t, workDir, "refs/heads/feature"); got != newFeature {
		t.Errorf("feature branch not updated: got %s, want %s", got, newFeature)
	}
	if got := refHash(t, workDir, "refs/heads/main"); got != oldMain || got == newMain {
		t.Errorf("main branch was updated by a single branch fetch: got %s, want untouched %s", got, oldMain)
	}
	if oldFeature == newFeature {
		t.Fatal("test setup error: feature branch did not change")
	}

	if !rt.doMirrorOrUpdate(gm, workDir, "", 0) {
		t.Fatal("full remote update failed")
	}
	if got := refHash(t, workDir, "refs/heads/main"); got != newMain {
		t.Errorf("full remote update did not update main: got %s, want %s", got, newMain)
	}
}

func TestDoMirrorOrUpdateFetchBranchFallsBackToRemoteUpdate(t *testing.T) {
	remote, commit := newTestGitRemote(t)
	rt := newTestGitRuntime(t)
	workDir := filepath.Join(t.TempDir(), "mirror.git")
	gm := GitModule{git: remote}

	if !rt.doMirrorOrUpdate(gm, workDir, "", 0) {
		t.Fatal("initial mirror clone failed")
	}

	// the branch only exists in the remote after the mirror was created, so the
	// targeted fetch of a missing branch fails and must fall back to a full update
	runGit(t, remote, "branch", "newbranch")
	commit("newbranch")
	newBranch := refHash(t, remote, "refs/heads/newbranch")

	if !rt.doMirrorOrUpdate(gm, workDir, "newbranch", 0) {
		t.Fatal("doMirrorOrUpdate() should succeed by falling back to git remote update --prune")
	}
	if got := refHash(t, workDir, "refs/heads/newbranch"); got != newBranch {
		t.Errorf("fallback did not fetch newbranch: got %s, want %s", got, newBranch)
	}
}

// The -check4update git detection path shells out to a real git binary via
// Runtime.executeCommand (exec.CommandContext), which is not injectable, so it
// cannot be driven from an isolated, self-contained unit test. The coverage
// strategy is therefore to unit test the two pure pieces, the tag
// comparator highestSemverTag() and the stripVersionPrefix() helper, and
// cover the end-to-end detection behavior manually
// against local git repositories (see README "-check4update git staleness
// model").

func TestHighestSemverTag(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want string
	}{
		{"empty", nil, ""},
		{"non-semver only", []string{"release", "foo", "bar"}, ""},
		{"single semver", []string{"v1.2.3"}, "v1.2.3"},
		{"highest of mix", []string{"v1.0.0", "v1.10.0", "v1.2.0"}, "v1.10.0"},
		{"numeric order beats lexical", []string{"v2.0.0", "v10.0.0", "v1.0.0"}, "v10.0.0"},
		{"case insensitive compare", []string{"V1.0.0", "v2.0.0"}, "v2.0.0"},
		{"case insensitive equal returns original", []string{"v1.0.0", "V1.0.0"}, "v1.0.0"},
		{"missing prefix equals prefixed", []string{"1.5.0", "v1.5.0"}, "1.5.0"},
		{"prerelease lower than release", []string{"v1.2.0", "v1.2.0-alpha"}, "v1.2.0"},
		{"ignores non-semver among semver", []string{"latest", "v3.4.5", "dev"}, "v3.4.5"},
		{"only junk between", []string{"", "  "}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := highestSemverTag(tc.in); got != tc.want {
				t.Errorf("highestSemverTag(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestStripVersionPrefix(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"v1.2.3", "1.2.3"},
		{"V1.2.3", "1.2.3"},
		{"1.2.3", "1.2.3"},
		{"release", "release"},
		{"", ""},
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			if got := stripVersionPrefix(tc.in); got != tc.want {
				t.Errorf("stripVersionPrefix(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
