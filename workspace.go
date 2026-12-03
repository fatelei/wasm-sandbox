package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	wsys "github.com/tetratelabs/wazero/experimental/sys"
	"github.com/tetratelabs/wazero/experimental/sysfs"
	"github.com/tetratelabs/wazero/sys"
)

type workspace struct {
	files   string
	image   string
	mount   string
	guest   string
	unmount func() error
}

func newWorkspace(ctx context.Context, parent, backend string, imageMiB int64) (*workspace, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return nil, errors.New("writable workspaces require Linux or macOS")
	}
	if backend == "fuse" && !fuseWorkspaceSupported {
		return nil, errors.New("FUSE workspace backend is unavailable on this platform")
	}
	if backend == "apfs" && runtime.GOOS != "darwin" {
		return nil, errors.New("APFS image workspaces require macOS")
	}
	parent, err := filepath.Abs(parent)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace parent: %w", err)
	}
	task, err := os.MkdirTemp(parent, "task-")
	if err != nil {
		return nil, fmt.Errorf("create task directory: %w", err)
	}
	if backend == "apfs" {
		return newAPFSWorkspace(ctx, task, imageMiB)
	}
	w := &workspace{files: filepath.Join(task, "files"), mount: filepath.Join(task, "mount")}
	if err := os.Mkdir(w.files, 0o700); err != nil {
		return nil, errors.Join(err, removeEmpty(task))
	}
	if backend == "directory" {
		w.guest = w.files
		return w, nil
	}
	if err := os.Mkdir(w.mount, 0o700); err != nil {
		return nil, errors.Join(err, removeEmpty(w.files, task))
	}
	w.unmount, err = mountWorkspace(w.mount, w.files)
	if err != nil {
		// Use nonrecursive removal, even if a failed mount is still present.
		return nil, errors.Join(err, removeEmpty(w.mount, w.files, task))
	}
	w.guest = w.mount
	return w, nil
}

func checkWorkspaceParent(input, parent string) error {
	if input == "" {
		return nil
	}
	input, err := filepath.EvalSymlinks(input)
	if err != nil {
		return fmt.Errorf("resolve input directory: %w", err)
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return fmt.Errorf("resolve workspace parent: %w", err)
	}
	input, err = filepath.Abs(input)
	if err != nil {
		return err
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(input, parent)
	if err != nil {
		return err
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil
	}
	return errors.New("workspace parent must be outside the read-only input directory")
}

func (w *workspace) close() error {
	if w.unmount == nil {
		return nil
	}
	if err := w.unmount(); err != nil {
		return fmt.Errorf("unmount workspace %q: %w", w.mount, err)
	}
	return removeEmpty(w.mount)
}

func removeEmpty(paths ...string) error {
	var result error
	for _, name := range paths {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	return result
}

// workspaceFS exposes only regular file and directory operations. A workspace
// starts empty and guests cannot create links. The private task tree must remain
// under the runner's exclusive control until unmount.
type workspaceFS struct {
	wsys.UnimplementedFS
	backing wsys.FS
}

func writableWorkspace(dir string) workspaceFS {
	return workspaceFS{backing: sysfs.DirFS(dir)}
}

func workspacePath(name string) (string, wsys.Errno) {
	cleaned := path.Clean(name)
	if !fs.ValidPath(cleaned) {
		return "", wsys.EACCES
	}
	if runtime.GOOS == "darwin" {
		for component := range strings.SplitSeq(cleaned, "/") {
			if strings.EqualFold(component, "..namedfork") {
				return "", wsys.EACCES
			}
		}
	}
	return cleaned, 0
}

func (f workspaceFS) OpenFile(name string, flag wsys.Oflag, perm fs.FileMode) (wsys.File, wsys.Errno) {
	name, errno := workspacePath(name)
	if errno != 0 {
		return nil, errno
	}
	return f.backing.OpenFile(name, flag, perm.Perm())
}

func (f workspaceFS) Stat(name string) (sys.Stat_t, wsys.Errno) {
	name, errno := workspacePath(name)
	if errno != 0 {
		return sys.Stat_t{}, errno
	}
	return f.backing.Stat(name)
}

func (f workspaceFS) Lstat(name string) (sys.Stat_t, wsys.Errno) {
	name, errno := workspacePath(name)
	if errno != 0 {
		return sys.Stat_t{}, errno
	}
	return f.backing.Lstat(name)
}

func (f workspaceFS) Mkdir(name string, perm fs.FileMode) wsys.Errno {
	name, errno := workspacePath(name)
	if errno != 0 {
		return errno
	}
	return f.backing.Mkdir(name, perm.Perm())
}

func (f workspaceFS) Rename(from, to string) wsys.Errno {
	from, errno := workspacePath(from)
	if errno != 0 {
		return errno
	}
	to, errno = workspacePath(to)
	if errno != 0 {
		return errno
	}
	return f.backing.Rename(from, to)
}

func (f workspaceFS) Unlink(name string) wsys.Errno {
	name, errno := workspacePath(name)
	if errno != 0 {
		return errno
	}
	return f.backing.Unlink(name)
}

func (f workspaceFS) Rmdir(name string) wsys.Errno {
	name, errno := workspacePath(name)
	if errno != 0 {
		return errno
	}
	return f.backing.Rmdir(name)
}

func (f workspaceFS) Utimens(name string, atim, mtim int64) wsys.Errno {
	name, errno := workspacePath(name)
	if errno != 0 {
		return errno
	}
	return f.backing.Utimens(name, atim, mtim)
}
