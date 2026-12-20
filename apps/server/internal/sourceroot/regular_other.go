//go:build !linux

package sourceroot

import "os"

// Other platforms always use the portable confined resolver.
func RegularFile(string, string) (string, os.FileInfo) { return "", nil }
