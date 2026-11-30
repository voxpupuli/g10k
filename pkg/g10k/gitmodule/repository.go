// Package gitmodule implements the git operations g10k needs to mirror,
// update, inspect and export git repositories, using go-git instead of
// executing the git command line client.
//
// The operations correspond to these git commands:
//
//	Mirror                    git clone --mirror URL DIR
//	Clone                     git clone URL DIR
//	(*Repository).Update      git --git-dir DIR remote update --prune
//	(*Repository).Checkout    git checkout REV
//	(*Repository).RemoteURL   git --git-dir DIR remote -v
//	(*Repository).DefaultBranch  git ls-remote --symref DIR (HEAD line)
//	(*Repository).Branches    git --git-dir DIR branch
//	(*Repository).Tags        git --git-dir DIR tag
//	(*Repository).Resolve     git --git-dir DIR rev-parse --verify 'REV^{object}'
//	(*Revision).ReadFile      git --git-dir DIR show REV:PATH
//	(*Revision).Export        git --git-dir DIR --work-tree TARGET checkout REV -- .
//
// Known, deliberately accepted deviations from the git CLI:
//   - Export writes files like a checkout without index: permissions follow
//     the umask (only the executable bit comes from the tree), the mtime is
//     the export time, submodules are omitted and no gitattributes (e.g.
//     export-ignore, export-subst, eol) are applied.
//   - SSH authentication uses an explicit private key, or the keys of the
//     SSH agent plus the unencrypted default identities in ~/.ssh. Host keys
//     are verified against the known_hosts files. Git credential helpers
//     and ssh_config settings other than Hostname and Port (e.g.
//     IdentityFile, StrictHostKeyChecking, ProxyCommand) are not used.
//   - Checkout refuses to switch when tracked files have local modifications.
package gitmodule

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/osfs"
	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// objectCacheSize bounds the per-repository object cache. g10k opens many
// repositories concurrently, so the go-git default of 96MiB is too large.
const objectCacheSize = 16 * cache.MiByte

// ErrNotFound is returned when a repository, revision or file does not exist.
var ErrNotFound = errors.New("not found")

// Repository is a local git repository, either a bare mirror or a clone
// with a worktree.
type Repository struct {
	path    string
	gitDir  string
	repo    *git.Repository
	storage *filesystem.Storage
}

// Mirror creates a bare mirror of remoteURL in path, like
// `git clone --mirror remoteURL path`.
func Mirror(ctx context.Context, remoteURL, path string, opts RemoteOptions) (*Repository, error) {
	return clone(ctx, remoteURL, path, true, opts)
}

// Clone clones remoteURL into path with a worktree, like
// `git clone remoteURL path`.
func Clone(ctx context.Context, remoteURL, path string, opts RemoteOptions) (*Repository, error) {
	return clone(ctx, remoteURL, path, false, opts)
}

func clone(ctx context.Context, remoteURL, path string, mirror bool, opts RemoteOptions) (*Repository, error) {
	installTransports()
	auth, release, err := authMethod(remoteURL, opts)
	if err != nil {
		return nil, err
	}
	defer release()
	_, err = git.PlainCloneContext(ctx, path, mirror, &git.CloneOptions{
		URL:    remoteURL,
		Auth:   auth,
		Mirror: mirror,
	})
	if err != nil {
		return nil, fmt.Errorf("cloning %s to %s: %w", remoteURL, path, err)
	}
	return Open(path)
}

// Open opens the existing bare or non-bare repository at path.
func Open(path string) (*Repository, error) {
	gitDir := path
	var worktree billy.Filesystem
	if fi, err := os.Stat(filepath.Join(path, git.GitDirName)); err == nil && fi.IsDir() {
		gitDir = filepath.Join(path, git.GitDirName)
		worktree = osfs.New(path)
	}
	storage := filesystem.NewStorage(osfs.New(gitDir), cache.NewObjectLRU(objectCacheSize))
	repo, err := git.Open(storage, worktree)
	if err != nil {
		_ = storage.Close()
		if errors.Is(err, git.ErrRepositoryNotExists) {
			return nil, fmt.Errorf("opening git repository %s: %w: %w", path, ErrNotFound, err)
		}
		return nil, fmt.Errorf("opening git repository %s: %w", path, err)
	}
	return &Repository{path: path, gitDir: gitDir, repo: repo, storage: storage}, nil
}

// Path returns the directory the repository was opened from.
func (r *Repository) Path() string {
	return r.path
}

// Close releases file handles held by the repository.
func (r *Repository) Close() error {
	return r.storage.Close()
}

// IsBare reports whether the repository has no worktree.
func (r *Repository) IsBare() bool {
	_, err := r.repo.Worktree()
	return errors.Is(err, git.ErrIsBareRepository)
}

// Update fetches all configured remotes using their configured refspecs and
// prunes refs that vanished remotely, like `git remote update --prune`.
// For mirrors this updates all refs, including forced updates.
func (r *Repository) Update(ctx context.Context, opts RemoteOptions) error {
	installTransports()
	remotes, err := r.repo.Remotes()
	if err != nil {
		return fmt.Errorf("listing remotes of %s: %w", r.path, err)
	}
	if len(remotes) == 0 {
		return fmt.Errorf("updating %s: no remotes configured", r.path)
	}
	for _, remote := range remotes {
		cfg := remote.Config()
		if len(cfg.URLs) == 0 {
			continue
		}
		auth, release, err := authMethod(cfg.URLs[0], opts)
		if err != nil {
			return err
		}
		err = r.repo.FetchContext(ctx, &git.FetchOptions{
			RemoteName: cfg.Name,
			Auth:       auth,
			Prune:      true,
		})
		release()
		if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
			return fmt.Errorf("updating remote %s of %s: %w", cfg.Name, r.path, err)
		}
	}
	return r.repairPackedRefs()
}

