// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.
// https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com

// Package nar implements the NitroArchive streaming, seekable archive format.
package nar

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/klauspost/compress/zstd"
)

const (
	headerSize = 64
	recordSize = 32
	footerSize = 24
	version    = 1
	recBlock   = 1
	recIndex   = 2
	flagAESGCM = 1

	// Each block encoder uses two internal Zstandard threads. The block worker
	// count is derived from GOMAXPROCS so the combined pipeline uses the
	// processor resources available to this process without needless oversubscription.
	compressionThreads = 2
)

var (
	headerMagic = [8]byte{'N', 'I', 'T', 'R', 'O', 'A', 'R', '1'}
	footerMagic = [8]byte{'N', 'A', 'R', 'F', 'O', 'O', 'T', '1'}
)

type Progress struct {
	RawBytes          uint64
	ArchiveBytes      uint64
	Blocks            uint64
	Indexes           uint64
	CompressionWorkers   uint64
	CompressionThreads   uint64
	CompressionActive    uint64
	CompressionQueued    uint64
	CompressionCompleted uint64
}

type Options struct {
	BlockSize          int
	CheckpointInterval int64
	Key                []byte
	Progress           func(Progress)
}

type entry struct {
	RawOffset    uint64
	RecordOffset uint64
	RawLength    uint32
	PayloadLength uint32
	Sequence     uint64
}

type Writer struct {
	out        io.Writer
	encoders   []*zstd.Encoder
	workers    int
	aead       cipher.AEAD
	nonce      [4]byte
	blockSize  int
	checkpoint int64
	nextIndex  int64
	offset     uint64
	rawOffset  uint64
	sequence   uint64
	entries    []entry
	indexes    uint64
	progress   func(Progress)
	closed     bool

	progressMu          sync.Mutex
	progressRaw         atomic.Uint64
	progressArchive     atomic.Uint64
	progressBlocks      atomic.Uint64
	progressIndexes     atomic.Uint64
	compressionActive   atomic.Uint64
	compressionQueued   atomic.Uint64
	compressionCompleted atomic.Uint64
}

// CompressionParallelism returns the block worker count and the number of
// internal Zstandard threads used by each worker for the current process.
func CompressionParallelism() (workers, threads int) {
	processors := runtime.GOMAXPROCS(0)
	workers = (processors + compressionThreads - 1) / compressionThreads
	if workers < 1 {
		workers = 1
	}
	return workers, compressionThreads
}

func NewWriter(out io.Writer, opt Options) (*Writer, error) {
	if opt.BlockSize <= 0 {
		opt.BlockSize = 4 << 20
	}
	if opt.CheckpointInterval <= 0 {
		opt.CheckpointInterval = 250 << 20
	}
	if opt.BlockSize > int(^uint32(0)) {
		return nil, errors.New("block size exceeds format limit")
	}
	workers, _ := CompressionParallelism()
	w := &Writer{out: out, workers: workers, blockSize: opt.BlockSize, checkpoint: opt.CheckpointInterval, nextIndex: opt.CheckpointInterval, progress: opt.Progress}
	w.encoders = make([]*zstd.Encoder, workers)
	for i := range w.encoders {
		enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBestCompression), zstd.WithEncoderConcurrency(compressionThreads))
		if err != nil {
			w.closeEncoders()
			return nil, err
		}
		w.encoders[i] = enc
	}
	if len(opt.Key) != 0 {
		if len(opt.Key) != 32 {
			w.closeEncoders()
			return nil, errors.New("AES-256 key must contain exactly 32 bytes")
		}
		block, err := aes.NewCipher(opt.Key)
		if err != nil {
			w.closeEncoders()
			return nil, err
		}
		w.aead, err = cipher.NewGCM(block)
		if err != nil {
			w.closeEncoders()
			return nil, err
		}
		if _, err = io.ReadFull(rand.Reader, w.nonce[:]); err != nil {
			w.closeEncoders()
			return nil, err
		}
	}
	h := make([]byte, headerSize)
	copy(h, headerMagic[:])
	binary.LittleEndian.PutUint16(h[8:10], version)
	if w.aead != nil {
		binary.LittleEndian.PutUint16(h[10:12], flagAESGCM)
	}
	binary.LittleEndian.PutUint32(h[12:16], uint32(opt.BlockSize))
	binary.LittleEndian.PutUint64(h[16:24], uint64(opt.CheckpointInterval))
	copy(h[24:28], w.nonce[:])
	binary.LittleEndian.PutUint32(h[60:64], crc32.ChecksumIEEE(h[:60]))
	if err := w.write(h); err != nil {
		w.closeEncoders()
		return nil, err
	}
	w.reportProgress()
	return w, nil
}

