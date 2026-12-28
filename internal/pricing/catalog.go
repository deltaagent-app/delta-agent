package pricing

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

//go:generate go run gen.go

// DefaultURL is models.dev's public catalog.
const DefaultURL = "https://models.dev/api.json"

const (
	// DefaultInterval is how often the catalog is fetched again.
	DefaultInterval = 24 * time.Hour
	// retryAfter is the wait after a failed fetch.
	retryAfter = time.Hour
	// fetchTimeout bounds one download of the catalog (about 7 MB).
	fetchTimeout = time.Minute
	// maxCatalogBytes refuses a response that is far beyond the catalog's size.
	maxCatalogBytes = 64 << 20
)

// snapshot is models.dev's catalog as of the build, reduced to prices by
// gen.go (`make pricing`). It prices every run until a fetched catalog
// replaces it, and it is all there is when fetching is off.
//
//go:embed models.json
var snapshot []byte

var embedded = sync.OnceValue(func() *Table {
	t, err := Parse(snapshot)
	if err != nil {
		panic("pricing: embedded models.json: " + err.Error())
	}
	return t
})

// Embedded returns the prices built into the binary.
func Embedded() *Table { return embedded() }

// Catalog is the price table in use. A nil Catalog, or one nothing was set
// on, prices from the embedded snapshot. Readers and the refresher may use it
// concurrently.
type Catalog struct {
	table atomic.Pointer[Table]
}

// NewCatalog returns a catalog that prices from the embedded snapshot.
func NewCatalog() *Catalog { return &Catalog{} }

// Table returns the table in use.
func (c *Catalog) Table() *Table {
	if c != nil {
		if t := c.table.Load(); t != nil {
			return t
		}
	}
	return Embedded()
}

// Set replaces the table in use.
func (c *Catalog) Set(t *Table) {
	if c != nil && t != nil {
		c.table.Store(t)
	}
}

// Lookup returns the price of model at provider from the table in use.
func (c *Catalog) Lookup(provider, model string) (Price, bool) {
	return c.Table().Lookup(provider, model)
}

// Fetch downloads and parses the catalog at url.
func Fetch(ctx context.Context, client *http.Client, url string) (*Table, error) {
	if client == nil {
		client = &http.Client{Timeout: fetchTimeout}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("pricing: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "platform")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("pricing: fetch catalog: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("pricing: fetch catalog: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes+1))
	if err != nil {
		return nil, fmt.Errorf("pricing: read catalog: %w", err)
	}
	if len(data) > maxCatalogBytes {
		return nil, fmt.Errorf("pricing: catalog exceeds %d bytes", maxCatalogBytes)
	}
	return Parse(data)
}

// Refresher keeps a Catalog current. It installs the cached catalog at once,
// fetches a new one when the cache is older than Interval, and writes every
// fetched catalog to CachePath so a restart prices from it without waiting
// for the network. Each table it installs is laid over the embedded
// snapshot, so a model the fetched catalog lacks keeps its built-in price.
type Refresher struct {
	// Enabled is checked again when a refresh is due, so a live policy
	// change never needs to replace the worker or discard its cache.
	Enabled func() bool
	Catalog *Catalog
	// URL is the catalog to fetch; empty never fetches, but a cache already
	// written is still used.
	URL string
	// CachePath is where the last fetched catalog is kept; empty keeps none.
	CachePath string
	// Interval is the age at which the catalog is fetched again; zero takes
	// DefaultInterval.
	Interval time.Duration
	Client   *http.Client
	Logger   *slog.Logger
}

// Run installs the cached catalog and, with a URL, refreshes it until ctx
// ends. Failures are logged and retried; pricing never stops working, it
// keeps the table it has.
func (r *Refresher) Run(ctx context.Context) {
	fetched := r.LoadCache()
	if r.URL == "" {
		return
	}
	interval := r.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	failing := false
	for {
		timer := time.NewTimer(max(interval-time.Since(fetched), 0))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if r.Enabled != nil && !r.Enabled() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
				continue
			}
		}
		if err := r.Refresh(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			// One warning per outage; the hourly retries log at debug.
			level := slog.LevelWarn
			if failing {
				level = slog.LevelDebug
			}
			r.logger().Log(ctx, level, "refresh model prices; keeping the current ones", "url", r.URL, "err", err)
			failing = true
			fetched = time.Now().Add(retryAfter - interval)
			continue
		}
		failing = false
		fetched = time.Now()
	}
}

// LoadCache installs the cached catalog and returns when it was written, or
// the zero time when there is no usable cache.
func (r *Refresher) LoadCache() time.Time {
	if r.CachePath == "" {
		return time.Time{}
	}
	info, err := os.Stat(r.CachePath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			r.logger().Debug("model price cache", "path", r.CachePath, "err", err)
		}
		return time.Time{}
	}
	data, err := os.ReadFile(r.CachePath)
	if err != nil {
		r.logger().Debug("model price cache", "path", r.CachePath, "err", err)
		return time.Time{}
	}
	t, err := Parse(data)
	if err != nil {
		r.logger().Warn("ignoring unreadable model price cache", "path", r.CachePath, "err", err)
		return time.Time{}
	}
	r.Catalog.Set(t.Over(Embedded()))
	return info.ModTime()
}

// Refresh fetches the catalog once, caches it and installs it.
func (r *Refresher) Refresh(ctx context.Context) error {
	t, err := Fetch(ctx, r.Client, r.URL)
	if err != nil {
		return err
	}
	if r.CachePath != "" {
		data, err := t.Marshal()
		if err != nil {
			return err
		}
		if err := writeFileAtomic(r.CachePath, data); err != nil {
			// The fetched prices are still good for this process.
			r.logger().Warn("write model price cache", "path", r.CachePath, "err", err)
		}
	}
	r.Catalog.Set(t.Over(Embedded()))
	r.logger().Debug("model prices refreshed", "models", t.Len())
	return nil
}

func (r *Refresher) logger() *slog.Logger {
	if r.Logger != nil {
		return r.Logger
	}
	return slog.Default()
}

// writeFileAtomic replaces path with data through a temporary file in the
// same directory, so a reader never sees half a catalog.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pricing-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}
