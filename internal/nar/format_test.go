// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package nar

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math/rand"
	"sync"
	"testing"
	"testing/iotest"
)

const (
	testBlock      = 64 << 10
	testCheckpoint = int64(256 << 10)
)

var (
	errBoom       = errors.New("boom")
	errWriteLimit = errors.New("write limit reached")
)

func testKey() []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = byte(0xa0 ^ i)
	}
	return k
}

func otherKey() []byte {
	k := testKey()
	k[0] ^= 0xff
	return k
}

func buildArchiveWithOptions(t *testing.T, data []byte, opt Options) []byte {
	t.Helper()
	var archive bytes.Buffer
	w, err := NewWriter(&archive, opt)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	n, err := w.Copy(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if n != int64(len(data)) {
		t.Fatalf("Copy returned %d, want %d", n, len(data))
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return archive.Bytes()
}

func corruptCopy(archive []byte, i int) []byte {
	c := append([]byte(nil), archive...)
	c[i] ^= 0xff
	return c
}

type failingReader struct {
	data []byte
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

type limitedWriter struct{ limit, written int }

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.written+len(p) > w.limit {
		return 0, errWriteLimit
	}
	w.written += len(p)
	return len(p), nil
}

func TestRoundTripBoundarySizes(t *testing.T) {
	for _, size := range []int{0, 1, testBlock - 1, testBlock, testBlock + 1, 2 * testBlock, 5*testBlock + 17} {
		for _, encrypted := range []bool{false, true} {
			t.Run(fmt.Sprintf("size=%d/encrypted=%v", size, encrypted), func(t *testing.T) {
				var key []byte
				if encrypted {
					key = testKey()
				}
				data := testData(size)
				archive := buildArchive(t, data, key)
				verifyArchiveStructure(t, archive, int64(size), testBlock, testCheckpoint, encrypted)
				var restored bytes.Buffer
				if err := Decode(bytes.NewReader(archive), &restored, key); err != nil {
					t.Fatalf("Decode: %v", err)
				}
				if !bytes.Equal(restored.Bytes(), data) {
					t.Fatal("restored data differs")
				}
				r, err := Open(bytes.NewReader(archive), int64(len(archive)), key)
				if err != nil {
					t.Fatalf("Open: %v", err)
				}
				defer r.Close()
				if r.Size() != int64(size) {
					t.Fatalf("Size = %d, want %d", r.Size(), size)
				}
				if size > 0 {
					buf := make([]byte, size)
					n, err := r.ReadAt(buf, 0)
					if err != nil || n != size || !bytes.Equal(buf, data) {
						t.Fatalf("full ReadAt = %d, %v", n, err)
					}
				}
				if _, err := r.ReadAt(make([]byte, 1), int64(size)); err != io.EOF {
					t.Fatalf("ReadAt at end returned %v, want EOF", err)
				}
			})
		}
	}
}

func TestDefaultOptionsHeader(t *testing.T) {
	data := testData(1000)
	archive := buildArchiveWithOptions(t, data, Options{})
	verifyArchiveStructure(t, archive, int64(len(data)), 4<<20, 250<<20, false)
}

func TestCheckpointEveryBlock(t *testing.T) {
	data := testData(6 * testBlock)
	archive := buildArchiveWithOptions(t, data, Options{BlockSize: testBlock, CheckpointInterval: testBlock})
	layout := verifyArchiveStructure(t, archive, int64(len(data)), testBlock, testBlock, false)
	if len(layout.blocks) != 6 || layout.indexes != 7 {
		t.Fatalf("blocks=%d indexes=%d, want 6 and 7", len(layout.blocks), layout.indexes)
	}
}

func TestDeterministicPlainOutput(t *testing.T) {
	data := testData(700 << 10)
	a := buildArchive(t, data, nil)
	b := buildArchive(t, data, nil)
	if !bytes.Equal(a, b) {
		t.Fatal("parallel compression produced different archives for identical input")
	}
}

func TestEncryptedArchivesUseUniqueNonces(t *testing.T) {
	data := testData(100 << 10)
	a := buildArchive(t, data, testKey())
	b := buildArchive(t, data, testKey())
	if bytes.Equal(a[24:28], b[24:28]) {
		t.Fatal("two encrypted archives share a nonce prefix")
	}
	if bytes.Equal(a, b) {
		t.Fatal("two encrypted archives are identical")
	}
}

func TestEncryptedArchiveHidesPlaintext(t *testing.T) {
	marker := []byte("NITRO-ARCHIVE-LIVE-SECRET-MARKER")
	data := bytes.Repeat(marker, 4096)
	archive := buildArchive(t, data, testKey())
	if bytes.Contains(archive, marker) {
		t.Fatal("encrypted archive contains plaintext")
	}
	var restored bytes.Buffer
	if err := Decode(bytes.NewReader(archive), &restored, testKey()); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !bytes.Equal(restored.Bytes(), data) {
		t.Fatal("restored data differs")
	}
}

func TestWrongKeyIsRejected(t *testing.T) {
	archive := buildArchive(t, testData(200<<10), testKey())
	if err := Decode(bytes.NewReader(archive), io.Discard, otherKey()); err == nil {
		t.Fatal("Decode accepted the wrong key")
	}
	if _, err := Open(bytes.NewReader(archive), int64(len(archive)), otherKey()); err == nil {
		t.Fatal("Open accepted the wrong key")
	}
	if _, err := Open(bytes.NewReader(archive), int64(len(archive)), nil); err == nil {
		t.Fatal("Open accepted a missing key")
	}
}

func TestNewWriterRejectsInvalidKey(t *testing.T) {
	if _, err := NewWriter(io.Discard, Options{Key: make([]byte, 16)}); err == nil {
		t.Fatal("NewWriter accepted a 16-byte key")
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	var buf bytes.Buffer
	w, err := NewWriter(&buf, Options{BlockSize: testBlock})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	if _, err := w.Copy(bytes.NewReader(testData(100 << 10))); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	n := buf.Len()
	if err := w.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if buf.Len() != n {
		t.Fatal("second Close wrote additional data")
	}
}

func TestRejectsNonArchiveInput(t *testing.T) {
	if err := Decode(bytes.NewReader(nil), io.Discard, nil); err == nil {
		t.Fatal("Decode accepted empty input")
	}
	if err := Decode(bytes.NewReader(make([]byte, 256)), io.Discard, nil); err == nil {
		t.Fatal("Decode accepted zero bytes")
	}
	if _, err := Open(bytes.NewReader(make([]byte, 10)), 10, nil); err == nil {
		t.Fatal("Open accepted a short input")
	}
	if _, err := Open(bytes.NewReader(make([]byte, 256)), 256, nil); err == nil {
		t.Fatal("Open accepted garbage")
	}
}

func TestDecodeDetectsHeaderCorruption(t *testing.T) {
	archive := buildArchive(t, testData(100<<10), nil)
	bad := corruptCopy(archive, 30)
	if err := Decode(bytes.NewReader(bad), io.Discard, nil); err == nil {
		t.Fatal("Decode accepted a damaged header")
	}
	if _, err := Open(bytes.NewReader(bad), int64(len(bad)), nil); err == nil {
		t.Fatal("Open accepted a damaged header")
	}
	bad = append([]byte(nil), archive...)
	binary.LittleEndian.PutUint16(bad[8:10], 99)
	binary.LittleEndian.PutUint32(bad[60:64], crc32.ChecksumIEEE(bad[:60]))
	if err := Decode(bytes.NewReader(bad), io.Discard, nil); err == nil {
		t.Fatal("Decode accepted an unsupported version")
	}
}

func TestDecodeDetectsRecordHeaderCorruption(t *testing.T) {
	archive := buildArchive(t, testData(100<<10), nil)
	bad := corruptCopy(archive, headerSize+12)
	if err := Decode(bytes.NewReader(bad), io.Discard, nil); err == nil {
		t.Fatal("Decode accepted a damaged record header")
	}
}

func TestDecodeDetectsPayloadCorruption(t *testing.T) {
	data := testData(200 << 10)
	encrypted := buildArchive(t, data, testKey())
	bad := corruptCopy(encrypted, headerSize+recordSize+10)
	if err := Decode(bytes.NewReader(bad), io.Discard, testKey()); err == nil {
		t.Fatal("Decode accepted a tampered encrypted block")
	}
	plain := buildArchive(t, data, nil)
	bad = corruptCopy(plain, headerSize+recordSize+10)
	var out bytes.Buffer
	if err := Decode(bytes.NewReader(bad), &out, nil); err == nil && bytes.Equal(out.Bytes(), data) {
		t.Fatal("corrupted plain block went unnoticed")
	} else if err == nil {
		t.Fatal("corrupted plain block decoded without an error")
	}
}

func TestOpenDetectsFinalIndexCorruption(t *testing.T) {
	key := testKey()
	archive := buildArchive(t, testData(300<<10), key)
	footer := archive[len(archive)-footerSize:]
	off := binary.LittleEndian.Uint64(footer[8:16])
	bad := corruptCopy(archive, int(off)+recordSize+3)
	if _, err := Open(bytes.NewReader(bad), int64(len(bad)), key); err == nil {
		t.Fatal("Open accepted a tampered final index")
	}
	bad = append([]byte(nil), archive...)
	binary.LittleEndian.PutUint64(bad[len(bad)-footerSize+8:], uint64(len(bad)))
	if _, err := Open(bytes.NewReader(bad), int64(len(bad)), key); err == nil {
		t.Fatal("Open accepted an invalid final index location")
	}
}

func TestTruncatedArchiveRecovery(t *testing.T) {
	for _, encrypted := range []bool{false, true} {
		t.Run(fmt.Sprintf("encrypted=%v", encrypted), func(t *testing.T) {
			var key []byte
			if encrypted {
				key = testKey()
			}
			data := testData(300 << 10)
			archive := buildArchive(t, data, key)
			layout := verifyArchiveStructure(t, archive, int64(len(data)), testBlock, testCheckpoint, encrypted)
			cuts := []int{headerSize, headerSize + 1, headerSize + recordSize, len(archive) / 3, len(archive) / 2, len(archive) - footerSize - 1, len(archive) - footerSize, len(archive) - 1, len(archive)}
			for _, b := range layout.blocks {
				end := int(b.RecordOffset) + recordSize + int(b.PayloadLength)
				cuts = append(cuts, end-1, end, end+1)
			}
			for _, cut := range cuts {
				if cut < headerSize || cut > len(archive) {
					continue
				}
				var out bytes.Buffer
				if err := Decode(bytes.NewReader(archive[:cut]), &out, key); err != nil {
					t.Fatalf("cut %d: %v", cut, err)
				}
				want := 0
				for _, b := range layout.blocks {
					if int(b.RecordOffset)+recordSize+int(b.PayloadLength) <= cut {
						want += int(b.RawLength)
					}
				}
				if out.Len() != want {
					t.Fatalf("cut %d recovered %d bytes, want %d", cut, out.Len(), want)
				}
				if !bytes.Equal(out.Bytes(), data[:want]) {
					t.Fatalf("cut %d recovered corrupted data", cut)
				}
				if cut < len(archive) {
					if _, err := Open(bytes.NewReader(archive[:cut]), int64(cut), key); err == nil {
						t.Fatalf("Open accepted an archive truncated at %d", cut)
					}
				}
			}
		})
	}
}

func TestReaderConcurrentReads(t *testing.T) {
	data := testData(600 << 10)
	archive := buildArchive(t, data, testKey())
	r, err := Open(bytes.NewReader(archive), int64(len(archive)), testKey())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer r.Close()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			buf := make([]byte, 4096)
			for i := 0; i < 200; i++ {
				off := rng.Int63n(int64(len(data)))
				n := len(buf)
				if rem := len(data) - int(off); n > rem {
					n = rem
				}
				got, err := r.ReadAt(buf[:n], off)
				if err != nil || got != n || !bytes.Equal(buf[:n], data[off:off+int64(n)]) {
					t.Errorf("concurrent ReadAt(%d, %d) = %d, %v", off, n, got, err)
					return
				}
			}
		}(int64(g + 1))
	}
	wg.Wait()
}

func TestReaderEdgeCases(t *testing.T) {
	data := testData(5*testBlock + 123)
	archive := buildArchive(t, data, nil)
	r, err := Open(bytes.NewReader(archive), int64(len(archive)), nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer r.Close()
	if _, err := r.ReadAt(make([]byte, 1), -1); err == nil {
		t.Fatal("negative offset accepted")
	}
	if n, err := r.ReadAt(make([]byte, 1), int64(len(data))); n != 0 || err != io.EOF {
		t.Fatalf("ReadAt past end = %d, %v", n, err)
	}
	if n, err := r.ReadAt(nil, 0); n != 0 || err != nil {
		t.Fatalf("empty ReadAt = %d, %v", n, err)
	}
	buf := make([]byte, 100)
	n, err := r.ReadAt(buf, int64(len(data))-40)
	if n != 40 || err != io.EOF || !bytes.Equal(buf[:40], data[len(data)-40:]) {
		t.Fatalf("partial ReadAt at end = %d, %v", n, err)
	}
	span := make([]byte, 2*testBlock+10)
	n, err = r.ReadAt(span, testBlock-5)
	if err != nil || n != len(span) || !bytes.Equal(span, data[testBlock-5:testBlock-5+len(span)]) {
		t.Fatalf("cross-block ReadAt = %d, %v", n, err)
	}
	before := r.Stats()
	if _, err := r.ReadAt(buf[:10], 7); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadAt(buf[:10], 20); err != nil {
		t.Fatal(err)
	}
	after := r.Stats()
	if after.CacheHits <= before.CacheHits {
		t.Fatalf("expected a cache hit: before=%+v after=%+v", before, after)
	}
	if after.ReadCalls != before.ReadCalls+2 {
		t.Fatalf("ReadCalls = %d, want %d", after.ReadCalls, before.ReadCalls+2)
	}
}

func TestCopyPropagatesReaderError(t *testing.T) {
	w, err := NewWriter(io.Discard, Options{BlockSize: testBlock})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	_, err = w.Copy(&failingReader{data: testData(200 << 10), err: errBoom})
	if !errors.Is(err, errBoom) {
		t.Fatalf("Copy error = %v, want %v", err, errBoom)
	}
	_ = w.Close()
}

func TestCopyPropagatesWriterError(t *testing.T) {
	w, err := NewWriter(&limitedWriter{limit: 4096}, Options{BlockSize: testBlock})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	_, err = w.Copy(bytes.NewReader(testData(400 << 10)))
	if !errors.Is(err, errWriteLimit) {
		t.Fatalf("Copy error = %v, want %v", err, errWriteLimit)
	}
	_ = w.Close()
}

func TestCopyHandlesShortReads(t *testing.T) {
	for name, makeReader := range map[string]func([]byte) io.Reader{
		"half":    func(d []byte) io.Reader { return iotest.HalfReader(iotest.DataErrReader(bytes.NewReader(d))) },
		"onebyte": func(d []byte) io.Reader { return iotest.OneByteReader(bytes.NewReader(d)) },
	} {
		t.Run(name, func(t *testing.T) {
			data := testData(3*testBlock + 9)
			var archive bytes.Buffer
			w, err := NewWriter(&archive, Options{BlockSize: testBlock, CheckpointInterval: testCheckpoint})
			if err != nil {
				t.Fatalf("NewWriter: %v", err)
			}
			if n, err := w.Copy(makeReader(data)); err != nil || n != int64(len(data)) {
				t.Fatalf("Copy = %d, %v", n, err)
			}
			if err := w.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			verifyArchiveStructure(t, archive.Bytes(), int64(len(data)), testBlock, testCheckpoint, false)
			var restored bytes.Buffer
			if err := Decode(iotest.HalfReader(bytes.NewReader(archive.Bytes())), &restored, nil); err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if !bytes.Equal(restored.Bytes(), data) {
				t.Fatal("restored data differs")
			}
		})
	}
}

func TestProgressReporting(t *testing.T) {
	data := testData(10*testBlock + 7)
	var mu sync.Mutex
	var last Progress
	calls := 0
	archive := buildArchiveWithOptions(t, data, Options{BlockSize: testBlock, CheckpointInterval: testCheckpoint, Progress: func(p Progress) {
		mu.Lock()
		defer mu.Unlock()
		last = p
		calls++
	}})
	layout := verifyArchiveStructure(t, archive, int64(len(data)), testBlock, testCheckpoint, false)
	mu.Lock()
	final, n := last, calls
	mu.Unlock()
	workers, threads := CompressionParallelism()
	if n == 0 {
		t.Fatal("progress callback was never called")
	}
	if final.RawBytes != uint64(len(data)) || final.Blocks != uint64(len(layout.blocks)) || final.Indexes != uint64(layout.indexes) {
		t.Fatalf("unexpected final progress %+v", final)
	}
	if final.ArchiveBytes != uint64(len(archive)-footerSize) {
		t.Fatalf("ArchiveBytes = %d, want %d", final.ArchiveBytes, len(archive)-footerSize)
	}
	if final.CompressionWorkers != uint64(workers) || final.CompressionThreads != uint64(threads) {
		t.Fatalf("unexpected parallelism in progress %+v", final)
	}
	if final.CompressionActive != 0 || final.CompressionQueued != 0 || final.CompressionCompleted != uint64(len(layout.blocks)) {
		t.Fatalf("pipeline counters not drained: %+v", final)
	}
	var decoded Progress
	if err := DecodeWithProgress(bytes.NewReader(archive), io.Discard, nil, func(p Progress) { decoded = p }); err != nil {
		t.Fatalf("DecodeWithProgress: %v", err)
	}
	if decoded.RawBytes != uint64(len(data)) || decoded.Blocks != uint64(len(layout.blocks)) || decoded.Indexes != uint64(layout.indexes) || decoded.ArchiveBytes != uint64(len(archive)-footerSize) {
		t.Fatalf("unexpected decode progress %+v", decoded)
	}
}
