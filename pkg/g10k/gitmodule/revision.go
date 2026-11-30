package gitmodule

import (
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// Revision is a revision resolved in a Repository. It keeps the identity of
// the named object (e.g. the annotated tag object) separate from the commit
// and tree it peels to.
type Revision struct {
	repo   *Repository
	name   string
	id     plumbing.Hash
	commit *object.Commit
	tree   *object.Tree
}

// Resolve resolves rev to an existing object without peeling it, like
// `git rev-parse --verify 'rev^{object}'`. Names are looked up in git's
// order: full object id, <rev>, refs/<rev>, refs/tags/<rev>,
// refs/heads/<rev>, refs/remotes/<rev>, refs/remotes/<rev>/HEAD and
// finally revision expressions and abbreviated object ids.
func (r *Repository) Resolve(rev string) (*Revision, error) {
	if rev == "" {
		return nil, fmt.Errorf("resolving empty revision in %s: %w", r.path, ErrNotFound)
	}
	id, err := r.resolveID(rev)
	if err != nil {
		return nil, fmt.Errorf("resolving revision %q in %s: %w: %w", rev, r.path, ErrNotFound, err)
	}
	obj, err := r.repo.Object(plumbing.AnyObject, id)
	if err != nil {
		return nil, fmt.Errorf("resolving revision %q in %s: %w: %w", rev, r.path, ErrNotFound, err)
	}
	revision := &Revision{repo: r, name: rev, id: id}
	if err := revision.peel(obj); err != nil {
		return nil, fmt.Errorf("resolving revision %q in %s: %w", rev, r.path, err)
	}
	return revision, nil
}

func (r *Repository) resolveID(rev string) (plumbing.Hash, error) {
	if len(rev) == 40 && isHex(rev) {
		return plumbing.NewHash(rev), nil
	}
	for _, name := range []string{
		rev,
		"refs/" + rev,
		"refs/tags/" + rev,
		"refs/heads/" + rev,
		"refs/remotes/" + rev,
		"refs/remotes/" + rev + "/HEAD",
	} {
		ref, err := r.repo.Reference(plumbing.ReferenceName(name), true)
		if err == nil {
			return ref.Hash(), nil
		}
	}
	h, err := r.repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return plumbing.ZeroHash, err
	}
	return *h, nil
}

func (v *Revision) peel(obj object.Object) error {
	for {
		switch o := obj.(type) {
		case *object.Tag:
			target, err := o.Object()
			if err != nil {
				return err
			}
			obj = target
		case *object.Commit:
			tree, err := o.Tree()
			if err != nil {
				return err
			}
			v.commit, v.tree = o, tree
			return nil
		case *object.Tree:
			v.tree = o
			return nil
		default:
			return nil
		}
	}
}

// ID returns the hex object id of the named object, e.g. the tag object for
// annotated tags (`git rev-parse 'rev^{object}'`).
func (v *Revision) ID() string {
	return v.id.String()
}

// Name returns the revision as given to Resolve.
func (v *Revision) Name() string {
	return v.name
}

// CommitID returns the commit the revision peels to, or an empty string if
// it does not point to a commit.
func (v *Revision) CommitID() string {
	if v.commit == nil {
		return ""
	}
	return v.commit.Hash.String()
}

// ReadFile returns the content of path in the revision's tree, like
// `git show rev:path`.
func (v *Revision) ReadFile(path string) ([]byte, error) {
	if v.tree == nil {
		return nil, fmt.Errorf("reading %s from %s: %s is not a tree-ish", path, v.name, v.ID())
	}
	f, err := v.tree.File(path)
	if err != nil {
		if errors.Is(err, object.ErrFileNotFound) || errors.Is(err, object.ErrDirectoryNotFound) {
			return nil, fmt.Errorf("reading %s from %s: %w", path, v.name, ErrNotFound)
		}
		return nil, fmt.Errorf("reading %s from %s: %w", path, v.name, err)
	}
	content, err := f.Contents()
	if err != nil {
		return nil, fmt.Errorf("reading %s from %s: %w", path, v.name, err)
	}
	return []byte(content), nil
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}
