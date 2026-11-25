// Package source defines the interface implemented by listing portals and a
// registry so new portals can be added without touching the pipeline.
//
// To add a portal: create a package under internal/source/<name>, implement
// Source, call source.Register in an init function, and blank-import the
// package in cmd/apartments/sources.go.
package source

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"apartments/internal/domain"
)

// Fetcher retrieves a URL (implemented by httpx.Client; faked in tests).
type Fetcher interface {
	Get(ctx context.Context, url string) ([]byte, error)
}

// Query restricts a search.
type Query struct {
	Districts []int // Vienna postcodes; empty = all of Vienna
	MaxPages  int   // per search (0 = source default)
	// OnTotal, if set, receives the source's current estimate of the total
	// number of result pages it will fetch (for progress display). It may be
	// called repeatedly as the estimate improves.
	OnTotal func(pages int)
}

// ReportTotal calls q.OnTotal if set.
func (q Query) ReportTotal(pages int) {
	if q.OnTotal != nil && pages > 0 {
		q.OnTotal(pages)
	}
}

// Stats summarizes a search.
type Stats struct {
	Pages    int
	Found    int
	Complete bool // all result pages were fetched (no MaxPages truncation, no error)
}

// PageFunc receives the listings of one result page. Returning an error stops the search.
type PageFunc func(page int, listings []domain.Listing) error

// Source is a listing portal.
type Source interface {
	// Name is the stable identifier stored with each listing (e.g. "willhaben").
	Name() string
	// Label is a display name.
	Label() string
	// Search walks result pages for apartments for sale in Vienna.
	Search(ctx context.Context, q Query, fn PageFunc) (Stats, error)
	// Detail fetches the listing's detail page and merges the extra data into l.
	Detail(ctx context.Context, l *domain.Listing) error
}

// Factory constructs a Source.
type Factory func(Fetcher) Source

var (
	mu       sync.RWMutex
	registry = map[string]Factory{}
)

// Register makes a source available by name. It panics on duplicates.
func Register(name string, f Factory) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := registry[name]; dup {
		panic("source: duplicate registration of " + name)
	}
	registry[name] = f
}

// New constructs the named source.
func New(name string, f Fetcher) (Source, error) {
	mu.RLock()
	defer mu.RUnlock()
	fac, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("unknown source %q (available: %v)", name, namesLocked())
	}
	return fac(f), nil
}

// Names lists registered sources, sorted.
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	return namesLocked()
}

func namesLocked() []string {
	out := make([]string, 0, len(registry))
	for n := range registry {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
