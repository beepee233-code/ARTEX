package archivespace

import (
	"errors"
	"testing"
)

func TestArchiveGuardLinuxLowDisk(t *testing.T) {
	t.Setenv(reserveEnv, "17592186044415")
	if _, err := New(t.TempDir()); !errors.Is(err, ErrLowSpace) {
		t.Fatalf("expected low space, got %v", err)
	}
}