func (w *Writer) closeEncoders() {
	for i, enc := range w.encoders {
		if enc != nil {
			enc.Close()
			w.encoders[i] = nil
		}
	}
}

func (w *Writer) write(p []byte) error {
	n, err := w.out.Write(p)
	w.offset += uint64(n)
	w.progressArchive.Store(w.offset)
	if err == nil && n != len(p) {
		return io.ErrShortWrite
	}
	return err
}

func (w *Writer) nonceFor(seq uint64) []byte {
	n := make([]byte, 12)
	copy(n, w.nonce[:])
	binary.LittleEndian.PutUint64(n[4:], seq)
	return n
}

func makeRecordHeader(kind byte, seq, rawOffset uint64, rawLength, payloadLength uint32) []byte {
	h := make([]byte, recordSize)
	h[0] = kind
	binary.LittleEndian.PutUint64(h[4:12], seq)
	binary.LittleEndian.PutUint64(h[12:20], rawOffset)
	binary.LittleEndian.PutUint32(h[20:24], rawLength)
	binary.LittleEndian.PutUint32(h[24:28], payloadLength)
	binary.LittleEndian.PutUint32(h[28:32], crc32.ChecksumIEEE(h[:28]))
	return h
}

func (w *Writer) writeRecord(kind byte, rawOffset uint64, rawLength uint32, plain []byte) (entry, error) {
	seq := w.sequence
	w.sequence++
	payloadLength := len(plain)
	if w.aead != nil {
		payloadLength += w.aead.Overhead()
	}
	if uint64(payloadLength) > uint64(^uint32(0)) {
		return entry{}, errors.New("record payload exceeds format limit")
	}
	h := makeRecordHeader(kind, seq, rawOffset, rawLength, uint32(payloadLength))
	payload := plain
	if w.aead != nil {
		payload = w.aead.Seal(nil, w.nonceFor(seq), plain, h)
	}
	e := entry{RawOffset: rawOffset, RecordOffset: w.offset, RawLength: rawLength, PayloadLength: uint32(payloadLength), Sequence: seq}
	if err := w.write(h); err != nil {
		return entry{}, err
	}
	if err := w.write(payload); err != nil {
		return entry{}, err
	}
	return e, nil
}

func (w *Writer) reportProgress() {
	if w.progress == nil {
		return
	}
	w.progressMu.Lock()
	defer w.progressMu.Unlock()
	w.progress(Progress{
		RawBytes: w.progressRaw.Load(), ArchiveBytes: w.progressArchive.Load(),
		Blocks: w.progressBlocks.Load(), Indexes: w.progressIndexes.Load(),
		CompressionWorkers: uint64(w.workers), CompressionThreads: compressionThreads,
		CompressionActive: w.compressionActive.Load(), CompressionQueued: w.compressionQueued.Load(),
		CompressionCompleted: w.compressionCompleted.Load(),
	})
}

func (w *Writer) writeIndex() (uint64, uint64, error) {
	payload := make([]byte, 8+len(w.entries)*32)
	binary.LittleEndian.PutUint64(payload[:8], uint64(len(w.entries)))
	for i, e := range w.entries {
		p := payload[8+i*32:]
		binary.LittleEndian.PutUint64(p[0:8], e.RawOffset)
		binary.LittleEndian.PutUint64(p[8:16], e.RecordOffset)
		binary.LittleEndian.PutUint32(p[16:20], e.RawLength)
		binary.LittleEndian.PutUint32(p[20:24], e.PayloadLength)
		binary.LittleEndian.PutUint64(p[24:32], e.Sequence)
	}
	start := w.offset
	_, err := w.writeRecord(recIndex, w.rawOffset, 0, payload)
	if err == nil {
		w.indexes++
		w.progressIndexes.Store(w.indexes)
		w.reportProgress()
	}
	return start, w.offset - start, err
}

