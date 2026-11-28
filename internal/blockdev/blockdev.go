// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.
// https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com

// Package blockdev detects block devices (for example /dev/sda or /dev/disk2)
// and determines their capacity, which os.File.Stat reports as zero.
package blockdev

import (
	"errors"
	"io"
	"io/fs"
	"os"
)

// IsBlockDevice reports whether mode describes a block device. Character
// devices such as /dev/null or /dev/urandom are not block devices.
func IsBlockDevice(mode fs.FileMode) bool {
	return mode&fs.ModeDevice != 0 && mode&fs.ModeCharDevice == 0
}

// IsBlockDevicePath reports whether name refers to a block device.
func IsBlockDevicePath(name string) bool {
	st, err := os.Stat(name)
	return err == nil && IsBlockDevice(st.Mode())
}

// Size returns the capacity of an open block device. A platform-specific
// ioctl is tried first; otherwise the device is sized by seeking to its end.
// The current file position is preserved.
func Size(f *os.File) (int64, error) {
	if n, ok := platformSize(f); ok && n > 0 {
		return n, nil
	}
	cur, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	end, err := f.Seek(0, io.SeekEnd)
	if _, serr := f.Seek(cur, io.SeekStart); err == nil && serr != nil {
		err = serr
	}
	if err != nil {
		return 0, err
	}
	if end <= 0 {
		return 0, errors.New("block device size is unavailable")
	}
	return end, nil
}

// FileSize returns the size of a regular file or block device. It returns
// false for pipes, sockets, character devices, and unsized devices.
func FileSize(f *os.File) (int64, bool) {
	st, err := f.Stat()
	if err != nil {
		return -1, false
	}
	if st.Mode().IsRegular() {
		return st.Size(), true
	}
	if IsBlockDevice(st.Mode()) {
		if n, err := Size(f); err == nil {
			return n, true
		}
	}
	return -1, false
}

// IsRandomAccess reports whether f is a regular file or a block device and
// therefore supports positioned reads without disturbing the stream.
func IsRandomAccess(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && (st.Mode().IsRegular() || IsBlockDevice(st.Mode()))
}
