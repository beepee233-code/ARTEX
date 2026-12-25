package server

import (
	"errors"
	"fmt"
	"os"

	pgdb "github.com/Autumn-27/artex/db"
)

var errLocalArchive = errors.New("本地归档包不可用")

// The database records an export, not the present location of the bytes.
// A successful stat is not proof of integrity: restore still verifies SHA256.
func localPackageStatus(dataDir string, a *pgdb.TaskArchive) string {
	if validateArchivePath(dataDir, a.ArchivePath) != nil {
		return "unavailable"
	}
	info, err := os.Lstat(a.ArchivePath)
	if os.IsNotExist(err) {
		return "missing"
	}
	if err != nil || !info.Mode().IsRegular() {
		return "unavailable"
	}
	if info.Size() == 0 || (a.CompressedSize > 0 && info.Size() != a.CompressedSize) {
		return "size_mismatch"
	}
	return "present"
}

func checkLocalArchive(dir string, a *pgdb.TaskArchive) error {
	switch localPackageStatus(dir, a) {
	case "present":
		return nil
	case "missing":
		return fmt.Errorf("%w，请将归档包放回原目录后重试", errLocalArchive)
	case "size_mismatch":
		return fmt.Errorf("%w，文件大小与记录不符，请检查传输是否完成", errLocalArchive)
	default:
		return errLocalArchive
	}
}

func (s *Server) describeLocalArchive(a *pgdb.TaskArchive) {
	if a.State == pgdb.ArchiveReady {
		a.LocalPackage = localPackageStatus(s.m.dir, a)
	}
}

func (s *Server) queueLocalRestore(id int64) (*pgdb.TaskArchive, error) {
	a, err := s.m.pg.GetTaskArchive(id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, pgdb.ErrTaskArchiveNotFound
	}
	// Let failed jobs retry post-commit cleanup even if the file is gone.
	if a.State == pgdb.ArchiveReady {
		if err := checkLocalArchive(s.m.dir, a); err != nil {
			return nil, err
		}
	}
	return s.m.pg.QueueTaskArchiveRestore(id)
}