// Copy reads input incrementally, compresses independent blocks concurrently,
// emits them in original input order, and periodically emits complete index snapshots.
func (w *Writer) Copy(in io.Reader) (int64, error) {
	type compressionJob struct {
		order     uint64
		rawOffset uint64
		data      []byte
	}
	type compressionResult struct {
		order      uint64
		rawOffset  uint64
		rawLength  uint32
		compressed []byte
	}

	window := w.workers * 2
	if window < 2 {
		window = 2
	}
	jobs := make(chan compressionJob, window)
	results := make(chan compressionResult, window)
	var workers sync.WaitGroup
	for _, encoder := range w.encoders {
		workers.Add(1)
		go func(enc *zstd.Encoder) {
			defer workers.Done()
			for job := range jobs {
				w.compressionQueued.Add(^uint64(0))
				w.compressionActive.Add(1)
				w.reportProgress()
				compressed := enc.EncodeAll(job.data, nil)
				w.compressionActive.Add(^uint64(0))
				w.compressionCompleted.Add(1)
				w.reportProgress()
				results <- compressionResult{order: job.order, rawOffset: job.rawOffset, rawLength: uint32(len(job.data)), compressed: compressed}
			}
		}(encoder)
	}

	stopWorkers := func() {
		close(jobs)
		workers.Wait()
	}
	pending := make(map[uint64]compressionResult, window)
	var total int64
	var submitOffset uint64
	var submitted, next uint64
	inFlight := 0
	inputDone := false
	var inputErr error

	for !inputDone || inFlight > 0 {
		for !inputDone && inFlight < window {
			data := make([]byte, w.blockSize)
			n, err := io.ReadFull(in, data)
			if n > 0 {
				data = data[:n]
				job := compressionJob{order: submitted, rawOffset: submitOffset, data: data}
				w.compressionQueued.Add(1)
				jobs <- job
				w.reportProgress()
				submitted++
				submitOffset += uint64(n)
				inFlight++
			}
			if err != nil {
				inputDone = true
				if err != io.EOF && err != io.ErrUnexpectedEOF {
					inputErr = err
				}
			}
		}
		if inFlight == 0 {
			break
		}

		result := <-results
		inFlight--
		pending[result.order] = result
		for {
			ready, ok := pending[next]
			if !ok {
				break
			}
			delete(pending, next)
			e, err := w.writeRecord(recBlock, ready.rawOffset, ready.rawLength, ready.compressed)
			if err != nil {
				stopWorkers()
				return total, err
			}
			w.entries = append(w.entries, e)
			w.rawOffset += uint64(ready.rawLength)
			total += int64(ready.rawLength)
			w.progressRaw.Store(w.rawOffset)
			w.progressBlocks.Store(uint64(len(w.entries)))
			w.reportProgress()
			if int64(w.rawOffset) >= w.nextIndex {
				if _, _, err = w.writeIndex(); err != nil {
					stopWorkers()
					return total, err
				}
				for w.nextIndex <= int64(w.rawOffset) {
					w.nextIndex += w.checkpoint
				}
			}
			next++
		}
	}
	stopWorkers()
	if inputErr != nil {
		return total, inputErr
	}
	return total, nil
}

func (w *Writer) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	defer w.closeEncoders()
	indexOffset, indexLength, err := w.writeIndex()
	if err != nil {
		return err
	}
	f := make([]byte, footerSize)
	copy(f, footerMagic[:])
	binary.LittleEndian.PutUint64(f[8:16], indexOffset)
	binary.LittleEndian.PutUint64(f[16:24], indexLength)
	return w.write(f)
}

type format struct {
	aead  cipher.AEAD
	nonce [4]byte
}

func parseHeader(h, key []byte) (format, error) {
	var f format
	if len(h) != headerSize || string(h[:8]) != string(headerMagic[:]) {
		return f, errors.New("not a NitroArchive file")
	}
	if binary.LittleEndian.Uint16(h[8:10]) != version {
		return f, errors.New("unsupported NitroArchive version")
	}
	if crc32.ChecksumIEEE(h[:60]) != binary.LittleEndian.Uint32(h[60:64]) {
		return f, errors.New("damaged archive header")
	}
	copy(f.nonce[:], h[24:28])
	if binary.LittleEndian.Uint16(h[10:12])&flagAESGCM != 0 {
		if len(key) != 32 {
			return f, errors.New("archive is encrypted; provide a 32-byte AES-256 key")
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return f, err
		}
		f.aead, err = cipher.NewGCM(block)
		if err != nil {
			return f, err
		}
	}
	return f, nil
}

