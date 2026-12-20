package sourceroot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRegularFileKernelWalk(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "source")
	if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link/source", "link/../source", "/source", "../source", "link", "."} {
		if _, info := RegularFile(root, name); info != nil {
			t.Fatalf("fast path used for %q", name)
		}
	}
	if _, info := RegularFile(filepath.Join(root, "link"), "source"); info != nil {
		t.Fatal("followed a symlinked root")
	}
	got, info := RegularFile(root, "source")
	if info == nil {
		t.Skip("kernel or sandbox does not allow openat2")
	}
	if got != path || info.Size() != 4 {
		t.Fatal(got, info)
	}
}
