// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package nar

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"io"
	"math/rand"
	"os"
	"strconv"
	"testing"
	"time"
)

const (
	integrityDefaultSize = int64(100 << 20)
	integrityEncrypted   = int64(16 << 20)
	integritySeed        = uint64(0x4e4954524f415231)
	integrityBlockSize   = 4 << 20
	integrityCheckpoint  = int64(16 << 20)
)

// splitmix64 is a small, well-known PRNG mixing function. Using it as a pure
// function of the stream offset makes every byte reproducible on demand.
func splitmix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// prngByte returns the byte at offset off of the deterministic test stream.
// Seven of every eight MiB use a reduced alphabet (compressible); the eighth
// MiB is raw PRNG output (incompressible).
func prngByte(seed uint64, off int64) byte {
	v := splitmix64(seed + uint64(off>>3))
	b := byte(v >> (8 * uint(off&7)))
	if (off>>20)%8 != 7 {
		b = 'a' + b&0x0f
	}
	return b
}

func fillPRNG(seed uint64, off int64, p []byte) {
	for i := range p {
		p[i] = prngByte(seed, off+int64(i))
	}
}

type prngReader struct {
	seed      uint64
	size, off int64
}

func (r *prngReader) Read(p []byte) (int, error) {
	if r.off >= r.size {
		return 0, io.EOF
	}
	if rem := r.size - r.off; int64(len(p)) > rem {
		p = p[:rem]
	}
	fillPRNG(r.seed, r.off, p)
	r.off += int64(len(p))
	return len(p), nil
}

// prngVerifier compares every written byte with the regenerated original.
type prngVerifier struct {
	seed      uint64
	size, off int64
}

func (v *prngVerifier) Write(p []byte) (int, error) {
	for i, b := range p {
		off := v.off + int64(i)
		if off >= v.size {
			return i, fmt.Errorf("decompressed stream is longer than the original %d bytes", v.size)
		}
		if want := prngByte(v.seed, off); b != want {
			return i, fmt.Errorf("mismatch at offset %d: got 0x%02x, want 0x%02x", off, b, want)
		}
	}
	v.off += int64(len(p))
	return len(p), nil
}

func mib(n int64) string {
	return fmt.Sprintf("%.2f MiB", float64(n)/float64(1<<20))
}

func integritySize(t *testing.T) int64 {
	t.Helper()
	if v := os.Getenv("NAR_INTEGRITY_BYTES"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			t.Fatalf("invalid NAR_INTEGRITY_BYTES %q", v)
		}
		return n
	}
	return integrityDefaultSize
}

