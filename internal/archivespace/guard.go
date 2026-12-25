// Package archivespace protects the local filesystem during task archive I/O.
// A guard belongs to one sequential output stream or one batch of files.
package archivespace

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

const (
	mib           = 1 << 20
	checkInterval = 8 * mib
	reserveEnv    = "ARTEX_ARCHIVE_RESERVE_MIB"
)

var ErrLowSpace = errors.New("任务归档磁盘空间不足")

type Guard struct {
	free    func() (uint64, error)
	reserve uint64
	credit  uint64
}

func New(dir string) (*Guard, error) {
	mb := uint64(1024)
	if value := strings.TrimSpace(os.Getenv(reserveEnv)); value != "" {
		n, err := strconv.ParseUint(value, 10, 44)
		if err != nil {
			return nil, fmt.Errorf("%s 必须为非负整数", reserveEnv)
		}
		mb = n
	}
	g := &Guard{reserve: mb * mib, free: func() (uint64, error) { return available(dir) }}
	if g.reserve != 0 {
		if err := g.Check(1); err != nil {
			return nil, err
		}
		g.credit = 0
	}
	return g, nil
}

// Check accounts for bytes about to be written. It limits statfs calls on
// small writes and always checks large writes before passing them through.
// This is a best-effort floor, not a reservation against other processes.
func (g *Guard) Check(n uint64) error {
	if g.reserve == 0 || n == 0 {
		return nil
	}
	if n > g.credit {
		free, err := g.free()
		if err != nil {
			return fmt.Errorf("无法读取归档磁盘余量: %w", err)
		}
		if free < g.reserve || free-g.reserve < n {
			return fmt.Errorf("%w（可用 %d MiB，需保留 %d MiB，本次写入 %d 字节）", ErrLowSpace, free/mib, g.reserve/mib, n)
		}
		g.credit = min(free-g.reserve, max(uint64(checkInterval), n))
	}
	g.credit -= n
	return nil
}

func (g *Guard) Writer(w io.Writer) io.Writer {
	if g.reserve == 0 {
		return w
	}
	return guardedWriter{g, w}
}

type guardedWriter struct {
	guard *Guard
	dst   io.Writer
}

func (w guardedWriter) Write(p []byte) (int, error) {
	if err := w.guard.Check(uint64(len(p))); err != nil {
		return 0, err
	}
	return w.dst.Write(p)
}
