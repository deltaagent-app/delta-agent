package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const current = "delta-agent"
const selectConfig = "select --config and set [storage] data_dir and [server] db explicitly"

func xdg(key string, fallback ...string) (string, error) {
	if base := os.Getenv(key); base != "" {
		return base, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, filepath.Join(fallback...)), err
}

// existing checks the actual file, including broken links. A failed stat
// or open must never look like a new installation.
func existing(file string) (bool, error) {
	_, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err == nil {
		var info os.FileInfo
		info, err = os.Stat(file)
		if err == nil && (!info.Mode().IsRegular() || info.Mode().Perm()&0444 == 0) {
			err = errors.New("not a readable regular file")
		}
		if err == nil {
			var f *os.File
			f, err = os.Open(file)
			if err == nil {
				err = f.Close()
			}
		}
	}
	if err != nil {
		return false, fmt.Errorf("cannot inspect %s: %w. %s", file, err, selectConfig)
	}
	return true, nil
}

func dataBase() (string, error) { return xdg("XDG_DATA_HOME", ".local", "share") }

// discover names the default config file and data directory. A database or
// secrets key without a config file, or a file that cannot be read, is an
// error: neither may look like a new installation.
func discover() (string, string, error) {
	cfg, err := xdg("XDG_CONFIG_HOME", ".config")
	if err != nil {
		return "", "", err
	}
	data, err := dataBase()
	if err != nil {
		return "", "", err
	}
	file, dir := filepath.Join(cfg, current, "config.toml"), filepath.Join(data, current)
	for _, f := range []string{file, filepath.Join(dir, "delta-agent.db"), filepath.Join(dir, "secrets.key")} {
		if _, err := existing(f); err != nil {
			return "", "", err
		}
	}
	return file, dir, nil
}

func DefaultPath() (string, error) {
	if explicit := os.Getenv("DELTA_AGENT_CONFIG"); explicit != "" {
		return filepath.Abs(Expand(explicit))
	}
	file, _, err := discover()
	return file, err
}

func Dir() (string, error) {
	file, err := DefaultPath()
	if err != nil {
		return "", err
	}
	return filepath.Dir(file), nil
}

func DataDir() (string, error) {
	if dir := os.Getenv("DELTA_AGENT_DATA_DIR"); dir != "" {
		return Expand(dir), nil
	}
	_, dir, err := discover()
	return dir, err
}

// resolveStorage fills in the data directory and the database's path, also for
// a custom config, and reports whether the database exists.
func resolveStorage(c *Config) (bool, error) {
	dir := strings.TrimSpace(c.Storage.DataDir)
	if dir == "" {
		var err error
		if dir, err = DataDir(); err != nil {
			return false, err
		}
	}
	c.Storage.DataDir = Expand(dir)
	// Explicit paths bypass discovery. Check the actual key location here
	// too, before any command can initialise a replacement.
	if _, err := existing(filepath.Join(c.Storage.DataDir, "secrets.key")); err != nil {
		return false, err
	}
	if c.Server.DB == "" {
		c.Server.DB = filepath.Join(c.Storage.DataDir, "delta-agent.db")
	}
	c.Server.DB = Expand(c.Server.DB)
	return existing(c.Server.DB)
}
