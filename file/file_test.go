package file

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPutCreatesOwnerOnlyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "output.txt")
	if err := Put([]byte("content"), path); err != nil {
		t.Fatalf("put: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("unexpected permissions: %o", info.Mode().Perm())
	}
}

func TestHelpers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested")
	if err := CreateDirIfNotExists(dir, 0o700); err != nil {
		t.Fatalf("create directory: %v", err)
	}
	if err := CreateDirIfNotExists(dir); err != nil {
		t.Fatalf("existing directory: %v", err)
	}
	path := filepath.Join(dir, "archive.tar.gz")
	if !Exists(dir) || Exists(path) {
		t.Fatalf("unexpected existence result for dir=%q path=%q", dir, path)
	}
	if got := FileNameWithoutExtension(path); got != filepath.Join(dir, "archive.tar") {
		t.Fatalf("unexpected filename without extension: %q", got)
	}
}
