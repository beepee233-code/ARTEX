//go:build !linux

package archivespace

// Other platforms keep their existing filesystem error handling.
func available(string) (uint64, error) { return ^uint64(0), nil }
