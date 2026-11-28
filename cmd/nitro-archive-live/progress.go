// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.
// https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com

package main

import (
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"time"

	"archive-remote.nitrobutton.com/nitro-archive-live/internal/blockdev"
	"archive-remote.nitrobutton.com/nitro-archive-live/internal/nar"
)

const progressInterval = 5 * time.Second

type operationProgress struct {
	operation string
	total     int64
	started   time.Time
	input     atomic.Int64
	output    atomic.Int64
	raw       atomic.Int64
	archive   atomic.Int64
	blocks               atomic.Int64
	indexes              atomic.Int64
	compressionWorkers   atomic.Int64
	compressionThreads   atomic.Int64
	compressionActive    atomic.Int64
	compressionQueued    atomic.Int64
	compressionCompleted atomic.Int64
	samples              atomic.Pointer[inputSampleMap]
	stop                 chan struct{}
	done      chan struct{}
}

// setSampleMap enables the sampled, data/zero-aware ETA estimate.
func (p *operationProgress) setSampleMap(m *inputSampleMap) {
	p.samples.Store(m)
}

func newOperationProgress(operation string, total int64) *operationProgress {
	p := &operationProgress{operation: operation, total: total, started: time.Now(), stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(p.done)
		ticker := time.NewTicker(progressInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				p.report(false)
			case <-p.stop:
				return
			}
		}
	}()
	return p
}

func (p *operationProgress) wrapReader(r io.Reader) io.Reader {
	return &countingReader{reader: r, count: &p.input}
}

func (p *operationProgress) wrapWriter(w io.Writer) io.Writer {
	return &countingWriter{writer: w, count: &p.output}
}

func (p *operationProgress) archiveProgress(s nar.Progress) {
	p.raw.Store(int64(s.RawBytes))
	p.archive.Store(int64(s.ArchiveBytes))
	p.blocks.Store(int64(s.Blocks))
	p.indexes.Store(int64(s.Indexes))
	p.compressionWorkers.Store(int64(s.CompressionWorkers))
	p.compressionThreads.Store(int64(s.CompressionThreads))
	p.compressionActive.Store(int64(s.CompressionActive))
	p.compressionQueued.Store(int64(s.CompressionQueued))
	p.compressionCompleted.Store(int64(s.CompressionCompleted))
}

func (p *operationProgress) close() {
	close(p.stop)
	<-p.done
	p.report(true)
}

func (p *operationProgress) report(final bool) {
	elapsed := time.Since(p.started)
	if elapsed <= 0 {
		elapsed = time.Nanosecond
	}
	in, out := p.input.Load(), p.output.Load()
	processed := in
	percent := ""
	eta := "unknown"
	if p.total > 0 {
		if processed > p.total {
			processed = p.total
		}
		percent = fmt.Sprintf(" %.1f%%", float64(processed)*100/float64(p.total))
		// Simple linear estimate: the average rate observed over the elapsed
		// period is applied to the raw bytes that remain.
		switch {
		case processed >= p.total:
			eta = "0s"
		case processed > 0:
			if m := p.samples.Load(); m != nil {
				if remaining, ok := m.estimateRemaining(processed, elapsed); ok {
					eta = remaining.Round(time.Second).String() + "(sampled)"
					break
				}
			}
			rate := float64(processed) / elapsed.Seconds()
			if rate > 0 {
				remaining := time.Duration(float64(p.total-processed) / rate * float64(time.Second))
				eta = remaining.Round(time.Second).String()
			}
		}
	}
	label := "progress"
	if final {
		label = "summary"
	}
	fmt.Fprintf(stderrWriter, "nitro-archive-live: %s %s%s elapsed=%s input=%s output=%s rate=%s/s eta=%s blocks=%d indexes=%d",
		p.operation, label, percent, elapsed.Round(time.Millisecond), formatBytes(in), formatBytes(out), formatBytes(int64(float64(in)/elapsed.Seconds())), eta, p.blocks.Load(), p.indexes.Load())
	workers := p.compressionWorkers.Load()
	if workers > 0 {
		active := p.compressionActive.Load()
		utilization := float64(active) * 100 / float64(workers)
		fmt.Fprintf(stderrWriter, " parallel={workers=%d threads_per_worker=%d active=%d queued=%d compressed=%d emitted=%d utilization=%.0f%%}",
			workers, p.compressionThreads.Load(), active, p.compressionQueued.Load(), p.compressionCompleted.Load(), p.blocks.Load(), utilization)
	}
	raw, archive := p.raw.Load(), p.archive.Load()
	if raw > 0 && archive > 0 {
		ratio := float64(archive) / float64(raw)
		if p.operation == "compression" {
			saved := raw - archive
			fmt.Fprintf(stderrWriter, " archive=%s raw=%s ratio=%.3f saved=%s (%.1f%%)", formatBytes(archive), formatBytes(raw), ratio, formatBytes(saved), float64(saved)*100/float64(raw))
		} else {
			fmt.Fprintf(stderrWriter, " archive-read=%s restored=%s expansion=%.3fx", formatBytes(archive), formatBytes(raw), float64(raw)/float64(archive))
		}
	}
	fmt.Fprintln(stderrWriter)
}

var stderrWriter io.Writer = os.Stderr

type countingReader struct {
	reader io.Reader
	count  *atomic.Int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.count.Add(int64(n))
	return n, err
}

type countingWriter struct {
	writer io.Writer
	count  *atomic.Int64
}

func (w *countingWriter) Write(p []byte) (int, error) {
	n, err := w.writer.Write(p)
	w.count.Add(int64(n))
	return n, err
}

func formatBytes(n int64) string {
	const unit = int64(1024)
	if n > -unit && n < unit {
		return fmt.Sprintf("%dB", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	value := float64(n)
	for _, suffix := range units {
		value /= 1024
		if value > -1024 && value < 1024 {
			return fmt.Sprintf("%.2f%s", value, suffix)
		}
	}
	return fmt.Sprintf("%.2fEiB", value/1024)
}

func readerSize(r io.Reader) int64 {
	if sized, ok := r.(interface{ Size() int64 }); ok {
		return sized.Size()
	}
	if f, ok := r.(*os.File); ok {
		// Regular files and block devices (/dev/...) have a known size;
		// pipes and character devices do not.
		if n, ok := blockdev.FileSize(f); ok {
			return n
		}
	}
	return -1
}

func safeCompressionUploadEstimate(inputSize int64) int64 {
	if inputSize < 0 || inputSize > (int64(^uint64(0)>>1)-(64<<20))/2 {
		return 0
	}
	// Twice the original size plus metadata headroom is deliberately conservative.
	return inputSize*2 + (64 << 20)
}
