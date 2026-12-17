package scanner

import (
	"os"

	"golang.org/x/sys/unix"
)

func isCephFile(file *os.File) bool {
	var stat unix.Statfs_t
	return unix.Fstatfs(int(file.Fd()), &stat) == nil && stat.Type == unix.CEPH_SUPER_MAGIC
}
