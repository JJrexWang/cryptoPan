// Package config loads CryptoPan YAML config files.
//
// v0.4.0 重构：从 FUSE mount 改为用户态 sync 守护进程。
// 字段名重命名：sourceDir → ciphertextDir（密文后端），mountPoint → plaintextDir（明文视图）。
// 保留 SourceDir/MountPoint 别名以兼容旧 yaml。
//
// Example cryptopan.yaml:
//
//	masterKey: "a3f1e8b2c4d6e9f0a1b2c3d4e5f6a7b8"   # 32 hex chars = 16 bytes
//	ciphertextDir: "/vol02/1000-1-4f1b2758/cryptopan"
//	plaintextDir:  "/vol1/1000/test"
//	logFile: "/var/log/cryptopan.log"
//	sync:
//	  debounceMs: 500
//	  conflictPolicy: "mtime-newer-wins"
package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

type Config struct {
	// MasterKey is the hex-encoded master key (16+ bytes).
	// Either MasterKey OR MasterKeyFile must be set.
	// MasterKeyFile is preferred for Docker (avoids embedding the key
	// in env vars / compose files).
	MasterKey     string `yaml:"masterKey"`
	MasterKeyFile string `yaml:"masterKeyFile"`
	CiphertextDir string `yaml:"ciphertextDir"`
	PlaintextDir  string `yaml:"plaintextDir"`
	// Legacy aliases (v0.3.x compat)
	SourceDir  string `yaml:"sourceDir"`
	MountPoint string `yaml:"mountPoint"`
	LogFile    string `yaml:"logFile"`
	Sync       SyncOpts `yaml:"sync"`
	Web        WebOpts  `yaml:"web"`
}

type WebOpts struct {
	Bind string `yaml:"bind"` // listen address, e.g. "127.0.0.1" or "0.0.0.0"
	Port int    `yaml:"port"` // HTTP port (default 8080)
}

type SyncOpts struct {
	// DebounceMs debounces fsnotify events within this window to avoid
	// bouncing while a file is being written.
	DebounceMs int `yaml:"debounceMs"`
	// ConflictPolicy controls what to do when both sides have changes
	// for the same logical file. Currently: "mtime-newer-wins" (default).
	ConflictPolicy string `yaml:"conflictPolicy"`
	// ScanIntervalSeconds: how often to do a full rescan (default 60).
	// Used for catching things that inotify may have missed (e.g.,
	// rclone sync dropping in a new file while we're offline).
	ScanIntervalSeconds int `yaml:"scanIntervalSeconds"`
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	return c.Normalize()
}

func (c *Config) Normalize() (*Config, error) {
	// Master key resolution: masterKeyFile takes precedence (Docker-safe),
	// then fall back to inline masterKey.
	if c.MasterKeyFile == "" && c.MasterKey == "" {
		return nil, errors.New("masterKey or masterKeyFile is required")
	}

	var keyBytes []byte
	if c.MasterKeyFile != "" {
		data, err := os.ReadFile(c.MasterKeyFile)
		if err != nil {
			return nil, fmt.Errorf("read masterKeyFile %s: %w", c.MasterKeyFile, err)
		}
		// Trim whitespace (newlines, spaces) before hex-decoding.
		hexStr := strings.TrimSpace(string(data))
		keyBytes, err = hex.DecodeString(hexStr)
		if err != nil {
			return nil, fmt.Errorf("masterKeyFile %s is not valid hex: %w", c.MasterKeyFile, err)
		}
		// Cache back to MasterKey so KeyBytes() doesn't re-read.
		c.MasterKey = hexStr
	} else {
		var err error
		keyBytes, err = hex.DecodeString(c.MasterKey)
		if err != nil {
			return nil, fmt.Errorf("masterKey is not valid hex: %w", err)
		}
	}
	if len(keyBytes) < 8 {
		return nil, fmt.Errorf("masterKey must be at least 8 bytes (got %d)", len(keyBytes))
	}

	// Field-name migration: prefer new names, fall back to legacy.
	if c.CiphertextDir == "" && c.SourceDir != "" {
		c.CiphertextDir = c.SourceDir
	}
	if c.PlaintextDir == "" && c.MountPoint != "" {
		c.PlaintextDir = c.MountPoint
	}
	if c.CiphertextDir == "" {
		return nil, errors.New("ciphertextDir is required (or legacy sourceDir)")
	}
	if c.PlaintextDir == "" {
		return nil, errors.New("plaintextDir is required (or legacy mountPoint)")
	}
	if c.CiphertextDir == c.PlaintextDir {
		return nil, errors.New("ciphertextDir and plaintextDir must differ")
	}

	// Sync defaults
	if c.Sync.DebounceMs == 0 {
		c.Sync.DebounceMs = 500
	}
	if c.Sync.ConflictPolicy == "" {
		c.Sync.ConflictPolicy = "mtime-newer-wins"
	}
	if c.Sync.ScanIntervalSeconds == 0 {
		c.Sync.ScanIntervalSeconds = 60
	}
	// Web defaults
	if c.Web.Bind == "" {
		c.Web.Bind = "127.0.0.1"
	}
	if c.Web.Port == 0 {
		c.Web.Port = 8080
	}
	return c, nil
}

// KeyBytes returns the master key as raw bytes. The config must be
// normalized first (Normalize resolves MasterKeyFile if set).
func (c *Config) KeyBytes() ([]byte, error) {
	if c.MasterKey == "" {
		return nil, errors.New("masterKey is empty (did you call Normalize?)")
	}
	return hex.DecodeString(c.MasterKey)
}