func (f format) open(h, payload []byte) ([]byte, error) {
	if f.aead == nil {
		return payload, nil
	}
	seq := binary.LittleEndian.Uint64(h[4:12])
	n := make([]byte, 12)
	copy(n, f.nonce[:])
	binary.LittleEndian.PutUint64(n[4:], seq)
	return f.aead.Open(nil, n, payload, h)
}

func validateRecordHeader(h []byte) error {
	if len(h) != recordSize || crc32.ChecksumIEEE(h[:28]) != binary.LittleEndian.Uint32(h[28:32]) {
		return errors.New("damaged record header")
	}
	return nil
}

// Decode streams all complete data blocks to out. A truncated tail is ignored so complete blocks remain recoverable.
func Decode(in io.Reader, out io.Writer, key []byte) error {
	return DecodeWithProgress(in, out, key, nil)
}

func DecodeWithProgress(in io.Reader, out io.Writer, key []byte, progress func(Progress)) error {
	br := bufio.NewReader(in)
	h := make([]byte, headerSize)
	if _, err := io.ReadFull(br, h); err != nil {
		return err
	}
	f, err := parseHeader(h, key)
	if err != nil {
		return err
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer dec.Close()
	stats := Progress{ArchiveBytes: headerSize}
	for {
		prefix, err := br.Peek(8)
		if err == io.EOF || err == bufio.ErrBufferFull || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
		if string(prefix) == string(footerMagic[:]) {
			return nil
		}
		rh := make([]byte, recordSize)
		if _, err = io.ReadFull(br, rh); err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		} else if err != nil {
			return err
		}
		if err = validateRecordHeader(rh); err != nil {
			return err
		}
		payload := make([]byte, binary.LittleEndian.Uint32(rh[24:28]))
		if _, err = io.ReadFull(br, payload); err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		} else if err != nil {
			return err
		}
		stats.ArchiveBytes += uint64(recordSize + len(payload))
		plain, err := f.open(rh, payload)
		if err != nil {
			return fmt.Errorf("decrypt record: %w", err)
		}
		if rh[0] != recBlock {
			if rh[0] == recIndex { stats.Indexes++ }
			if progress != nil { progress(stats) }
			continue
		}
		raw, err := dec.DecodeAll(plain, nil)
		if err != nil {
			return fmt.Errorf("decompress block: %w", err)
		}
		if len(raw) != int(binary.LittleEndian.Uint32(rh[20:24])) {
			return errors.New("decompressed block has an invalid length")
		}
		if _, err = out.Write(raw); err != nil {
			return err
		}
		stats.RawBytes += uint64(len(raw))
		stats.Blocks++
		if progress != nil { progress(stats) }
	}
}

type Reader struct {
	source io.ReaderAt
	format format
	dec    *zstd.Decoder
	blocks []entry
	size   int64
	mu     sync.Mutex
	cached int
	data       []byte
	readCalls  uint64
	blockLoads uint64
	cacheHits  uint64
	readBytes  uint64
}

type ReaderStats struct {
	ReadCalls  uint64
	BlockLoads uint64
	CacheHits  uint64
	ReadBytes  uint64
}

