// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package nar

import (
	"bytes"
	"math/rand"
	"testing"
)

func testData(n int) []byte {
	r := rand.New(rand.NewSource(1))
	data := make([]byte, n)
	for i := range data {
		data[i] = byte(r.Intn(16) * 11)
	}
	return data
}

func buildArchive(t *testing.T, data, key []byte) []byte {
	t.Helper()
	var archive bytes.Buffer
	w, err := NewWriter(&archive, Options{BlockSize: 64 << 10, CheckpointInterval: 256 << 10, Key: key})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	n, err := w.Copy(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if n != int64(len(data)) {
		t.Fatalf("Copy returned %d bytes, want %d", n, len(data))
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return archive.Bytes()
}

func TestRoundTripPlain(t *testing.T) {
	data := testData(500 << 10)
	archive := buildArchive(t, data, nil)
	if len(archive) == 0 {
		t.Fatal("empty archive")
	}
	var restored bytes.Buffer
	if err := Decode(bytes.NewReader(archive), &restored, nil); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !bytes.Equal(restored.Bytes(), data) {
		t.Fatal("restored data does not match the original")
	}
}

func TestRoundTripEncrypted(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	data := testData(300 << 10)
	archive := buildArchive(t, data, key)

	var restored bytes.Buffer
	if err := Decode(bytes.NewReader(archive), &restored, key); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !bytes.Equal(restored.Bytes(), data) {
		t.Fatal("restored data does not match the original")
	}

	var ignored bytes.Buffer
	if err := Decode(bytes.NewReader(archive), &ignored, nil); err == nil {
		t.Fatal("decoding an encrypted archive without a key should fail")
	}
}

func TestReaderRandomAccess(t *testing.T) {
	data := testData(400 << 10)
	archive := buildArchive(t, data, nil)
	r, err := Open(bytes.NewReader(archive), int64(len(archive)), nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer r.Close()
	if r.Size() != int64(len(data)) {
		t.Fatalf("Size = %d, want %d", r.Size(), len(data))
	}
	for _, off := range []int64{0, 1, 64<<10 - 1, 70 << 10, int64(len(data)) - 1000} {
		length := 1000
		if off+int64(length) > int64(len(data)) {
			length = len(data) - int(off)
		}
		buf := make([]byte, length)
		n, err := r.ReadAt(buf, off)
		if err != nil {
			t.Fatalf("ReadAt(%d): %v", off, err)
		}
		if n != length || !bytes.Equal(buf, data[off:off+int64(length)]) {
			t.Fatalf("ReadAt(%d) returned unexpected data", off)
		}
	}
	stats := r.Stats()
	if stats.ReadCalls == 0 || stats.BlockLoads == 0 {
		t.Fatalf("unexpected reader statistics: %+v", stats)
	}
}

func TestCompressionParallelism(t *testing.T) {
	workers, threads := CompressionParallelism()
	if workers < 1 {
		t.Fatalf("workers = %d, want at least 1", workers)
	}
	if threads != compressionThreads {
		t.Fatalf("threads = %d, want %d", threads, compressionThreads)
	}
}
