package gitmodule

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"

	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// ExportOptions controls (*Revision).Export.
type ExportOptions struct {
	// Skip is called with the slash separated path of every file relative
	// to the export directory. Returning true omits the file.
	Skip func(path string) bool
}

// Export writes the files of the revision's tree into dir, similar to
// `git --work-tree dir checkout rev -- .` without touching the repository.
// Like git, file permissions are subject to the umask and only the
// executable bit is taken from the tree; symlinks are recreated and
// submodules omitted. Existing files are overwritten. Writes are confined
// to dir, paths escaping it are rejected.
func (v *Revision) Export(dir string, opts ExportOptions) error {
	if v.tree == nil {
		return fmt.Errorf("exporting %s: %s is not a tree-ish", v.name, v.ID())
	}
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return fmt.Errorf("exporting %s: %w", v.name, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("exporting %s: %w", v.name, err)
	}
	defer func() { _ = root.Close() }()

	err = v.tree.Files().ForEach(func(f *object.File) error {
		if opts.Skip != nil && opts.Skip(f.Name) {
			return nil
		}
		if err := root.MkdirAll(path.Dir(f.Name), 0o777); err != nil {
			return err
		}
		if f.Mode == filemode.Symlink {
			return writeSymlink(root, f)
		}
		return writeFile(root, f)
	})
	if err != nil {
		return fmt.Errorf("exporting %s to %s: %w", v.name, dir, err)
	}
	return nil
}

func writeSymlink(root *os.Root, f *object.File) error {
	target, err := f.Contents()
	if err != nil {
		return err
	}
	if err := root.Remove(f.Name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return root.Symlink(target, f.Name)
}

func writeFile(root *os.Root, f *object.File) error {
	perm := os.FileMode(0o666)
	if f.Mode == filemode.Executable {
		perm = 0o777
	}
	r, err := f.Reader()
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	w, err := root.OpenFile(f.Name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, r); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}