func Open(source io.ReaderAt, size int64, key []byte) (*Reader, error) {
	if size < headerSize+footerSize {
		return nil, errors.New("archive is too short")
	}
	h := make([]byte, headerSize)
	if _, err := source.ReadAt(h, 0); err != nil {
		return nil, err
	}
	f, err := parseHeader(h, key)
	if err != nil {
		return nil, err
	}
	footer := make([]byte, footerSize)
	if _, err = source.ReadAt(footer, size-footerSize); err != nil {
		return nil, err
	}
	if string(footer[:8]) != string(footerMagic[:]) {
		return nil, errors.New("complete final index is unavailable")
	}
	indexOffset := binary.LittleEndian.Uint64(footer[8:16])
	indexLength := binary.LittleEndian.Uint64(footer[16:24])
	if indexLength < recordSize || indexOffset+indexLength > uint64(size-footerSize) {
		return nil, errors.New("invalid final index location")
	}
	rh := make([]byte, recordSize)
	if _, err = source.ReadAt(rh, int64(indexOffset)); err != nil {
		return nil, err
	}
	if err = validateRecordHeader(rh); err != nil || rh[0] != recIndex {
		return nil, errors.New("invalid final index record")
	}
	payloadLength := binary.LittleEndian.Uint32(rh[24:28])
	if uint64(recordSize)+uint64(payloadLength) != indexLength {
		return nil, errors.New("invalid final index length")
	}
	payload := make([]byte, payloadLength)
	if _, err = source.ReadAt(payload, int64(indexOffset)+recordSize); err != nil {
		return nil, err
	}
	payload, err = f.open(rh, payload)
	if err != nil {
		return nil, fmt.Errorf("decrypt index: %w", err)
	}
	if len(payload) < 8 {
		return nil, errors.New("invalid index")
	}
	count := binary.LittleEndian.Uint64(payload[:8])
	if count > uint64((len(payload)-8)/32) || 8+count*32 != uint64(len(payload)) {
		return nil, errors.New("invalid index entries")
	}
	blocks := make([]entry, int(count))
	var rawSize uint64
	for i := range blocks {
		p := payload[8+i*32:]
		blocks[i] = entry{
			RawOffset: binary.LittleEndian.Uint64(p[0:8]), RecordOffset: binary.LittleEndian.Uint64(p[8:16]),
			RawLength: binary.LittleEndian.Uint32(p[16:20]), PayloadLength: binary.LittleEndian.Uint32(p[20:24]), Sequence: binary.LittleEndian.Uint64(p[24:32]),
		}
		if blocks[i].RawOffset+uint64(blocks[i].RawLength) > rawSize {
			rawSize = blocks[i].RawOffset + uint64(blocks[i].RawLength)
		}
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	return &Reader{source: source, format: f, dec: dec, blocks: blocks, size: int64(rawSize), cached: -1}, nil
}

func (r *Reader) Size() int64 { return r.size }
func (r *Reader) Close() error { r.dec.Close(); return nil }
func (r *Reader) Stats() ReaderStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return ReaderStats{ReadCalls: r.readCalls, BlockLoads: r.blockLoads, CacheHits: r.cacheHits, ReadBytes: r.readBytes}
}

func (r *Reader) load(i int) ([]byte, error) {
	if r.cached == i {
		r.cacheHits++
		return r.data, nil
	}
	r.blockLoads++
	e := r.blocks[i]
	rh := make([]byte, recordSize)
	if _, err := r.source.ReadAt(rh, int64(e.RecordOffset)); err != nil {
		return nil, err
	}
	if err := validateRecordHeader(rh); err != nil {
		return nil, err
	}
	if rh[0] != recBlock || binary.LittleEndian.Uint64(rh[4:12]) != e.Sequence || binary.LittleEndian.Uint32(rh[24:28]) != e.PayloadLength {
		return nil, errors.New("block does not match index")
	}
	payload := make([]byte, e.PayloadLength)
	if _, err := r.source.ReadAt(payload, int64(e.RecordOffset)+recordSize); err != nil {
		return nil, err
	}
	plain, err := r.format.open(rh, payload)
	if err != nil {
		return nil, err
	}
	raw, err := r.dec.DecodeAll(plain, nil)
	if err != nil {
		return nil, err
	}
	if len(raw) != int(e.RawLength) {
		return nil, errors.New("invalid block length")
	}
	r.cached, r.data = i, raw
	return raw, nil
}

func (r *Reader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if off >= r.size {
		return 0, io.EOF
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.readCalls++
	total := 0
	for len(p) > 0 && off < r.size {
		i := sort.Search(len(r.blocks), func(i int) bool { return r.blocks[i].RawOffset+uint64(r.blocks[i].RawLength) > uint64(off) })
		if i == len(r.blocks) || uint64(off) < r.blocks[i].RawOffset {
			return total, errors.New("archive index contains a gap")
		}
		data, err := r.load(i)
		if err != nil {
			return total, err
		}
		inside := int(uint64(off) - r.blocks[i].RawOffset)
		n := copy(p, data[inside:])
		p, off, total = p[n:], off+int64(n), total+n
	}
	r.readBytes += uint64(total)
	if len(p) != 0 {
		return total, io.EOF
	}
	return total, nil
}
