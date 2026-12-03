package sandbox

import (
	"os"
	"path/filepath"
	"testing"

	wsys "github.com/tetratelabs/wazero/experimental/sys"
)

func TestWorkspaceRejectsPathsOutsideRoot(t *testing.T) {
	task := t.TempDir()
	root := filepath.Join(task, "files")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	f := writableWorkspace(root)
	for _, name := range []string{"../outside", "nested/../../outside", "/absolute"} {
		if _, errno := f.OpenFile(name, wsys.O_RDWR|wsys.O_CREAT, 0o600); errno == 0 {
			t.Fatalf("accepted path %q", name)
		}
		if errno := f.Rename("inside", name); errno != wsys.EACCES {
			t.Fatalf("rename to %q returned %v", name, errno)
		}
	}
	if errno := f.Symlink("../outside", "inside"); errno == 0 {
		t.Fatal("workspace allowed a symbolic link")
	}
	if errno := f.Link("../outside", "inside"); errno == 0 {
		t.Fatal("workspace allowed a hard link")
	}
}

func TestWorkspaceParentOutsideInput(t *testing.T) {
	base := t.TempDir()
	input := filepath.Join(base, "input")
	nested := filepath.Join(input, "tasks")
	sibling := filepath.Join(base, "input-tasks")
	for _, dir := range []string{input, nested, sibling} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, parent := range []string{input, nested} {
		if err := checkWorkspaceParent(input, parent); err == nil {
			t.Errorf("accepted workspace parent %q reachable from input", parent)
		}
	}
	if err := checkWorkspaceParent(input, sibling); err != nil {
		t.Fatalf("rejected a sibling workspace parent: %v", err)
	}
}
