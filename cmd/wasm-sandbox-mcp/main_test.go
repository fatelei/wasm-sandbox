package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadModuleUsesConfiguredRoot(t *testing.T) {
	base := t.TempDir()
	modules := filepath.Join(base, "modules")
	if err := os.Mkdir(modules, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside.wasm")
	for _, path := range []string{filepath.Join(modules, "test.wasm"), outside} {
		if err := os.WriteFile(path, []byte("module"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(modules, "link.wasm")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(modules)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if data, err := readModule(root, "test.wasm"); err != nil || string(data) != "module" {
		t.Fatalf("allowed module read = %q, %v", data, err)
	}
	for _, path := range []string{"../outside.wasm", "link.wasm", outside, "test.txt"} {
		if _, err := readModule(root, path); err == nil {
			t.Errorf("readModule accepted %q", path)
		}
	}
}