type archiveLayout struct {
	blocks           []entry
	indexes          int
	finalIndexOffset uint64
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func verifyIndexPayload(t *testing.T, payload []byte, blocks []entry) {
	t.Helper()
	if len(payload) < 8 {
		t.Fatalf("index payload is too short: %d bytes", len(payload))
	}
	count := binary.LittleEndian.Uint64(payload[:8])
	if count != uint64(len(blocks)) {
		t.Fatalf("index snapshot lists %d blocks, want %d", count, len(blocks))
	}
	if uint64(len(payload)) != 8+count*32 {
		t.Fatalf("index payload length %d does not match %d entries", len(payload), count)
	}
	for i, b := range blocks {
		p := payload[8+i*32:]
		e := entry{
			RawOffset:     binary.LittleEndian.Uint64(p[0:8]),
			RecordOffset:  binary.LittleEndian.Uint64(p[8:16]),
			RawLength:     binary.LittleEndian.Uint32(p[16:20]),
			PayloadLength: binary.LittleEndian.Uint32(p[20:24]),
			Sequence:      binary.LittleEndian.Uint64(p[24:32]),
		}
		if e != b {
			t.Fatalf("index entry %d = %+v, want %+v", i, e, b)
		}
	}
}

// verifyArchiveStructure walks every record of an archive and checks the
// header, record CRCs, sequence numbers, block contiguity, index snapshots,
// the expected checkpoint count, and the footer.
func verifyArchiveStructure(t *testing.T, archive []byte, rawSize int64, blockSize int, checkpoint int64, encrypted bool) archiveLayout {
	t.Helper()
	if len(archive) < headerSize+footerSize {
		t.Fatalf("archive is too short: %d bytes", len(archive))
	}
	h := archive[:headerSize]
	if !bytes.Equal(h[:8], headerMagic[:]) {
		t.Fatalf("bad header magic %q", h[:8])
	}
	if v := binary.LittleEndian.Uint16(h[8:10]); v != version {
		t.Fatalf("header version %d, want %d", v, version)
	}
	if crc32.ChecksumIEEE(h[:60]) != binary.LittleEndian.Uint32(h[60:64]) {
		t.Fatal("header CRC mismatch")
	}
	flags := binary.LittleEndian.Uint16(h[10:12])
	if (flags&flagAESGCM != 0) != encrypted {
		t.Fatalf("encryption flag = %v, want %v", flags&flagAESGCM != 0, encrypted)
	}
	if got := binary.LittleEndian.Uint32(h[12:16]); got != uint32(blockSize) {
		t.Fatalf("header block size %d, want %d", got, blockSize)
	}
	if got := binary.LittleEndian.Uint64(h[16:24]); got != uint64(checkpoint) {
		t.Fatalf("header checkpoint %d, want %d", got, checkpoint)
	}
	if !encrypted && !allZero(h[24:28]) {
		t.Fatal("plain archive has a non-zero nonce prefix")
	}

	var layout archiveLayout
	pos := uint64(headerSize)
	end := uint64(len(archive) - footerSize)
	var seq, raw, lastIndexOffset, lastIndexLength uint64
	lastWasIndex := false
	for pos < end {
		if pos+recordSize > end {
			t.Fatalf("record header at %d overruns the footer", pos)
		}
		rh := archive[pos : pos+recordSize]
		if err := validateRecordHeader(rh); err != nil {
			t.Fatalf("record at %d: %v", pos, err)
		}
		if got := binary.LittleEndian.Uint64(rh[4:12]); got != seq {
			t.Fatalf("record at %d has sequence %d, want %d", pos, got, seq)
		}
		payloadLength := uint64(binary.LittleEndian.Uint32(rh[24:28]))
		if pos+recordSize+payloadLength > end {
			t.Fatalf("record payload at %d overruns the footer", pos)
		}
		payload := archive[pos+recordSize : pos+recordSize+payloadLength]
		switch rh[0] {
		case recBlock:
			rawOffset := binary.LittleEndian.Uint64(rh[12:20])
			rawLength := binary.LittleEndian.Uint32(rh[20:24])
			if rawOffset != raw {
				t.Fatalf("block %d starts at raw offset %d, want %d", len(layout.blocks), rawOffset, raw)
			}
			if rawLength == 0 || rawLength > uint32(blockSize) {
				t.Fatalf("block %d has invalid raw length %d", len(layout.blocks), rawLength)
			}
			layout.blocks = append(layout.blocks, entry{RawOffset: rawOffset, RecordOffset: pos, RawLength: rawLength, PayloadLength: uint32(payloadLength), Sequence: seq})
			raw += uint64(rawLength)
			lastWasIndex = false
		case recIndex:
			if got := binary.LittleEndian.Uint64(rh[12:20]); got != raw {
				t.Fatalf("index at %d has raw offset %d, want %d", pos, got, raw)
			}
			if l := binary.LittleEndian.Uint32(rh[20:24]); l != 0 {
				t.Fatalf("index at %d has raw length %d", pos, l)
			}
			if encrypted {
				if payloadLength != uint64(8+len(layout.blocks)*32+16) {
					t.Fatalf("encrypted index at %d has payload length %d for %d blocks", pos, payloadLength, len(layout.blocks))
				}
			} else {
				verifyIndexPayload(t, payload, layout.blocks)
			}
			layout.indexes++
			lastIndexOffset, lastIndexLength = pos, recordSize+payloadLength
			lastWasIndex = true
		default:
			t.Fatalf("unknown record type %d at %d", rh[0], pos)
		}
		pos += recordSize + payloadLength
		seq++
	}
	if pos != end {
		t.Fatalf("records end at %d, footer starts at %d", pos, end)
	}
	if !lastWasIndex {
		t.Fatal("the last record before the footer is not an index")
	}
	footer := archive[end:]
	if !bytes.Equal(footer[:8], footerMagic[:]) {
		t.Fatalf("bad footer magic %q", footer[:8])
	}
	if got := binary.LittleEndian.Uint64(footer[8:16]); got != lastIndexOffset {
		t.Fatalf("footer index offset %d, want %d", got, lastIndexOffset)
	}
	if got := binary.LittleEndian.Uint64(footer[16:24]); got != lastIndexLength {
		t.Fatalf("footer index length %d, want %d", got, lastIndexLength)
	}
	if raw != uint64(rawSize) {
		t.Fatalf("blocks cover %d raw bytes, want %d", raw, rawSize)
	}
	for i := 0; i+1 < len(layout.blocks); i++ {
		if layout.blocks[i].RawLength != uint32(blockSize) {
			t.Fatalf("block %d is short (%d bytes) but is not the last block", i, layout.blocks[i].RawLength)
		}
	}
	expected := 1
	next := checkpoint
	var r int64
	for _, b := range layout.blocks {
		r += int64(b.RawLength)
		if r >= next {
			expected++
			for next <= r {
				next += checkpoint
			}
		}
	}
	if layout.indexes != expected {
		t.Fatalf("archive has %d index records, want %d", layout.indexes, expected)
	}
	layout.finalIndexOffset = lastIndexOffset
	return layout
}

func runPRNGIntegrity(t *testing.T, size int64, key []byte) {
	t.Helper()
	encrypted := len(key) != 0
	t.Logf("integrity: generating %s of deterministic PRNG data (seed 0x%016x, encrypted=%v)", mib(size), integritySeed, encrypted)
	originalHash := sha256.New()
	if _, err := io.Copy(originalHash, &prngReader{seed: integritySeed, size: size}); err != nil {
		t.Fatalf("hash the original stream: %v", err)
	}
	originalSum := originalHash.Sum(nil)

	var archive bytes.Buffer
	archive.Grow(int(size/2) + (4 << 20))
	var last Progress
	w, err := NewWriter(&archive, Options{BlockSize: integrityBlockSize, CheckpointInterval: integrityCheckpoint, Key: key, Progress: func(p Progress) { last = p }})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	start := time.Now()
	n, err := w.Copy(&prngReader{seed: integritySeed, size: size})
	if err != nil {
		t.Fatalf("compress: %v", err)
	}
	if n != size {
		t.Fatalf("compressed %d bytes, want %d", n, size)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	compressTime := time.Since(start)
	data := archive.Bytes()
	archiveSum := sha256.Sum256(data)
	ratio := 0.0
	if size > 0 {
		ratio = float64(len(data)) / float64(size)
	}
	t.Logf("integrity: compressed %s into %s (ratio %.3f) in %s", mib(size), mib(int64(len(data))), ratio, compressTime.Round(time.Millisecond))
	t.Logf("integrity: archive sha256 %s", hex.EncodeToString(archiveSum[:]))
	if size >= 1<<20 && int64(len(data)) >= size {
		t.Fatalf("compressible sample did not shrink: %d >= %d", len(data), size)
	}

	layout := verifyArchiveStructure(t, data, size, integrityBlockSize, integrityCheckpoint, encrypted)
	t.Logf("integrity: archive structure verified: %d blocks, %d index records, header/record CRCs and footer intact", len(layout.blocks), layout.indexes)
	if last.RawBytes != uint64(size) || last.Blocks != uint64(len(layout.blocks)) || last.Indexes != uint64(layout.indexes) || last.ArchiveBytes != uint64(len(data)-footerSize) {
		t.Fatalf("final progress %+v does not match the archive", last)
	}

	verifier := &prngVerifier{seed: integritySeed, size: size}
	restoredHash := sha256.New()
	start = time.Now()
	if err := Decode(bytes.NewReader(data), io.MultiWriter(verifier, restoredHash), key); err != nil {
		t.Fatalf("decompress: %v", err)
	}
	decompressTime := time.Since(start)
	if verifier.off != size {
		t.Fatalf("decompressed %d bytes, want %d", verifier.off, size)
	}
	restoredSum := restoredHash.Sum(nil)
	t.Logf("integrity: original sha256 %s", hex.EncodeToString(originalSum))
	t.Logf("integrity: restored sha256 %s", hex.EncodeToString(restoredSum))
	if !bytes.Equal(originalSum, restoredSum) {
		t.Fatal("restored SHA-256 differs from the original")
	}
	t.Logf("integrity: streaming decompression in %s matched the original byte for byte", decompressTime.Round(time.Millisecond))

	r, err := Open(bytes.NewReader(data), int64(len(data)), key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer r.Close()
	if r.Size() != size {
		t.Fatalf("reader size %d, want %d", r.Size(), size)
	}
	seqHash := sha256.New()
	if _, err := io.Copy(seqHash, io.NewSectionReader(r, 0, size)); err != nil {
		t.Fatalf("sequential random-access read: %v", err)
	}
	if !bytes.Equal(seqHash.Sum(nil), originalSum) {
		t.Fatal("random-access reader produced a different SHA-256")
	}
	reads := 0
	if size > 0 {
		rng := rand.New(rand.NewSource(42))
		buf := make([]byte, 256<<10)
		want := make([]byte, len(buf))
		for i := 0; i < 64; i++ {
			off := rng.Int63n(size)
			length := 1 + rng.Intn(len(buf))
			if rem := size - off; int64(length) > rem {
				length = int(rem)
			}
			got, err := r.ReadAt(buf[:length], off)
			if got != length || (err != nil && err != io.EOF) {
				t.Fatalf("ReadAt(%d, %d) = %d, %v", off, length, got, err)
			}
			fillPRNG(integritySeed, off, want[:length])
			if !bytes.Equal(buf[:length], want[:length]) {
				t.Fatalf("ReadAt(%d, %d) returned corrupted data", off, length)
			}
			reads++
		}
	}
	t.Logf("integrity: random-access reader verified (full sequential pass and %d random reads)", reads)
}

// TestIntegrity100MBPRNGRoundTrip compresses 100 MiB of PRNG data, verifies the
// compressed archive, decompresses it, and compares it with the original.
func TestIntegrity100MBPRNGRoundTrip(t *testing.T) {
	runPRNGIntegrity(t, integritySize(t), nil)
}

func TestIntegrityEncryptedPRNGRoundTrip(t *testing.T) {
	size := integrityEncrypted
	if s := integritySize(t); s < size {
		size = s
	}
	runPRNGIntegrity(t, size, testKey())
}

func TestPRNGIsDeterministic(t *testing.T) {
	a := make([]byte, 4096)
	b := make([]byte, 4096)
	fillPRNG(integritySeed, 12345, a)
	r := &prngReader{seed: integritySeed, size: 12345 + 4096, off: 12345}
	if _, err := io.ReadFull(iotestOneByte{r}, b); err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("PRNG stream depends on the read pattern")
	}
	fillPRNG(integritySeed+1, 12345, b)
	if bytes.Equal(a, b) {
		t.Fatal("different seeds produced the same stream")
	}
}

type iotestOneByte struct{ r io.Reader }

func (o iotestOneByte) Read(p []byte) (int, error) {
	if len(p) > 1 {
		p = p[:1]
	}
	return o.r.Read(p)
}
