// Copyright (c) 2026 Antonio Vega Alvarez
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Project: https://github.com/tonivega/nitro-archive-live
// Contact: nar@nitrobutton.com

package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"archive-remote.nitrobutton.com/nitro-archive-live/internal/blockdev"
	appconfig "archive-remote.nitrobutton.com/nitro-archive-live/internal/config"
	"archive-remote.nitrobutton.com/nitro-archive-live/internal/mount"
	"archive-remote.nitrobutton.com/nitro-archive-live/internal/nar"
	"archive-remote.nitrobutton.com/nitro-archive-live/internal/remote"
)

// programVersion is replaced at build time with
// -ldflags "-X main.programVersion=v1.0.X".
var programVersion = "v1.0.0-dev"

const (
	projectURL     = "https://github.com/tonivega/nitro-archive-live"
	contactAddress = "nar@nitrobutton.com"
	copyrightLine  = "Copyright (c) 2026 Antonio Vega Alvarez. Licensed under the Apache License 2.0."
)

// printAttribution writes the version, project URL, and contact address.
// It is written to stderr on every run so the attribution travels with the tool.
func printAttribution(w io.Writer) {
	fmt.Fprintf(w, "nitro-archive-live %s\n", programVersion)
	fmt.Fprintln(w, projectURL)
	fmt.Fprintln(w, contactAddress)
}

func main() {
	printAttribution(os.Stderr)
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "nitro-archive-live:", err)
		os.Exit(1)
	}
}

