// Package httpx provides a polite HTTP client for scraping: per-host rate
// limiting with jitter, retries with backoff, and a small on-disk cache.
package httpx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// maxBody caps response size to protect against runaway pages.
const maxBody = 20 << 20

// Options configures a Client.
type Options struct {
	UserAgent string
	MinDelay  time.Duration // minimum delay between requests to the same host
	CacheDir  string        // "" disables caching
	CacheTTL  time.Duration
	Retries   int
	Timeout   time.Duration
}

// Client is safe for concurrent use.
type Client struct {
	http *http.Client
	log  *slog.Logger

	mu       sync.Mutex
	opts     Options
	limiters map[string]*rate.Limiter
}

// Update changes the politeness settings of a running client.
func (c *Client) Update(userAgent string, minDelay, cacheTTL time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if userAgent != "" {
		c.opts.UserAgent = userAgent
	}
	if minDelay > 0 && minDelay != c.opts.MinDelay {
		c.opts.MinDelay = minDelay
		for _, l := range c.limiters {
			l.SetLimit(rate.Every(minDelay))
		}
	}
	c.opts.CacheTTL = cacheTTL
}

// options returns a snapshot of the current options.
func (c *Client) options() Options {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opts
}

// MinDelay returns the current minimum delay between requests to a host.
func (c *Client) MinDelay() time.Duration { return c.options().MinDelay }

// New creates a Client.
func New(opts Options, log *slog.Logger) *Client {
	if opts.MinDelay <= 0 {
		opts.MinDelay = 3 * time.Second
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Second
	}
	if opts.Retries <= 0 {
		opts.Retries = 3
	}
	if opts.CacheDir != "" {
		if err := os.MkdirAll(opts.CacheDir, 0o755); err != nil {
			log.Warn("cache disabled", "err", err)
			opts.CacheDir = ""
		}
	}
	return &Client{
		opts:     opts,
		http:     &http.Client{Timeout: opts.Timeout},
		log:      log,
		limiters: map[string]*rate.Limiter{},
	}
}

// StatusError is returned for non-2xx responses.
type StatusError struct {
	URL  string
	Code int
}

func (e *StatusError) Error() string { return fmt.Sprintf("GET %s: HTTP %d", e.URL, e.Code) }

// IsNotFound reports whether err is an HTTP 404/410.
func IsNotFound(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusGone)
}

// IsBlocked reports whether err indicates bot protection or rate limiting
// (HTTP 403/429), in which case further requests should stop.
func IsBlocked(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && (se.Code == http.StatusForbidden || se.Code == http.StatusTooManyRequests)
}

func (c *Client) limiter(host string) *rate.Limiter {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, ok := c.limiters[host]
	if !ok {
		l = rate.NewLimiter(rate.Every(c.opts.MinDelay), 1)
		c.limiters[host] = l
	}
	return l
}

// Get fetches rawURL and returns the body. Responses are cached for CacheTTL.
func (c *Client) Get(ctx context.Context, rawURL string) ([]byte, error) {
	if b, ok := c.fromCache(rawURL); ok {
		return b, nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	opts := c.options()
	var lastErr error
	for attempt := 0; attempt <= opts.Retries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<attempt) * opts.MinDelay
			c.log.Debug("retrying", "url", rawURL, "attempt", attempt, "backoff", backoff, "err", lastErr)
			if err := sleep(ctx, backoff); err != nil {
				return nil, err
			}
		}
		if err := c.limiter(u.Host).Wait(ctx); err != nil {
			return nil, err
		}
		// Jitter so requests don't come in a perfectly regular rhythm.
		if err := sleep(ctx, time.Duration(rand.Int64N(int64(opts.MinDelay/2)+1))); err != nil {
			return nil, err
		}
		b, retry, err := c.do(ctx, rawURL, opts.UserAgent)
		if err == nil {
			c.toCache(rawURL, b)
			return b, nil
		}
		lastErr = err
		if !retry {
			break
		}
	}
	return nil, lastErr
}

func (c *Client) do(ctx context.Context, rawURL, userAgent string) (body []byte, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "de-AT,de;q=0.9,en;q=0.5")
	start := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ctx.Err() == nil, err
	}
	defer resp.Body.Close()
	c.log.Debug("fetched", "url", rawURL, "status", resp.StatusCode, "took", time.Since(start).Round(time.Millisecond))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		code := resp.StatusCode
		return nil, code == http.StatusTooManyRequests || code >= 500, &StatusError{URL: rawURL, Code: code}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	return b, true, err
}

func (c *Client) cachePath(rawURL string) string {
	h := sha256.Sum256([]byte(rawURL))
	return filepath.Join(c.opts.CacheDir, hex.EncodeToString(h[:16]))
}

func (c *Client) fromCache(rawURL string) ([]byte, bool) {
	opts := c.options()
	if opts.CacheDir == "" || opts.CacheTTL <= 0 {
		return nil, false
	}
	p := c.cachePath(rawURL)
	st, err := os.Stat(p)
	if err != nil || time.Since(st.ModTime()) > opts.CacheTTL {
		return nil, false
	}
	b, err := os.ReadFile(p)
	return b, err == nil
}

func (c *Client) toCache(rawURL string, b []byte) {
	if opts := c.options(); opts.CacheDir == "" || opts.CacheTTL <= 0 {
		return
	}
	p := c.cachePath(rawURL)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err == nil {
		os.Rename(tmp, p)
	}
}

// PruneCache removes cache files older than the TTL.
func (c *Client) PruneCache() {
	opts := c.options()
	if opts.CacheDir == "" {
		return
	}
	entries, _ := os.ReadDir(opts.CacheDir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > opts.CacheTTL {
			os.Remove(filepath.Join(opts.CacheDir, e.Name()))
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
