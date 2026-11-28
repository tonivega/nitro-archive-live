//go:build !linux && !darwin

// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.
// https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com

package mount

import (
	"fmt"
	"runtime"

	"archive-remote.nitrobutton.com/nitro-archive-live/internal/nar"
)

// Run reports that FUSE mounting is unavailable on this platform.
func Run(archive *nar.Reader, mountPoint string) error {
	return RunWithLogger(archive, mountPoint, nil)
}

// RunWithLogger reports that FUSE mounting is unavailable on this platform.
func RunWithLogger(archive *nar.Reader, mountPoint string, logger func(string, ...any)) error {
	_ = archive
	_ = logger
	return fmt.Errorf("cannot mount %q: FUSE mounting is not supported on %s/%s", mountPoint, runtime.GOOS, runtime.GOARCH)
}
