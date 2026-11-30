package gitmodule

import (
	"archive/tar"
	"bytes"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/require"
)

// fixture is a source repository with a worktree, built with go-git.
type fixture struct {
	t    *testing.T
	dir  string
	repo *git.Repository
	wt   *git.Worktree
	when time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "source")
	repo, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName("main")},
	})
	require.NoError(t, err)
	wt, err := repo.Worktree()
	require.NoError(t, err)
	return &fixture{
		t:    t,
		dir:  dir,
		repo: repo,
		wt:   wt,
		when: time.Date(2024, 5, 17, 10, 30, 0, 0, time.FixedZone("CEST", 2*3600)),
	}
}

func (f *fixture) write(path, content string, mode os.FileMode) {
	f.t.Helper()
	full := filepath.Join(f.dir, path)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(f.t, os.WriteFile(full, []byte(content), mode))
	require.NoError(f.t, os.Chmod(full, mode))
}

func (f *fixture) symlink(path, target string) {
	f.t.Helper()
	full := filepath.Join(f.dir, path)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(f.t, os.Symlink(target, full))
}

func (f *fixture) signature() *object.Signature {
	return &object.Signature{Name: "g10k", Email: "g10k@example.com", When: f.when}
}

func (f *fixture) commit(msg string) plumbing.Hash {
	f.t.Helper()
	require.NoError(f.t, f.wt.AddWithOptions(&git.AddOptions{All: true}))
	h, err := f.wt.Commit(msg, &git.CommitOptions{Author: f.signature(), Committer: f.signature(), AllowEmptyCommits: true})
	require.NoError(f.t, err)
	f.when = f.when.Add(time.Minute)
	return h
}

// switchBranch checks out branch, creating it at HEAD if requested.
func (f *fixture) switchBranch(name string, create bool) {
	f.t.Helper()
	require.NoError(f.t, f.wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName(name), Create: create}))
}

func (f *fixture) setRef(name string, h plumbing.Hash) {
	f.t.Helper()
	require.NoError(f.t, f.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.ReferenceName(name), h)))
}

func (f *fixture) deleteRef(name string) {
	f.t.Helper()
	require.NoError(f.t, f.repo.Storer.RemoveReference(plumbing.ReferenceName(name)))
}

func (f *fixture) annotatedTag(name string, h plumbing.Hash) plumbing.Hash {
	f.t.Helper()
	ref, err := f.repo.CreateTag(name, h, &git.CreateTagOptions{Tagger: f.signature(), Message: "tag " + name})
	require.NoError(f.t, err)
	return ref.Hash()
}

// standardFixture creates a repository with:
//
//	main: 2 commits (Puppetfile, files, exec, symlink, nested dir)
//	dev:  1 commit on top of the first main commit
//	tags: v1.0 (lightweight, first commit), v2.0 (annotated, main)
//	refs/custom/keep pointing to the first commit
type standardFixture struct {
	*fixture
	first, main, dev plumbing.Hash
	annotated        plumbing.Hash
}

func newStandardFixture(t *testing.T) *standardFixture {
	f := newFixture(t)
	s := &standardFixture{fixture: f}
	f.write("Puppetfile", "moduledir 'external'\nmod 'puppetlabs/stdlib'\n", 0o644)
	f.write("README.md", "first\n", 0o644)
	s.first = f.commit("first")

	f.write("README.md", "second\n", 0o644)
	f.write("scripts/run.sh", "#!/bin/sh\necho hi\n", 0o755)
	f.write("manifests/nested/deep.pp", "class deep {}\n", 0o644)
	f.symlink("link", "README.md")
	s.main = f.commit("second")

	f.setRef("refs/heads/dev", s.first)
	f.switchBranch("dev", false)
	f.write("DEV", "dev\n", 0o644)
	s.dev = f.commit("dev")
	f.switchBranch("main", false)

	f.setRef("refs/tags/v1.0", s.first)
	s.annotated = f.annotatedTag("v2.0", s.main)
	f.setRef("refs/custom/keep", s.first)
	return s
}

func mirrorOf(t *testing.T, source string) *Repository {
	t.Helper()
	r, err := Mirror(t.Context(), source, filepath.Join(t.TempDir(), "mirror.git"), RemoteOptions{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func cloneOf(t *testing.T, source string) *Repository {
	t.Helper()
	r, err := Clone(t.Context(), source, filepath.Join(t.TempDir(), "clone"), RemoteOptions{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// fsEntry is the comparable state of an exported file or symlink.
type fsEntry struct {
	Path    string
	Exec    bool
	Link    string
	Content string
}

// snapshot lists all files and symlinks below dir sorted by path.
func snapshot(t *testing.T, dir string) []fsEntry {
	t.Helper()
	var entries []fsEntry
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		require.NoError(t, err)
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		require.NoError(t, err)
		e := fsEntry{Path: filepath.ToSlash(rel)}
		if d.Type()&fs.ModeSymlink != 0 {
			e.Link, err = os.Readlink(path)
			require.NoError(t, err)
		} else {
			fi, err := d.Info()
			require.NoError(t, err)
			e.Exec = fi.Mode()&0o100 != 0
			content, err := os.ReadFile(path)
			require.NoError(t, err)
			e.Content = string(content)
		}
		entries = append(entries, e)
		return nil
	})
	require.NoError(t, err)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries
}

// tarSnapshot lists the files and symlinks of `git archive` output.
func tarSnapshot(t *testing.T, data []byte) []fsEntry {
	t.Helper()
	var entries []fsEntry
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
			return entries
		}
		require.NoError(t, err)
		switch h.Typeflag {
		case tar.TypeSymlink:
			entries = append(entries, fsEntry{Path: h.Name, Link: h.Linkname})
		case tar.TypeReg:
			content, err := io.ReadAll(tr)
			require.NoError(t, err)
			entries = append(entries, fsEntry{Path: h.Name, Exec: h.Mode&0o100 != 0, Content: string(content)})
		}
	}
}

// gitCLI runs the git binary for cross-checks and skips if it is missing.
func gitCLI(t *testing.T, args ...string) []byte {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available for cross-check")
	}
	out, err := exec.Command("git", args...).Output()
	require.NoError(t, err, "git %v", args)
	return out
}
