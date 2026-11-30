package gitmodule

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMirrorCopiesAllRefs(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)

	assert.True(t, r.IsBare())
	branches, err := r.Branches()
	require.NoError(t, err)
	assert.Equal(t, []string{"dev", "main"}, branches)

	tags, err := r.Tags()
	require.NoError(t, err)
	assert.Equal(t, []string{"v1.0", "v2.0"}, tags)

	custom, err := r.Resolve("refs/custom/keep")
	require.NoError(t, err)
	assert.Equal(t, s.first.String(), custom.ID())

	def, err := r.DefaultBranch()
	require.NoError(t, err)
	assert.Equal(t, "main", def)

	url, err := r.RemoteURL()
	require.NoError(t, err)
	assert.Equal(t, s.dir, url)

	cfg, err := r.repo.Config()
	require.NoError(t, err)
	assert.True(t, cfg.Remotes["origin"].Mirror)
	assert.Equal(t, []config.RefSpec{"+refs/*:refs/*"}, cfg.Remotes["origin"].Fetch)
}

func TestMirrorDefaultBranchFollowsRemoteHEAD(t *testing.T) {
	s := newStandardFixture(t)
	require.NoError(t, s.repo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, "refs/heads/dev")))

	def, err := mirrorOf(t, s.dir).DefaultBranch()
	require.NoError(t, err)
	assert.Equal(t, "dev", def)
}

func TestMirrorFailureLeavesNoDirectory(t *testing.T) {
	target := filepath.Join(t.TempDir(), "mirror.git")
	_, err := Mirror(t.Context(), filepath.Join(t.TempDir(), "does-not-exist"), target, RemoteOptions{})
	require.Error(t, err)
	assert.NoDirExists(t, target)
}

func TestMirrorHonoursContextCancellation(t *testing.T) {
	s := newStandardFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Mirror(ctx, s.dir, filepath.Join(t.TempDir(), "mirror.git"), RemoteOptions{})
	require.ErrorIs(t, err, context.Canceled)
}

func TestMirrorFromBareRepository(t *testing.T) {
	s := newStandardFixture(t)
	first := mirrorOf(t, s.dir)
	second := mirrorOf(t, first.Path())

	branches, err := second.Branches()
	require.NoError(t, err)
	assert.Equal(t, []string{"dev", "main"}, branches)
}

func TestUpdateFetchesForcesAndPrunes(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)

	s.write("README.md", "third\n", 0o644)
	third := s.commit("third")
	s.setRef("refs/heads/feature", third)
	s.setRef("refs/heads/dev", s.first) // non fast-forward
	s.deleteRef("refs/custom/keep")
	s.deleteRef("refs/tags/v1.0")

	require.NoError(t, r.Update(t.Context(), RemoteOptions{}))

	branches, err := r.Branches()
	require.NoError(t, err)
	assert.Equal(t, []string{"dev", "feature", "main"}, branches)
	tags, err := r.Tags()
	require.NoError(t, err)
	assert.Equal(t, []string{"v2.0"}, tags)

	for rev, want := range map[string]plumbing.Hash{"main": third, "feature": third, "dev": s.first} {
		got, err := r.Resolve(rev)
		require.NoError(t, err)
		assert.Equal(t, want.String(), got.ID(), rev)
	}
	_, err = r.Resolve("refs/custom/keep")
	assert.ErrorIs(t, err, ErrNotFound)

	// already up to date is not an error
	require.NoError(t, r.Update(t.Context(), RemoteOptions{}))
}

func TestUpdateWorktreeClone(t *testing.T) {
	s := newStandardFixture(t)
	r := cloneOf(t, s.dir)

	s.write("README.md", "third\n", 0o644)
	third := s.commit("third")
	require.NoError(t, r.Update(t.Context(), RemoteOptions{}))

	got, err := r.Resolve("origin/main")
	require.NoError(t, err)
	assert.Equal(t, third.String(), got.ID())
}

