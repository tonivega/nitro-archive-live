// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package remote

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	appconfig "archive-remote.nitrobutton.com/nitro-archive-live/internal/config"
	"archive-remote.nitrobutton.com/nitro-archive-live/internal/nar"
)

func patternData(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((i*7 + i/1024) % 251)
	}
	return b
}

func newRangeServer(t *testing.T, data []byte) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	unranged := &atomic.Int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("Range") == "" {
			unranged.Add(1)
		}
		http.ServeContent(w, r, "archive.nar", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(srv.Close)
	return srv, unranged
}

func TestHTTPSourceRangeReads(t *testing.T) {
	data := patternData(300000)
	srv, unranged := newRangeServer(t, data)
	src, err := OpenWithConfig(context.Background(), srv.URL+"/archive.nar", appconfig.Defaults())
	if err != nil {
		t.Fatalf("OpenWithConfig: %v", err)
	}
	defer src.Close()
	if src.Size() != int64(len(data)) {
		t.Fatalf("Size = %d, want %d", src.Size(), len(data))
	}
	buf := make([]byte, 1000)
	if n, err := src.ReadAt(buf, 12345); err != nil || n != len(buf) || !bytes.Equal(buf, data[12345:13345]) {
		t.Fatalf("ReadAt = %d, %v", n, err)
	}
	tail := make([]byte, 100)
	n, err := src.ReadAt(tail, int64(len(data))-40)
	if n != 40 || err != io.EOF || !bytes.Equal(tail[:40], data[len(data)-40:]) {
		t.Fatalf("tail ReadAt = %d, %v", n, err)
	}
	if _, err := src.ReadAt(buf, int64(len(data))); err != io.EOF {
		t.Fatalf("ReadAt past end = %v, want EOF", err)
	}
	if unranged.Load() != 0 {
		t.Fatalf("%d GET requests were made without a Range header", unranged.Load())
	}
}

func TestHTTPSourceArchiveRandomAccess(t *testing.T) {
	raw := patternData(700 << 10)
	var archive bytes.Buffer
	w, err := nar.NewWriter(&archive, nar.Options{BlockSize: 64 << 10, CheckpointInterval: 256 << 10})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	if _, err := w.Copy(bytes.NewReader(raw)); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	srv, unranged := newRangeServer(t, archive.Bytes())
	src, err := OpenWithConfig(context.Background(), srv.URL+"/archive.nar", appconfig.Defaults())
	if err != nil {
		t.Fatalf("OpenWithConfig: %v", err)
	}
	defer src.Close()
	r, err := nar.Open(src, src.Size(), nil)
	if err != nil {
		t.Fatalf("nar.Open: %v", err)
	}
	defer r.Close()
	if r.Size() != int64(len(raw)) {
		t.Fatalf("Size = %d, want %d", r.Size(), len(raw))
	}
	for _, off := range []int64{0, 65535, 65536, 300000, int64(len(raw)) - 10} {
		length := 5000
		if rem := int64(len(raw)) - off; int64(length) > rem {
			length = int(rem)
		}
		buf := make([]byte, length)
		n, err := r.ReadAt(buf, off)
		if err != nil || n != length || !bytes.Equal(buf, raw[off:off+int64(length)]) {
			t.Fatalf("ReadAt(%d) = %d, %v", off, n, err)
		}
	}
	var restored bytes.Buffer
	if err := nar.Decode(io.NewSectionReader(src, 0, src.Size()), &restored, nil); err != nil {
		t.Fatalf("Decode over HTTP: %v", err)
	}
	if !bytes.Equal(restored.Bytes(), raw) {
		t.Fatal("HTTP stream decode differs from the original")
	}
	if unranged.Load() != 0 {
		t.Fatalf("%d GET requests were made without a Range header", unranged.Load())
	}
}

func TestHTTPSourceErrors(t *testing.T) {
	missing := httptest.NewServer(http.NotFoundHandler())
	defer missing.Close()
	if _, err := OpenWithConfig(context.Background(), missing.URL+"/x", appconfig.Defaults()); err == nil {
		t.Fatal("a 404 source was accepted")
	}
	data := patternData(5000)
	noRanges := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	}))
	defer noRanges.Close()
	src := &httpSource{client: &http.Client{}, url: noRanges.URL, size: int64(len(data))}
	if _, err := src.ReadAt(make([]byte, 10), 100); err == nil {
		t.Fatal("a server ignoring Range was accepted for a non-zero offset")
	}
}

func TestFileSource(t *testing.T) {
	data := patternData(10000)
	path := filepath.Join(t.TempDir(), "data.bin")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	src, err := OpenWithConfig(context.Background(), path, appconfig.Defaults())
	if err != nil {
		t.Fatalf("OpenWithConfig: %v", err)
	}
	defer src.Close()
	if src.Size() != int64(len(data)) {
		t.Fatalf("Size = %d, want %d", src.Size(), len(data))
	}
	buf := make([]byte, 100)
	if n, err := src.ReadAt(buf, 500); err != nil || n != 100 || !bytes.Equal(buf, data[500:600]) {
		t.Fatalf("ReadAt = %d, %v", n, err)
	}
	if _, err := OpenWithConfig(context.Background(), filepath.Join(t.TempDir(), "missing"), appconfig.Defaults()); err == nil {
		t.Fatal("a missing file was accepted")
	}
}
