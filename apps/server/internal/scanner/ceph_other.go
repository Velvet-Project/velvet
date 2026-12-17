//go:build !linux

package scanner

import "os"

func isCephFile(*os.File) bool { return false }
