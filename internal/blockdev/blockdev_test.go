// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package blockdev

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestIsBlockDevice(t *testing.T) {
	if !IsBlockDevice(fs.ModeDevice | 0660) {
		t.Fatal("a block device mode was not recognized")
	}
	if IsBlockDevice(fs.ModeDevice | fs.ModeCharDevice | 0666) {
		t.Fatal("a character device was treated as a block device")
	}
	if IsBlockDevice(0644) {
		t.Fatal("a regular file was treated as a block device")
	}
}

func TestFileSizeRegular(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, make([]byte, 1234), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if n, ok := FileSize(f); !ok || n != 1234 {
		t.Fatalf("FileSize = %d, %v", n, ok)
	}
	if !IsRandomAccess(f) {
		t.Fatal("a regular file is random access")
	}
	if IsBlockDevicePath(path) {
		t.Fatal("a regular file was reported as a block device")
	}
}

func TestSizePreservesPosition(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, make([]byte, 4096), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Seek(100, 0); err != nil {
		t.Fatal(err)
	}
	n, err := Size(f)
	if err != nil || n != 4096 {
		t.Fatalf("Size = %d, %v", n, err)
	}
	if pos, _ := f.Seek(0, 1); pos != 100 {
		t.Fatalf("position = %d, want 100", pos)
	}
}
