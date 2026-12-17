//go:build !linux

package sourceroot

import (
	"context"
	"os"
)

func IsCephFile(*os.File) bool                            { return false }
func HintCephHeader(context.Context, string, os.FileInfo) {}
func IsCephPath(string) bool                              { return false }