func TestUpdateErrors(t *testing.T) {
	t.Run("no remotes", func(t *testing.T) {
		dir := t.TempDir()
		_, err := git.PlainInit(dir, true)
		require.NoError(t, err)
		r, err := Open(dir)
		require.NoError(t, err)
		assert.ErrorContains(t, r.Update(t.Context(), RemoteOptions{}), "no remotes configured")
	})
	t.Run("unreachable remote", func(t *testing.T) {
		s := newStandardFixture(t)
		r := mirrorOf(t, s.dir)
		require.NoError(t, os.RemoveAll(s.dir))
		assert.Error(t, r.Update(t.Context(), RemoteOptions{}))
	})
}

func TestOpen(t *testing.T) {
	s := newStandardFixture(t)

	t.Run("worktree", func(t *testing.T) {
		r, err := Open(s.dir)
		require.NoError(t, err)
		defer func() { _ = r.Close() }()
		assert.False(t, r.IsBare())
		assert.Equal(t, s.dir, r.Path())
	})
	t.Run("bare", func(t *testing.T) {
		r, err := Open(mirrorOf(t, s.dir).Path())
		require.NoError(t, err)
		defer func() { _ = r.Close() }()
		assert.True(t, r.IsBare())
	})
	t.Run("missing", func(t *testing.T) {
		_, err := Open(filepath.Join(t.TempDir(), "nope"))
		assert.ErrorIs(t, err, ErrNotFound)
	})
	t.Run("not a repository", func(t *testing.T) {
		_, err := Open(t.TempDir())
		assert.ErrorIs(t, err, ErrNotFound)
	})
}

func TestRemoteURL(t *testing.T) {
	newRepo := func(t *testing.T, remotes map[string]string) *Repository {
		dir := t.TempDir()
		repo, err := git.PlainInit(dir, true)
		require.NoError(t, err)
		for name, url := range remotes {
			_, err := repo.CreateRemote(&config.RemoteConfig{Name: name, URLs: []string{url}})
			require.NoError(t, err)
		}
		r, err := Open(dir)
		require.NoError(t, err)
		return r
	}

	t.Run("prefers origin", func(t *testing.T) {
		url, err := newRepo(t, map[string]string{"aaa": "https://a/x.git", "origin": "https://o/x.git"}).RemoteURL()
		require.NoError(t, err)
		assert.Equal(t, "https://o/x.git", url)
	})
	t.Run("falls back to first remote by name", func(t *testing.T) {
		url, err := newRepo(t, map[string]string{"zzz": "https://z/x.git", "bbb": "https://b/x.git"}).RemoteURL()
		require.NoError(t, err)
		assert.Equal(t, "https://b/x.git", url)
	})
	t.Run("no remote", func(t *testing.T) {
		_, err := newRepo(t, nil).RemoteURL()
		assert.ErrorIs(t, err, ErrNotFound)
	})
}

func TestDefaultBranchDetachedHEAD(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)
	require.NoError(t, r.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, s.dev)))

	def, err := r.DefaultBranch()
	require.NoError(t, err)
	assert.Equal(t, s.dev.String(), def)
}

func TestBranchesAndTagsEmptyRepository(t *testing.T) {
	dir := t.TempDir()
	_, err := git.PlainInit(dir, true)
	require.NoError(t, err)
	r, err := Open(dir)
	require.NoError(t, err)

	branches, err := r.Branches()
	require.NoError(t, err)
	assert.Empty(t, branches)
	tags, err := r.Tags()
	require.NoError(t, err)
	assert.Empty(t, tags)
}

func TestCloneChecksOutDefaultBranch(t *testing.T) {
	s := newStandardFixture(t)
	r := cloneOf(t, s.dir)

	assert.False(t, r.IsBare())
	assert.FileExists(t, filepath.Join(r.Path(), "scripts", "run.sh"))
	def, err := r.DefaultBranch()
	require.NoError(t, err)
	assert.Equal(t, "main", def)
}

func readWorktreeFile(t *testing.T, r *Repository, name string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(r.Path(), name))
	require.NoError(t, err)
	return string(content)
}

