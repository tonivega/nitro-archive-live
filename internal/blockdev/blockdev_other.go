//go:build !darwin

// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package blockdev

import "os"

// platformSize is unused on this platform; seeking to the end of a block
// device reports its capacity on Linux.
func platformSize(f *os.File) (int64, bool) {
	_ = f
	return 0, false
}