// repairPackedRefs drops peeled lines ("^<hash>") that no longer follow a
// ref line. go-git leaves them behind when it removes a packed annotated tag
// and the git CLI refuses to read such a packed-refs file.
func (r *Repository) repairPackedRefs() error {
	path := filepath.Join(r.gitDir, "packed-refs")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	var out strings.Builder
	afterRef, changed := false, false
	for _, line := range strings.SplitAfter(string(data), "\n") {
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "^"):
			if !afterRef {
				changed = true
				continue
			}
			afterRef = false
		case strings.HasPrefix(line, "#"):
			afterRef = false
		default:
			afterRef = true
		}
		out.WriteString(line)
	}
	if !changed {
		return nil
	}
	tmp := path + ".g10k.tmp"
	if err := os.WriteFile(tmp, []byte(out.String()), 0o644); err != nil {
		return fmt.Errorf("repairing %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("repairing %s: %w", path, err)
	}
	return nil
}

// RemoteURL returns the (first) URL of the origin remote, or of the first
// remote in name order if there is no origin.
func (r *Repository) RemoteURL() (string, error) {
	remotes, err := r.repo.Remotes()
	if err != nil {
		return "", fmt.Errorf("listing remotes of %s: %w", r.path, err)
	}
	sort.Slice(remotes, func(i, j int) bool { return remotes[i].Config().Name < remotes[j].Config().Name })
	for _, preferOrigin := range []bool{true, false} {
		for _, remote := range remotes {
			cfg := remote.Config()
			if (preferOrigin && cfg.Name != git.DefaultRemoteName) || len(cfg.URLs) == 0 {
				continue
			}
			return cfg.URLs[0], nil
		}
	}
	return "", fmt.Errorf("no remote URL configured in %s: %w", r.path, ErrNotFound)
}

// DefaultBranch returns the branch HEAD points to. If HEAD is detached the
// commit hash is returned instead.
func (r *Repository) DefaultBranch() (string, error) {
	head, err := r.repo.Storer.Reference(plumbing.HEAD)
	if err != nil {
		return "", fmt.Errorf("reading HEAD of %s: %w", r.path, err)
	}
	if head.Type() == plumbing.SymbolicReference {
		return strings.TrimPrefix(head.Target().String(), "refs/heads/"), nil
	}
	return head.Hash().String(), nil
}

// Branches returns the sorted names of all local branches (refs/heads/*).
func (r *Repository) Branches() ([]string, error) {
	return r.refNames("refs/heads/")
}

// Tags returns the sorted names of all tags (refs/tags/*).
func (r *Repository) Tags() ([]string, error) {
	return r.refNames("refs/tags/")
}

func (r *Repository) refNames(prefix string) ([]string, error) {
	refs, err := r.repo.References()
	if err != nil {
		return nil, fmt.Errorf("listing references of %s: %w", r.path, err)
	}
	defer refs.Close()
	var names []string
	err = refs.ForEach(func(ref *plumbing.Reference) error {
		if name := ref.Name().String(); strings.HasPrefix(name, prefix) {
			names = append(names, strings.TrimPrefix(name, prefix))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing references of %s: %w", r.path, err)
	}
	sort.Strings(names)
	return names, nil
}

// Checkout switches the worktree to rev, like `git checkout rev`:
//   - an existing local branch is checked out as branch,
//   - a branch only existing on exactly one remote is created as local
//     tracking branch and checked out,
//   - everything else (tags, commits) is checked out as detached HEAD.
func (r *Repository) Checkout(rev string) error {
	wt, err := r.repo.Worktree()
	if err != nil {
		return fmt.Errorf("checkout of %s in %s: %w", rev, r.path, err)
	}
	branch := plumbing.NewBranchReferenceName(rev)
	if _, err := r.repo.Reference(branch, false); err == nil {
		return r.checkout(wt, rev, &git.CheckoutOptions{Branch: branch})
	}

	if remote, hash, ok := r.uniqueRemoteBranch(rev); ok {
		if err := r.checkout(wt, rev, &git.CheckoutOptions{Branch: branch, Hash: hash, Create: true}); err != nil {
			return err
		}
		err := r.repo.CreateBranch(&config.Branch{Name: rev, Remote: remote, Merge: branch})
		if err != nil && !errors.Is(err, git.ErrBranchExists) {
			return fmt.Errorf("configuring tracking branch %s in %s: %w", rev, r.path, err)
		}
		return nil
	}

	revision, err := r.Resolve(rev)
	if err != nil {
		return err
	}
	if revision.commit == nil {
		return fmt.Errorf("checkout of %s in %s: %s is not a commit", rev, r.path, revision.ID())
	}
	return r.checkout(wt, rev, &git.CheckoutOptions{Hash: revision.commit.Hash})
}

func (r *Repository) checkout(wt *git.Worktree, rev string, opts *git.CheckoutOptions) error {
	if err := wt.Checkout(opts); err != nil {
		return fmt.Errorf("checkout of %s in %s: %w", rev, r.path, err)
	}
	return nil
}

func (r *Repository) uniqueRemoteBranch(name string) (string, plumbing.Hash, bool) {
	remotes, err := r.repo.Remotes()
	if err != nil {
		return "", plumbing.ZeroHash, false
	}
	found := ""
	var hash plumbing.Hash
	for _, remote := range remotes {
		remoteName := remote.Config().Name
		ref, err := r.repo.Reference(plumbing.NewRemoteReferenceName(remoteName, name), true)
		if err != nil {
			continue
		}
		if found != "" {
			return "", plumbing.ZeroHash, false
		}
		found, hash = remoteName, ref.Hash()
	}
	return found, hash, found != ""
}
