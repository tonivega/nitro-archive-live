//go:build darwin

// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package blockdev

import (
	"os"
	"syscall"
	"unsafe"
)

const (
	dkiocGetBlockSize  = 0x40046418 // _IOR('d', 24, uint32_t)
	dkiocGetBlockCount = 0x40086419 // _IOR('d', 25, uint64_t)
)

func platformSize(f *os.File) (int64, bool) {
	var blockSize uint32
	var blockCount uint64
	fd := f.Fd()
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, dkiocGetBlockSize, uintptr(unsafe.Pointer(&blockSize))); e != 0 {
		return 0, false
	}
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, dkiocGetBlockCount, uintptr(unsafe.Pointer(&blockCount))); e != 0 {
		return 0, false
	}
	return int64(blockSize) * int64(blockCount), true
}
