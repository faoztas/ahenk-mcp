// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

//go:build !darwin

package execution

import (
	"os"
	"runtime"
)

func isRunningImage(info os.FileInfo) bool {
	var path string
	switch runtime.GOOS {
	case "linux":
		path = "/proc/self/exe"
	case "freebsd", "dragonfly":
		path = "/proc/curproc/file"
	case "netbsd":
		path = "/proc/curproc/exe"
	case "solaris", "illumos":
		path = "/proc/self/path/a.out"
	default:
		return false
	}
	loaded, err := os.Stat(path)
	return err == nil && os.SameFile(info, loaded)
}