func run() error {
	stderrWriter = os.Stderr
	cfg, err := appconfig.Load()
	if err != nil { return fmt.Errorf("load configuration: %w", err) }
	var compress, decompress, fuseMode, wizardConfig, verbose bool
	var input, output, keyText string
	var blockSize, checkpoint, s3PartSize, inputSizeOverride int64
	flag.BoolVar(&compress, "c", false, "compress")
	flag.BoolVar(&decompress, "d", false, "decompress")
	flag.BoolVar(&fuseMode, "fuse", false, "mount an archive")
	flag.BoolVar(&wizardConfig, "wizardconfig", false, "interactively configure and test defaults")
	flag.BoolVar(&verbose, "verbose", false, "write verbose progress logging to stderr")
	flag.StringVar(&input, "i", "-", "input file, or - for stdin")
	flag.StringVar(&output, "o", "-", "output file, or - for stdout")
	flag.StringVar(&keyText, "key", cfg.Key, "AES-256 key in hex or base64 (prefer NITROARCHIVE_KEY)")
	flag.Int64Var(&blockSize, "block-size", cfg.BlockSize, "uncompressed bytes per independently seekable block")
	flag.Int64Var(&checkpoint, "checkpoint", cfg.Checkpoint, "uncompressed bytes between index snapshots")
	flag.Int64Var(&s3PartSize, "s3-part-size", 0, "S3 multipart upload part size in bytes (0 chooses it automatically; 1 GiB when the size is unknown)")
	flag.Int64Var(&inputSizeOverride, "input-size", 0, "total input size in bytes when it cannot be detected, for example when reading from stdin")
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintf(out, "nitro-archive-live version %s\n", programVersion)
		fmt.Fprintf(out, "%s\n%s\n\n", projectURL, contactAddress)
		fmt.Fprintf(out, "Usage: nitro-archive-live [options]\n       nitro-archive-live --fuse SOURCE MOUNT_POINT\n\nOptions:\n")
		flag.PrintDefaults()
		fmt.Fprintln(out, "\nQuestions or feedback: "+contactAddress)
		fmt.Fprintln(out, "Support us: https://nitrobutton.com")
		fmt.Fprintln(out, copyrightLine)
	}
	flag.Parse()
	logVerbose := func(format string, args ...any) {
		if verbose {
			fmt.Fprintf(os.Stderr, "nitro-archive-live: "+format+"\n", args...)
		}
	}
	logVerbose("version %s", programVersion)
	logVerbose("configuration loaded")
	if wizardConfig {
		if compress || decompress || fuseMode || flag.NArg() != 0 { return errors.New("-wizardconfig cannot be combined with archive operations") }
		logVerbose("starting configuration wizard")
		err := runConfigWizard(cfg, os.Stdin, os.Stdout)
		if err == nil { logVerbose("configuration wizard completed") }
		return err
	}
	keyFlagSet := false
	flag.Visit(func(f *flag.Flag) { if f.Name == "key" { keyFlagSet = true } })
	if !keyFlagSet {
		if envKey, present := os.LookupEnv("NITROARCHIVE_KEY"); present { keyText = envKey }
	}
	key, err := parseKey(keyText)
	if err != nil { return err }
	if fuseMode {
		if compress || decompress { return errors.New("--fuse cannot be combined with -c or -d") }
		if flag.NArg() != 2 { return errors.New("usage: nitro-archive-live --fuse SOURCE MOUNT_POINT") }
		logVerbose("opening archive source %q", flag.Arg(0))
		source, err := remote.OpenWithConfig(context.Background(), flag.Arg(0), cfg)
		if err != nil { return err }
		defer source.Close()
		logVerbose("opening archive index (%d bytes)", source.Size())
		archive, err := nar.Open(source, source.Size(), key)
		if err != nil { return err }
		defer archive.Close()
		logVerbose("mounting archive at %q", flag.Arg(1))
		err = mount.RunWithLogger(archive, flag.Arg(1), logVerbose)
		if err == nil { logVerbose("FUSE mount stopped") }
		return err
	}
	if compress == decompress { return errors.New("select exactly one of -c or -d") }
	if blockSize <= 0 || blockSize > int64(^uint32(0)) { return errors.New("invalid --block-size") }
	if checkpoint <= 0 { return errors.New("invalid --checkpoint") }
	if s3PartSize < 0 { return errors.New("-s3-part-size cannot be negative") }
	if inputSizeOverride < 0 { return errors.New("-input-size cannot be negative") }
	operation := "decompression"
	if compress { operation = "compression" }
	logVerbose("starting %s: input=%q output=%q", operation, input, output)
	in, closeIn, err := openInputWithConfig(input, cfg)
	if err != nil { return err }
	defer closeIn()
	detectedSize := readerSize(in)
	if f, isFile := in.(*os.File); isFile {
		if st, statErr := f.Stat(); statErr == nil && blockdev.IsBlockDevice(st.Mode()) {
			logVerbose("input is a block device: size=%d bytes", detectedSize)
		}
	}
	inputBytes := detectedSize
	if inputSizeOverride > 0 {
		inputBytes = inputSizeOverride
		logVerbose("using the supplied input size: %d bytes", inputSizeOverride)
	}
	if inputBytes >= 0 {
		logVerbose("input opened: size=%d bytes", inputBytes)
	} else {
		logVerbose("input opened: size unknown; pass -input-size to enable percentage and ETA reporting")
	}
	var sampleMap *inputSampleMap
	if verbose && detectedSize > 0 {
		if m, sampleErr := sampleInput(in, detectedSize); sampleErr == nil {
			sampleMap = m
			for _, line := range m.describe() {
				logVerbose("%s", line)
			}
		} else if !errors.Is(sampleErr, errNotRandomAccess) {
			logVerbose("input sampling skipped: %v", sampleErr)
		}
	}
	if capacity, isDevice := blockDeviceCapacity(output); isDevice {
		logVerbose("output is a block device: capacity=%d bytes", capacity)
		if compress && inputBytes > capacity*4 {
			logVerbose("warning: the input is much larger than the output device; the archive may not fit")
		}
		if decompress && detectedSize > 0 {
			if rawSize, known := archiveRawSize(in, detectedSize, key); known {
				logVerbose("archive restores %d bytes", rawSize)
				if rawSize > capacity {
					return fmt.Errorf("the archive restores %d bytes but block device %q holds only %d bytes", rawSize, output, capacity)
				}
			}
		}
	}
	expectedOutput := int64(0)
	if compress {
		expectedOutput = safeCompressionUploadEstimate(inputBytes)
	}
	if s3PartSize > 0 { logVerbose("S3 multipart part size: %d bytes", s3PartSize) }
	out, closeOut, err := openOutputWithConfigSized(output, cfg, expectedOutput, s3PartSize)
	if err != nil { return err }
	logVerbose("output opened")
	var progress *operationProgress
	if verbose {
		progress = newOperationProgress(operation, inputBytes)
		if sampleMap != nil { progress.setSampleMap(sampleMap) }
		in = progress.wrapReader(in)
		out = progress.wrapWriter(out)
		defer progress.close()
	}
	ok := false
	defer func() { if !ok { closeOut() } }()
	if compress {
		workers, threads := nar.CompressionParallelism()
		logVerbose("compression strategy: block_size=%d checkpoint=%d block_workers=%d zstd_threads_per_worker=%d ordered_output=true", blockSize, checkpoint, workers, threads)
		options := nar.Options{BlockSize: int(blockSize), CheckpointInterval: checkpoint, Key: key}
		if progress != nil { options.Progress = progress.archiveProgress }
		w, err := nar.NewWriter(out, options)
		if err != nil { return err }
		if _, err = w.Copy(in); err == nil { err = w.Close() }
		if err != nil { return err }
	} else {
		var progressFunc func(nar.Progress)
		if progress != nil { progressFunc = progress.archiveProgress }
		if err = nar.DecodeWithProgress(in, out, key, progressFunc); err != nil { return err }
	}
	if err = closeOut(); err != nil { return err }
	ok = true
	logVerbose("%s completed", operation)
	return nil
}

