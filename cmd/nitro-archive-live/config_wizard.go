// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.
// https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	appconfig "archive-remote.nitrobutton.com/nitro-archive-live/internal/config"
	"archive-remote.nitrobutton.com/nitro-archive-live/internal/remote"
)

type configPrompter struct {
	in  *bufio.Reader
	out io.Writer
}

func (p configPrompter) text(label, current string, secret bool) (string, error) {
	display := current
	if secret && current != "" {
		display = "set; enter a new value to replace"
	}
	if display == "" {
		fmt.Fprintf(p.out, "%s: ", label)
	} else {
		fmt.Fprintf(p.out, "%s [%s]: ", label, display)
	}
	line, err := p.in.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return current, nil
	}
	return line, nil
}

func (p configPrompter) integer(label string, current int64) (int64, error) {
	for {
		value, err := p.text(label, strconv.FormatInt(current, 10), false)
		if err != nil {
			return 0, err
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err == nil && n > 0 {
			return n, nil
		}
		fmt.Fprintln(p.out, "Please enter a positive integer.")
	}
}

func (p configPrompter) boolean(label string, current bool) (bool, error) {
	defaultText := "y/N"
	if current {
		defaultText = "Y/n"
	}
	fmt.Fprintf(p.out, "%s [%s]: ", label, defaultText)
	line, err := p.in.ReadString('\n')
	if err != nil && err != io.EOF {
		return false, err
	}
	line = strings.ToLower(strings.TrimSpace(line))
	if line == "" {
		return current, nil
	}
	switch line {
	case "y", "yes", "true", "1":
		return true, nil
	case "n", "no", "false", "0":
		return false, nil
	default:
		fmt.Fprintln(p.out, "Please answer yes or no.")
		return p.boolean(label, current)
	}
}

func runConfigWizard(cfg appconfig.Config, in io.Reader, out io.Writer) error {
	p := configPrompter{in: bufio.NewReader(in), out: out}
	fmt.Fprintln(out, "nitro-archive-live configuration wizard")
	fmt.Fprintln(out, "Press Enter to keep the current value. The configuration is stored in ~/.nitroarchiverc.")
	var err error
	if cfg.BlockSize, err = p.integer("Default block size in bytes", cfg.BlockSize); err != nil { return err }
	if cfg.Checkpoint, err = p.integer("Default checkpoint interval in bytes", cfg.Checkpoint); err != nil { return err }
	if cfg.Key, err = p.text("Default archive encryption key (hex or base64)", cfg.Key, true); err != nil { return err }
	if cfg.AWSAccessKeyID, err = p.text("AWS access key ID", cfg.AWSAccessKeyID, true); err != nil { return err }
	if cfg.AWSSecretAccessKey, err = p.text("AWS secret access key", cfg.AWSSecretAccessKey, true); err != nil { return err }
	if cfg.AWSSessionToken, err = p.text("AWS session token", cfg.AWSSessionToken, true); err != nil { return err }
	if cfg.AWSRegion, err = p.text("AWS region", cfg.AWSRegion, false); err != nil { return err }
	if cfg.S3Endpoint, err = p.text("S3-compatible endpoint", cfg.S3Endpoint, false); err != nil { return err }
	if cfg.S3PathStyle, err = p.boolean("Use S3 path-style addressing", cfg.S3PathStyle); err != nil { return err }

	testTarget, err := p.text("S3 URL to test (s3://bucket/object, blank to skip)", "", false)
	if err != nil { return err }
	testOK := true
	if _, err := parseKey(cfg.Key); err != nil {
		testOK = false
		fmt.Fprintln(out, "Configuration test failed:", err)
	} else if testTarget == "" {
		fmt.Fprintln(out, "Local configuration is valid; remote credential test skipped.")
	} else {
		fmt.Fprintln(out, "Testing remote access...")
		source, testErr := remote.OpenWithConfig(context.Background(), testTarget, cfg)
		if testErr != nil {
			testOK = false
			fmt.Fprintln(out, "Configuration test failed:", testErr)
		} else {
			source.Close()
			fmt.Fprintln(out, "Configuration test succeeded.")
		}
	}

	question := "Save configuration"
	if !testOK {
		question = "Test failed; save configuration anyway"
	}
	save, err := p.boolean(question, testOK)
	if err != nil { return err }
	if !save {
		fmt.Fprintln(out, "Configuration was not saved.")
		return nil
	}
	if err := appconfig.Save(cfg); err != nil { return err }
	path, _ := appconfig.Path()
	fmt.Fprintln(out, "Configuration saved to", path)
	return nil
}
