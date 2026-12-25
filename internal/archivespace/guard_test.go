package archivespace

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

func TestArchiveGuardProtectsFloor(t *testing.T) {
	var dst bytes.Buffer
	free := uint64(1024*mib + 4)
	calls := 0
	g := Guard{reserve: 1024 * mib, free: func() (uint64, error) { calls++; return free, nil }}
	w := g.Writer(&dst)
	if _, err := w.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("cd")); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("probes=%d", calls)
	}
	free -= 4
	if n, err := w.Write([]byte("x")); n != 0 || !errors.Is(err, ErrLowSpace) {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if dst.String() != "abcd" {
		t.Fatalf("wrote past floor: %q", dst.String())
	}
	free = 0
	if !errors.Is(g.Check(^uint64(0)), ErrLowSpace) {
		t.Fatal("overflow bypassed floor")
	}
}

func TestArchiveGuardBoundedCreditAndProbeErrors(t *testing.T) {
	var calls int
	g := Guard{reserve: mib, free: func() (uint64, error) {
		calls++
		if calls > 1 {
			return 0, os.ErrPermission
		}
		return 128 * mib, nil
	}}
	if err := g.Check(2 * checkInterval); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(1); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
}

func TestArchiveGuardConfig(t *testing.T) {
	t.Setenv(reserveEnv, "-1")
	if _, err := New(t.TempDir()); err == nil {
		t.Fatal("invalid reserve accepted")
	}
	t.Setenv(reserveEnv, "0")
	g, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var dst bytes.Buffer
	if g.Writer(&dst) != &dst {
		t.Fatal("disabled guard changed writer")
	}
	t.Setenv(reserveEnv, "")
	g, err = New(t.TempDir())
	if err != nil || g.reserve != 1024*mib {
		t.Fatalf("default guard: %v, %v", g, err)
	}
}
