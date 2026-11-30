package gitmodule

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolve(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)

	tests := []struct {
		rev      string
		id       plumbing.Hash
		commitID plumbing.Hash
	}{
		{rev: "main", id: s.main, commitID: s.main},
		{rev: "dev", id: s.dev, commitID: s.dev},
		{rev: "HEAD", id: s.main, commitID: s.main},
		{rev: "refs/heads/dev", id: s.dev, commitID: s.dev},
		{rev: "heads/dev", id: s.dev, commitID: s.dev},
		{rev: "v1.0", id: s.first, commitID: s.first},
		{rev: "v2.0", id: s.annotated, commitID: s.main},
		{rev: "tags/v2.0", id: s.annotated, commitID: s.main},
		{rev: "custom/keep", id: s.first, commitID: s.first},
		{rev: s.dev.String(), id: s.dev, commitID: s.dev},
		{rev: s.dev.String()[:10], id: s.dev, commitID: s.dev},
		{rev: "main~1", id: s.first, commitID: s.first},
	}
	for _, tt := range tests {
		t.Run(tt.rev, func(t *testing.T) {
			v, err := r.Resolve(tt.rev)
			require.NoError(t, err)
			assert.Equal(t, tt.id.String(), v.ID())
			assert.Equal(t, tt.commitID.String(), v.CommitID())
			assert.Equal(t, tt.rev, v.Name())
		})
	}
}

func TestResolveTagWinsOverBranch(t *testing.T) {
	s := newStandardFixture(t)
	s.setRef("refs/tags/dev", s.first)
	r := mirrorOf(t, s.dir)

	v, err := r.Resolve("dev")
	require.NoError(t, err)
	assert.Equal(t, s.first.String(), v.ID())
}

func TestResolveRemoteTrackingBranch(t *testing.T) {
	s := newStandardFixture(t)
	r := cloneOf(t, s.dir)

	for _, rev := range []string{"origin/dev", "remotes/origin/dev"} {
		v, err := r.Resolve(rev)
		require.NoError(t, err, rev)
		assert.Equal(t, s.dev.String(), v.ID(), rev)
	}
}

func TestResolveErrors(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)

	for _, rev := range []string{"", "foooooobbaar", strings.Repeat("ab", 20), "main~10"} {
		t.Run(rev, func(t *testing.T) {
			_, err := r.Resolve(rev)
			assert.ErrorIs(t, err, ErrNotFound)
		})
	}
}

func TestResolveTreeAndBlob(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)
	commit, err := r.repo.CommitObject(s.main)
	require.NoError(t, err)

	tree, err := r.Resolve(commit.TreeHash.String())
	require.NoError(t, err)
	assert.Equal(t, commit.TreeHash.String(), tree.ID())
	assert.Empty(t, tree.CommitID())
	content, err := tree.ReadFile("README.md")
	require.NoError(t, err)
	assert.Equal(t, "second\n", string(content))

	f, err := commit.File("README.md")
	require.NoError(t, err)
	blob, err := r.Resolve(f.Hash.String())
	require.NoError(t, err)
	_, err = blob.ReadFile("README.md")
	assert.ErrorContains(t, err, "is not a tree-ish")
	assert.ErrorContains(t, blob.Export(t.TempDir(), ExportOptions{}), "is not a tree-ish")
}

func TestResolveMatchesGitCLI(t *testing.T) {
	s := newStandardFixture(t)
	s.setRef("refs/tags/dev", s.first)
	r := mirrorOf(t, s.dir)

	for _, rev := range []string{"main", "dev", "HEAD", "v1.0", "v2.0", "heads/dev", "custom/keep", s.dev.String()[:8], "main~1"} {
		want := strings.TrimSpace(string(gitCLI(t, "--git-dir", r.Path(), "rev-parse", "--verify", "-q", rev+"^{object}")))
		v, err := r.Resolve(rev)
		require.NoError(t, err, rev)
		assert.Equal(t, want, v.ID(), rev)
	}
}

func TestReadFile(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)

	v, err := r.Resolve("v2.0")
	require.NoError(t, err)

	content, err := v.ReadFile("Puppetfile")
	require.NoError(t, err)
	assert.Equal(t, "moduledir 'external'\nmod 'puppetlabs/stdlib'\n", string(content))

	content, err = v.ReadFile("manifests/nested/deep.pp")
	require.NoError(t, err)
	assert.Equal(t, "class deep {}\n", string(content))

	for _, missing := range []string{"nope", "manifests/nope.pp", "nope/deep.pp"} {
		_, err = v.ReadFile(missing)
		assert.ErrorIs(t, err, ErrNotFound, missing)
	}
}

func TestReadFileMatchesGitCLI(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)
	v, err := r.Resolve("main")
	require.NoError(t, err)

	content, err := v.ReadFile("Puppetfile")
	require.NoError(t, err)
	assert.Equal(t, string(gitCLI(t, "--git-dir", r.Path(), "show", "main:Puppetfile")), string(content))
}

func TestOpenGitCLIMirror(t *testing.T) {
	s := newStandardFixture(t)
	dir := filepath.Join(t.TempDir(), "cli-mirror.git")
	gitCLI(t, "clone", "-q", "--mirror", s.dir, dir)

	r, err := Open(dir)
	require.NoError(t, err)
	defer func() { _ = r.Close() }()

	s.write("README.md", "third\n", 0o644)
	third := s.commit("third")
	require.NoError(t, r.Update(t.Context(), RemoteOptions{}))

	v, err := r.Resolve("main")
	require.NoError(t, err)
	assert.Equal(t, third.String(), v.ID())
	def, err := r.DefaultBranch()
	require.NoError(t, err)
	assert.Equal(t, "main", def)
	url, err := r.RemoteURL()
	require.NoError(t, err)
	assert.Equal(t, s.dir, url)

	gitCLI(t, "--git-dir", dir, "fsck", "--no-progress")
}