func TestCheckout(t *testing.T) {
	s := newStandardFixture(t)

	t.Run("remote branch becomes tracking branch", func(t *testing.T) {
		r := cloneOf(t, s.dir)
		require.NoError(t, r.Checkout("dev"))

		head, err := r.DefaultBranch()
		require.NoError(t, err)
		assert.Equal(t, "dev", head)
		assert.Equal(t, "dev\n", readWorktreeFile(t, r, "DEV"))

		cfg, err := r.repo.Config()
		require.NoError(t, err)
		require.Contains(t, cfg.Branches, "dev")
		assert.Equal(t, "origin", cfg.Branches["dev"].Remote)
		assert.Equal(t, plumbing.ReferenceName("refs/heads/dev"), cfg.Branches["dev"].Merge)

		// switching back to an existing local branch keeps branch semantics
		require.NoError(t, r.Checkout("main"))
		head, err = r.DefaultBranch()
		require.NoError(t, err)
		assert.Equal(t, "main", head)
		assert.NoFileExists(t, filepath.Join(r.Path(), "DEV"))

		// checking out an existing branch again is a no-op
		require.NoError(t, r.Checkout("dev"))
	})

	detached := map[string]plumbing.Hash{
		"lightweight tag": s.first,
		"annotated tag":   s.main,
		"commit":          s.dev,
	}
	revs := map[string]string{"lightweight tag": "v1.0", "annotated tag": "v2.0", "commit": s.dev.String()}
	for name, want := range detached {
		t.Run(name+" detaches HEAD", func(t *testing.T) {
			r := cloneOf(t, s.dir)
			require.NoError(t, r.Checkout(revs[name]))
			head, err := r.repo.Storer.Reference(plumbing.HEAD)
			require.NoError(t, err)
			assert.Equal(t, plumbing.HashReference, head.Type())
			assert.Equal(t, want, head.Hash())
		})
	}

	t.Run("unknown revision", func(t *testing.T) {
		r := cloneOf(t, s.dir)
		assert.ErrorIs(t, r.Checkout("does-not-exist"), ErrNotFound)
	})
	t.Run("bare repository", func(t *testing.T) {
		r := mirrorOf(t, s.dir)
		assert.ErrorIs(t, r.Checkout("main"), git.ErrIsBareRepository)
	})
	t.Run("local modifications", func(t *testing.T) {
		r := cloneOf(t, s.dir)
		require.NoError(t, os.WriteFile(filepath.Join(r.Path(), "README.md"), []byte("dirty"), 0o644))
		assert.Error(t, r.Checkout("dev"))
	})
	t.Run("ambiguous remote branch", func(t *testing.T) {
		r := cloneOf(t, s.dir)
		_, err := r.repo.CreateRemote(&config.RemoteConfig{Name: "other", URLs: []string{s.dir}})
		require.NoError(t, err)
		require.NoError(t, r.Update(t.Context(), RemoteOptions{}))
		assert.ErrorIs(t, r.Checkout("dev"), ErrNotFound)
	})
	t.Run("tree is not a commit", func(t *testing.T) {
		r := cloneOf(t, s.dir)
		commit, err := r.repo.CommitObject(s.main)
		require.NoError(t, err)
		assert.ErrorContains(t, r.Checkout(commit.TreeHash.String()), "is not a commit")
	})
}

func TestRepairPackedRefs(t *testing.T) {
	const header = "# pack-refs with: peeled fully-peeled sorted \n"
	const a = "1111111111111111111111111111111111111111"
	const b = "2222222222222222222222222222222222222222"
	tests := map[string]struct{ in, want string }{
		"valid file is untouched": {
			in:   header + a + " refs/heads/main\n" + b + " refs/tags/v1\n^" + a + "\n",
			want: header + a + " refs/heads/main\n" + b + " refs/tags/v1\n^" + a + "\n",
		},
		"orphan after header": {
			in:   header + "^" + a + "\n" + b + " refs/tags/v2\n",
			want: header + b + " refs/tags/v2\n",
		},
		"orphan after peeled line": {
			in:   header + b + " refs/tags/v1\n^" + a + "\n^" + a + "\n",
			want: header + b + " refs/tags/v1\n^" + a + "\n",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "packed-refs")
			require.NoError(t, os.WriteFile(path, []byte(tt.in), 0o644))
			r := &Repository{path: dir, gitDir: dir}
			require.NoError(t, r.repairPackedRefs())
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
	t.Run("missing file", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, (&Repository{path: dir, gitDir: dir}).repairPackedRefs())
		assert.NoFileExists(t, filepath.Join(dir, "packed-refs"))
	})
}
