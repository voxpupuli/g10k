package gitmodule

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func exportOf(t *testing.T, r *Repository, rev string, opts ExportOptions) string {
	t.Helper()
	v, err := r.Resolve(rev)
	require.NoError(t, err)
	dir := filepath.Join(t.TempDir(), "export")
	require.NoError(t, v.Export(dir, opts))
	return dir
}

func paths(entries []fsEntry) []string {
	var names []string
	for _, e := range entries {
		names = append(names, e.Path)
	}
	return names
}

// treeRepo stores the given entries as a single tree in a fresh bare
// repository and returns it opened together with the tree id.
func treeRepo(t *testing.T, build func(repo *git.Repository) []object.TreeEntry) (*Repository, plumbing.Hash) {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, true)
	require.NoError(t, err)

	tree := &object.Tree{Entries: build(repo)}
	obj := repo.Storer.NewEncodedObject()
	require.NoError(t, tree.Encode(obj))
	treeHash, err := repo.Storer.SetEncodedObject(obj)
	require.NoError(t, err)

	r, err := Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	return r, treeHash
}

func storeBlob(t *testing.T, repo *git.Repository, content string) plumbing.Hash {
	t.Helper()
	obj := repo.Storer.NewEncodedObject()
	obj.SetType(plumbing.BlobObject)
	w, err := obj.Writer()
	require.NoError(t, err)
	_, err = w.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	h, err := repo.Storer.SetEncodedObject(obj)
	require.NoError(t, err)
	return h
}

func TestExport(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)

	assert.Equal(t, []fsEntry{
		{Path: "Puppetfile", Content: "moduledir 'external'\nmod 'puppetlabs/stdlib'\n"},
		{Path: "README.md", Content: "second\n"},
		{Path: "link", Link: "README.md"},
		{Path: "manifests/nested/deep.pp", Content: "class deep {}\n"},
		{Path: "scripts/run.sh", Exec: true, Content: "#!/bin/sh\necho hi\n"},
	}, snapshot(t, exportOf(t, r, "v2.0", ExportOptions{})))
}

func TestExportHonoursUmask(t *testing.T) {
	old := syscall.Umask(0o027)
	defer syscall.Umask(old)

	s := newStandardFixture(t)
	dir := exportOf(t, mirrorOf(t, s.dir), "main", ExportOptions{})

	for path, want := range map[string]os.FileMode{
		"README.md":      0o640,
		"scripts/run.sh": 0o750,
		"scripts":        os.ModeDir | 0o750,
	} {
		fi, err := os.Stat(filepath.Join(dir, path))
		require.NoError(t, err)
		assert.Equal(t, want, fi.Mode(), path)
	}
}

func TestExportRevisions(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)
	commit, err := r.repo.CommitObject(s.first)
	require.NoError(t, err)

	for rev, want := range map[string][]string{
		"main":                   {"Puppetfile", "README.md", "link", "manifests/nested/deep.pp", "scripts/run.sh"},
		"dev":                    {"DEV", "Puppetfile", "README.md"},
		"v1.0":                   {"Puppetfile", "README.md"},
		s.first.String():         {"Puppetfile", "README.md"},
		"refs/custom/keep":       {"Puppetfile", "README.md"},
		commit.TreeHash.String(): {"Puppetfile", "README.md"},
	} {
		assert.Equal(t, want, paths(snapshot(t, exportOf(t, r, rev, ExportOptions{}))), rev)
	}
}

func TestExportSkip(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)

	var seen []string
	dir := exportOf(t, r, "main", ExportOptions{Skip: func(path string) bool {
		seen = append(seen, path)
		return strings.HasPrefix(path, "manifests/") || strings.HasSuffix(path, ".sh")
	}})

	assert.ElementsMatch(t, []string{"Puppetfile", "README.md", "link", "manifests/nested/deep.pp", "scripts/run.sh"}, seen)
	assert.Equal(t, []string{"Puppetfile", "README.md", "link"}, paths(snapshot(t, dir)))
	assert.NoDirExists(t, filepath.Join(dir, "manifests"), "directories are only created for exported files")
}

func TestExportReplacesExistingEntries(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)
	v, err := r.Resolve("main")
	require.NoError(t, err)

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("a much longer stale content"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "link"), []byte("stale"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "unrelated"), []byte("kept"), 0o644))

	require.NoError(t, v.Export(dir, ExportOptions{}))
	require.NoError(t, v.Export(dir, ExportOptions{}), "exporting twice replaces the symlink again")

	content, err := os.ReadFile(filepath.Join(dir, "README.md"))
	require.NoError(t, err)
	assert.Equal(t, "second\n", string(content))
	link, err := os.Readlink(filepath.Join(dir, "link"))
	require.NoError(t, err)
	assert.Equal(t, "README.md", link)
	assert.FileExists(t, filepath.Join(dir, "unrelated"))
}

func TestExportStaysInsideDir(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)
	v, err := r.Resolve("main")
	require.NoError(t, err)

	dir := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "scripts")))

	assert.Error(t, v.Export(dir, ExportOptions{}), "symlinks leading outside are not followed")
	assert.NoFileExists(t, filepath.Join(outside, "run.sh"))
}

func TestExportRejectsUnsafeNames(t *testing.T) {
	r, tree := treeRepo(t, func(repo *git.Repository) []object.TreeEntry {
		return []object.TreeEntry{{Name: "..", Mode: filemode.Regular, Hash: storeBlob(t, repo, "x")}}
	})
	v, err := r.Resolve(tree.String())
	require.NoError(t, err)
	parent := t.TempDir()
	assert.Error(t, v.Export(filepath.Join(parent, "export"), ExportOptions{}))
	assert.NoFileExists(t, filepath.Join(parent, "x"))
}

func TestExportSkipsSubmodules(t *testing.T) {
	r, tree := treeRepo(t, func(repo *git.Repository) []object.TreeEntry {
		return []object.TreeEntry{
			{Name: "file", Mode: filemode.Regular, Hash: storeBlob(t, repo, "x")},
			{Name: "vendor", Mode: filemode.Submodule, Hash: plumbing.NewHash("1111111111111111111111111111111111111111")},
		}
	})
	assert.Equal(t, []string{"file"}, paths(snapshot(t, exportOf(t, r, tree.String(), ExportOptions{}))))
}

func TestExportMatchesGitArchiveContent(t *testing.T) {
	s := newStandardFixture(t)
	s.write("a/very/long/path/name/that/exceeds/the/classic/ustar/limit/of/one/hundred/characters/for/file/names/file.txt", "long", 0o644)
	s.commit("long path")
	r := mirrorOf(t, s.dir)

	for _, rev := range []string{"main", "v2.0", "dev"} {
		want := tarSnapshot(t, gitCLI(t, "--git-dir", r.Path(), "archive", rev))
		got := snapshot(t, exportOf(t, r, rev, ExportOptions{}))
		assert.Equal(t, want, got, rev)
	}
}
