//go:build !linux

package sourceroot

import (
	"context"
	"os"
)

func IsCephFile(*os.File) bool                                                    { return false }
func HintCephPlayback(context.Context, string, os.FileInfo, func(*os.File) int64) {}
func IsCephPath(string) bool                                                      { return false }
