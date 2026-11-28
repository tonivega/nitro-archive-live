// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"archive-remote.nitrobutton.com/nitro-archive-live/internal/nar"
)

func TestFileHelpersRoundTrip(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.bin")
	data := bytes.Repeat([]byte("nitro-archive-live round trip "), 40000)
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	in, closeIn, err := openInput(src)
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}
	if got := readerSize(in); got != int64(len(data)) {
		t.Fatalf("readerSize = %d, want %d", got, len(data))
	}
	archivePath := filepath.Join(dir, "source.nar")
	out, closeOut, err := openOutput(archivePath)
	if err != nil {
		t.Fatalf("openOutput: %v", err)
	}
	w, err := nar.NewWriter(out, nar.Options{BlockSize: 64 << 10, CheckpointInterval: 256 << 10})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	if _, err := w.Copy(in); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := closeOut(); err != nil {
		t.Fatal(err)
	}
	if err := closeIn(); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(archivePath)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0600 {
			t.Fatalf("archive permissions = %o, want 600", perm)
		}
	}
	ain, closeA, err := openInput(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	restoredPath := filepath.Join(dir, "restored.bin")
	rout, closeR, err := openOutput(restoredPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := nar.Decode(ain, rout, nil); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if err := closeR(); err != nil {
		t.Fatal(err)
	}
	if err := closeA(); err != nil {
		t.Fatal(err)
	}
	restored, err := os.ReadFile(restoredPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored, data) {
		t.Fatal("restored file differs from the original")
	}
}

func TestStdioHelpers(t *testing.T) {
	in, closeIn, err := openInput("-")
	if err != nil || in != os.Stdin {
		t.Fatalf("openInput(-) = %v, %v", in, err)
	}
	if err := closeIn(); err != nil {
		t.Fatal(err)
	}
	out, closeOut, err := openOutput("-")
	if err != nil || out != os.Stdout {
		t.Fatalf("openOutput(-) = %v, %v", out, err)
	}
	if err := closeOut(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openInput(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("openInput accepted a missing file")
	}
}

func TestReaderSize(t *testing.T) {
	if got := readerSize(bytes.NewReader(make([]byte, 77))); got != 77 {
		t.Fatalf("readerSize(bytes.Reader) = %d, want 77", got)
	}
	if got := readerSize(strings.NewReader("abc")); got != 3 {
		t.Fatalf("readerSize(strings.Reader) = %d, want 3", got)
	}
	if got := readerSize(&bytes.Buffer{}); got != -1 {
		t.Fatalf("readerSize(bytes.Buffer) = %d, want -1", got)
	}
}

func TestFormatBytesNegative(t *testing.T) {
	if got := formatBytes(-2048); got != "-2.00KiB" {
		t.Fatalf("formatBytes(-2048) = %q", got)
	}
	if got := formatBytes(1 << 40); got != "1.00TiB" {
		t.Fatalf("formatBytes(1TiB) = %q", got)
	}
}

func TestProgressSummary(t *testing.T) {
	var buf bytes.Buffer
	old := stderrWriter
	stderrWriter = &buf
	defer func() { stderrWriter = old }()
	p := newOperationProgress("compression", 10)
	if _, err := io.Copy(io.Discard, p.wrapReader(bytes.NewReader(make([]byte, 10)))); err != nil {
		t.Fatal(err)
	}
	if _, err := p.wrapWriter(io.Discard).Write(make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	p.archiveProgress(nar.Progress{RawBytes: 10, ArchiveBytes: 5, Blocks: 1, Indexes: 1, CompressionWorkers: 2, CompressionThreads: 2})
	p.close()
	out := buf.String()
	for _, want := range []string{"compression summary 100.0%", "eta=0s", "blocks=1", "indexes=1", "output=5B", "ratio=0.500", "workers=2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("summary %q does not contain %q", out, want)
		}
	}
}