func parseKey(text string) ([]byte, error) {
	text = strings.TrimSpace(text)
	if text == "" { return nil, nil }
	if strings.HasPrefix(text, "hex:") { text = text[4:] }
	if b, err := hex.DecodeString(text); err == nil && len(b) == 32 { return b, nil }
	if strings.HasPrefix(text, "base64:") { text = text[7:] }
	b, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(b) != 32 { return nil, errors.New("key must encode exactly 32 bytes as hex or base64") }
	return b, nil
}

func openInput(name string) (io.Reader, func() error, error) {
	return openInputWithConfig(name, appconfig.Defaults())
}

func openInputWithConfig(name string, cfg appconfig.Config) (io.Reader, func() error, error) {
	if name == "-" { return os.Stdin, func() error { return nil }, nil }
	if strings.HasPrefix(name, "http://") || strings.HasPrefix(name, "https://") || strings.HasPrefix(name, "s3://") {
		source, err := remote.OpenWithConfig(context.Background(), name, cfg)
		if err != nil { return nil, nil, err }
		return io.NewSectionReader(source, 0, source.Size()), source.Close, nil
	}
	f, err := os.Open(name)
	if err != nil { return nil, nil, err }
	return f, f.Close, nil
}

func openOutput(name string) (io.Writer, func() error, error) {
	return openOutputWithConfig(name, appconfig.Defaults())
}

func openOutputWithConfig(name string, cfg appconfig.Config) (io.Writer, func() error, error) {
	return openOutputWithConfigSized(name, cfg, 0, 0)
}

func openOutputWithConfigSized(name string, cfg appconfig.Config, expectedSize, partSize int64) (io.Writer, func() error, error) {
	if name == "-" { return os.Stdout, func() error { return nil }, nil }
	if strings.HasPrefix(name, "s3://") {
		sink, err := remote.CreateWithConfigSized(context.Background(), name, cfg, expectedSize, partSize)
		if err != nil { return nil, nil, err }
		return sink, sink.Close, nil
	}
	flags := os.O_CREATE | os.O_TRUNC | os.O_WRONLY
	device := false
	if blockdev.IsBlockDevicePath(name) {
		// Block devices are written in place: never create or truncate them.
		flags, device = os.O_WRONLY, true
	}
	f, err := os.OpenFile(name, flags, 0600)
	if err != nil { return nil, nil, err }
	if !device { return f, f.Close, nil }
	return f, func() error {
		syncErr := f.Sync()
		closeErr := f.Close()
		if syncErr != nil { return fmt.Errorf("flush block device: %w", syncErr) }
		return closeErr
	}, nil
}

// blockDeviceCapacity returns the capacity of name when it is a local block device.
func blockDeviceCapacity(name string) (int64, bool) {
	if name == "-" || strings.Contains(name, "://") { return 0, false }
	if !blockdev.IsBlockDevicePath(name) { return 0, false }
	f, err := os.Open(name)
	if err != nil { return 0, false }
	defer f.Close()
	n, err := blockdev.Size(f)
	if err != nil { return 0, false }
	return n, true
}

// archiveRawSize reads the final index of a random-access archive input,
// without disturbing its stream position, and returns the restored size.
func archiveRawSize(in io.Reader, size int64, key []byte) (int64, bool) {
	ra, ok := in.(io.ReaderAt)
	if !ok { return 0, false }
	if f, isFile := in.(*os.File); isFile && !blockdev.IsRandomAccess(f) { return 0, false }
	r, err := nar.Open(ra, size, key)
	if err != nil { return 0, false }
	defer r.Close()
	return r.Size(), true
}
