//go:build !linux

package sourceroot

import (
	"context"
	"os"
)

func IsCephFile(*os.File) bool                                                    { return false }
func ScanReadAhead(*os.File) func(int64, int64) error                             { return nil }
func HintCephPlayback(context.Context, string, os.FileInfo, bool, func(*os.File)) {}
func IsCephPath(string) bool                                                      { return false }

func AdvisePlaybackRange(*os.File, int64, int64) error { return nil }

func FollowCephPlayback(context.Context, string, os.FileInfo, func(*os.File)) {}
