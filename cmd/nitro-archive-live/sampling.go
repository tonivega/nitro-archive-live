// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.
// https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"archive-remote.nitrobutton.com/nitro-archive-live/internal/blockdev"
)

const (
	// inputSampleCount is the number of evenly spaced samples taken from a
	// random-access input in verbose mode.
	inputSampleCount = 50
	// inputSampleSize is the length of every sample.
	inputSampleSize = 1 << 20
	// zeroChunkSize is the granularity used to classify sampled bytes as zero.
	zeroChunkSize = 4096
	// zeroRegionCost is the relative processing cost of zero-filled data
	// compared with ordinary data; zero runs compress far faster.
	zeroRegionCost = 0.1
)

var errNotRandomAccess = errors.New("input does not support random access")

type sampleRegion struct {
	start, end   int64
	zeroFraction float64
	sampled      int64
}

func (r sampleRegion) weight() float64 {
	return r.zeroFraction*zeroRegionCost + (1 - r.zeroFraction)
}

func (r sampleRegion) symbol() byte {
	switch {
	case r.sampled == 0:
		return '?'
	case r.zeroFraction >= 1:
		return '.'
	case r.zeroFraction <= 0:
		return '#'
	case r.zeroFraction >= 0.5:
		return ':'
	default:
		return '+'
	}
}

// inputSampleMap describes which regions of the input contain data and which
// contain zeros, based on evenly spaced samples.
type inputSampleMap struct {
	size      int64
	regions   []sampleRegion
	totalWork float64
}

// sampleInput reads up to inputSampleCount samples of inputSampleSize bytes
// spread evenly across a random-access input. It never changes the read
// position of the input.
func sampleInput(r io.Reader, size int64) (*inputSampleMap, error) {
	ra, ok := r.(io.ReaderAt)
	if !ok || size <= 0 {
		return nil, errNotRandomAccess
	}
	if f, ok := r.(*os.File); ok {
		if !blockdev.IsRandomAccess(f) {
			return nil, errNotRandomAccess
		}
	}
	n := int64(inputSampleCount)
	if size < n {
		n = size
	}
	m := &inputSampleMap{size: size}
	buf := make([]byte, inputSampleSize)
	for i := int64(0); i < n; i++ {
		start := size * i / n
		end := size * (i + 1) / n
		length := end - start
		sampleLen := int64(inputSampleSize)
		if sampleLen > length {
			sampleLen = length
		}
		off := start + (length-sampleLen)/2
		got, err := ra.ReadAt(buf[:sampleLen], off)
		if err != nil && err != io.EOF {
			return nil, fmt.Errorf("sample at offset %d: %w", off, err)
		}
		m.regions = append(m.regions, sampleRegion{start: start, end: end, zeroFraction: zeroFraction(buf[:got]), sampled: int64(got)})
	}
	for _, rg := range m.regions {
		m.totalWork += rg.weight() * float64(rg.end-rg.start)
	}
	return m, nil
}

// zeroFraction returns the fraction of zeroChunkSize chunks that are entirely zero.
func zeroFraction(p []byte) float64 {
	if len(p) == 0 {
		return 0
	}
	var zero, total int
	for len(p) > 0 {
		n := zeroChunkSize
		if n > len(p) {
			n = len(p)
		}
		allZero := true
		for _, b := range p[:n] {
			if b != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			zero++
		}
		total++
		p = p[n:]
	}
	return float64(zero) / float64(total)
}

// mapString returns one symbol per sampled region.
func (m *inputSampleMap) mapString() string {
	var b strings.Builder
	for _, rg := range m.regions {
		b.WriteByte(rg.symbol())
	}
	return b.String()
}

// zeroBytes estimates the number of zero-filled bytes in the input.
func (m *inputSampleMap) zeroBytes() int64 {
	var z float64
	for _, rg := range m.regions {
		z += rg.zeroFraction * float64(rg.end-rg.start)
	}
	return int64(z)
}

// describe returns human-readable lines describing the sampled map.
func (m *inputSampleMap) describe() []string {
	zero := m.zeroBytes()
	data := m.size - zero
	return []string{
		fmt.Sprintf("input sampling: %d samples of up to %s across %s", len(m.regions), formatBytes(inputSampleSize), formatBytes(m.size)),
		fmt.Sprintf("input map: 0 |%s| %s", m.mapString(), formatBytes(m.size)),
		fmt.Sprintf("input map legend: '#' data, '+' mostly data, ':' mostly zeros, '.' zeros; each cell covers about %s", formatBytes(m.size/int64(len(m.regions)))),
		fmt.Sprintf("input estimate: data=%s (%.1f%%) zeros=%s (%.1f%%); ETA weights zero regions at %.0f%% of the data cost",
			formatBytes(data), float64(data)*100/float64(m.size), formatBytes(zero), float64(zero)*100/float64(m.size), zeroRegionCost*100),
	}
}

// workUpTo returns the weighted work contained in [0, off).
func (m *inputSampleMap) workUpTo(off int64) float64 {
	var w float64
	for _, rg := range m.regions {
		if off <= rg.start {
			break
		}
		end := rg.end
		if off < end {
			end = off
		}
		w += rg.weight() * float64(end-rg.start)
	}
	return w
}

// estimateRemaining estimates the remaining time using the sampled data/zero
// map: the observed rate of weighted work is applied to the weighted work left.
func (m *inputSampleMap) estimateRemaining(processed int64, elapsed time.Duration) (time.Duration, bool) {
	if processed > m.size {
		processed = m.size
	}
	done := m.workUpTo(processed)
	if done <= 0 || elapsed <= 0 {
		return 0, false
	}
	remaining := m.totalWork - done
	if remaining < 0 {
		remaining = 0
	}
	return time.Duration(float64(elapsed) * remaining / done), true
}
