package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	pgdb "github.com/Autumn-27/artex/db"
)

func TestLocalArchiveAvailability(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(taskArchiveRoot(dir), archiveDirMode); err != nil {
		t.Fatal(err)
	}
	path := taskArchivePath(dir, 8, "17")
	item := &pgdb.TaskArchive{ID: 8, TaskID: 17, State: pgdb.ArchiveReady, ArchivePath: path, CompressedSize: 4}
	assertState := func(want string) {
		t.Helper()
		if got := localPackageStatus(dir, item); got != want {
			t.Fatalf("got %q want %q", got, want)
		}
		err := checkLocalArchive(dir, item)
		if want == "present" {
			if err != nil {
				t.Fatal(err)
			}
		} else {
			if !errors.Is(err, errLocalArchive) {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			writeArchiveError(w, err)
			if w.Code != http.StatusConflict {
				t.Fatalf("HTTP %d", w.Code)
			}
		}
	}
	assertState("missing")
	if err := os.WriteFile(path, []byte("ab"), archiveFileMode); err != nil {
		t.Fatal(err)
	}
	assertState("size_mismatch")
	if err := os.WriteFile(path, []byte("abcd"), archiveFileMode); err != nil {
		t.Fatal(err)
	}
	assertState("present")
	item.ArchivePath = filepath.Join(dir, "other")
	assertState("unavailable")
	item.ArchivePath = taskArchiveRoot(dir)
	assertState("unavailable")
}

func TestTaskArchivePackageRejectsInvalidBudgetAndRollsBack(t *testing.T) {
	data := t.TempDir()
	original := filepath.Join(data, "tasks", "17", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(original), archiveDirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, []byte("unchanged"), archiveFileMode); err != nil {
		t.Fatal(err)
	}
	stage, err := stageTaskArchiveFiles(data, 1, "17", 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_ARCHIVE_RESERVE_MIB", "invalid")
	target := taskArchivePath(data, 1, "17")
	if _, _, _, err = writeTaskArchivePackage(target, stage.payload, &pgdb.TaskArchiveSnapshot{}); err == nil {
		t.Fatal("expected error")
	}
	if err := stage.rollback(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(original); err != nil || string(b) != "unchanged" {
		t.Fatalf("rollback %s: %v", b, err)
	}
	for _, p := range []string{target, target + ".partial"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("unexpected package %q: %v", p, err)
		}
	}
}
