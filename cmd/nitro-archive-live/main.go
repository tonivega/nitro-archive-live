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

	appconfig "archive-remote.nitrobutton.com/nitro-archive-live/internal/config"
	"archive-remote.nitrobutton.com/nitro-archive-live/internal/mount"
	"archive-remote.nitrobutton.com/nitro-archive-live/internal/nar"
	"archive-remote.nitrobutton.com/nitro-archive-live/internal/remote"
)

const programVersion = "0.9"

func main() {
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
	var blockSize, checkpoint int64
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
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintf(out, "nitro-archive-live version %s\n\n", programVersion)
		fmt.Fprintf(out, "Usage: nitro-archive-live [options]\n       nitro-archive-live --fuse SOURCE MOUNT_POINT\n\nOptions:\n")
		flag.PrintDefaults()
		fmt.Fprintln(out, "\nQuestions or feedback: toni@nitrobutton.com")
		fmt.Fprintln(out, "Support us: https://nitrobutton.com")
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
	operation := "decompression"
	if compress { operation = "compression" }
	logVerbose("starting %s: input=%q output=%q", operation, input, output)
	in, closeIn, err := openInputWithConfig(input, cfg)
	if err != nil { return err }
	defer closeIn()
	inputBytes := readerSize(in)
	if inputBytes >= 0 {
		logVerbose("input opened: size=%d bytes", inputBytes)
	} else {
		logVerbose("input opened: size unknown")
	}
	expectedOutput := int64(0)
	if compress {
		expectedOutput = safeCompressionUploadEstimate(inputBytes)
	}
	out, closeOut, err := openOutputWithConfigSized(output, cfg, expectedOutput)
	if err != nil { return err }
	logVerbose("output opened")
	var progress *operationProgress
	if verbose {
		progress = newOperationProgress(operation, inputBytes)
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
	return openOutputWithConfigSized(name, cfg, 0)
}

func openOutputWithConfigSized(name string, cfg appconfig.Config, expectedSize int64) (io.Writer, func() error, error) {
	if name == "-" { return os.Stdout, func() error { return nil }, nil }
	if strings.HasPrefix(name, "s3://") {
		sink, err := remote.CreateWithConfigSized(context.Background(), name, cfg, expectedSize)
		if err != nil { return nil, nil, err }
		return sink, sink.Close, nil
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil { return nil, nil, err }
	return f, f.Close, nil
}
