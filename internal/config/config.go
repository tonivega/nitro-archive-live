// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.
// https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com

package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

const (
	DefaultBlockSize  = int64(4 << 20)
	DefaultCheckpoint = int64(250 << 20)
)

// Config contains user defaults loaded from .nitroarchiverc.
// The home-directory file takes precedence; otherwise Load searches from the
// current working directory toward the filesystem root. Command-line flags and
// environment variables take precedence where applicable.
type Config struct {
	BlockSize          int64  `json:"block_size"`
	Checkpoint         int64  `json:"checkpoint"`
	Key                string `json:"key,omitempty"`
	AWSAccessKeyID     string `json:"aws_access_key_id,omitempty"`
	AWSSecretAccessKey string `json:"aws_secret_access_key,omitempty"`
	AWSSessionToken    string `json:"aws_session_token,omitempty"`
	AWSRegion          string `json:"aws_region,omitempty"`
	S3Endpoint         string `json:"s3_endpoint,omitempty"`
	S3PathStyle        bool   `json:"s3_path_style"`
}

func Defaults() Config {
	return Config{BlockSize: DefaultBlockSize, Checkpoint: DefaultCheckpoint}
}

func Path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if home == "" {
		return "", errors.New("home directory is unavailable")
	}
	return filepath.Join(home, ".nitroarchiverc"), nil
}

func Load() (Config, error) {
	cfg := Defaults()
	var data []byte

	homePath, homeErr := Path()
	if homeErr == nil {
		var err error
		data, err = os.ReadFile(homePath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return cfg, err
		}
		if errors.Is(err, os.ErrNotExist) {
			data = nil
		}
	}

	if data == nil {
		dir, err := os.Getwd()
		if err != nil {
			return cfg, err
		}
		for {
			candidate := filepath.Join(dir, ".nitroarchiverc")
			data, err = os.ReadFile(candidate)
			if err == nil {
				break
			}
			if !errors.Is(err, os.ErrNotExist) {
				return cfg, err
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				data = nil
				break
			}
			dir = parent
		}
	}

	if data == nil {
		if homeErr != nil {
			return cfg, homeErr
		}
		return cfg, nil
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	if cfg.BlockSize == 0 {
		cfg.BlockSize = DefaultBlockSize
	}
	if cfg.Checkpoint == 0 {
		cfg.Checkpoint = DefaultCheckpoint
	}
	return cfg, nil
}

func Save(cfg Config) error {
	path, err := Path()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
