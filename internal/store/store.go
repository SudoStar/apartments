// Package store persists listings, price history, profiles and scrape runs in SQLite.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"apartments/internal/domain"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Store wraps the SQLite database.
type Store struct{ db *sql.DB }

// Open opens (creating if needed) the database at path and applies migrations.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: serialize writers, avoids SQLITE_BUSY
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	slices.Sort(files)
	for i, f := range files {
		if i < version {
			continue
		}
		b, err := migrations.ReadFile(f)
		if err != nil {
			return err
		}
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(b)); err != nil {
			tx.Rollback()
			return fmt.Errorf("%s: %w", f, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// UpsertResult reports what changed for an upserted listing.
type UpsertResult struct {
	New          bool
	PriceChanged bool
	OldPrice     float64
}

// Upsert inserts or updates a listing. For existing listings, the new data is
// merged over the stored data (so detail-page fields survive a search-page
// update). On return l holds the merged listing including its ID.
func (s *Store) Upsert(ctx context.Context, l *domain.Listing, now time.Time) (UpsertResult, error) {
	var res UpsertResult
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()

	var (
		id                  int64
		data                string
		firstSeen, detailAt int64
		groupID             int64
	)
	err = tx.QueryRowContext(ctx,
		`SELECT id, data, first_seen, detail_fetched_at, group_id FROM listings WHERE source = ? AND external_id = ?`,
		l.Source, l.ExternalID).Scan(&id, &data, &firstSeen, &detailAt, &groupID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res.New = true
		l.FirstSeen = now
	case err != nil:
		return res, err
	default:
		var old domain.Listing
		if err := json.Unmarshal([]byte(data), &old); err != nil {
			return res, fmt.Errorf("decode listing %d: %w", id, err)
		}
		res.OldPrice = old.Price
		res.PriceChanged = l.Price > 0 && old.Price > 0 && l.Price != old.Price
		detail := l.DetailFetched
		old.Merge(l)
		*l = old
		l.ID = id
		l.FirstSeen = time.Unix(firstSeen, 0)
		l.GroupID = groupID
		l.DetailFetched = time.Unix(detailAt, 0)
		if !detail.IsZero() {
			l.DetailFetched = detail
		}
	}
	l.LastSeen = now
	l.Active = true

	b, err := json.Marshal(l)
	if err != nil {
		return res, err
	}
	detailAt = 0
	if !l.DetailFetched.IsZero() && l.DetailFetched.Unix() > 0 {
		detailAt = l.DetailFetched.Unix()
	}
	if res.New {
		r, err := tx.ExecContext(ctx, `INSERT INTO listings
			(source, external_id, url, title, price, area, rooms, district, data, first_seen, last_seen, detail_fetched_at, active)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)`,
			l.Source, l.ExternalID, l.URL, l.Title, l.Price, l.Area, l.Rooms, l.District, string(b),
			now.Unix(), now.Unix(), detailAt)
		if err != nil {
			return res, err
		}
		if l.ID, err = r.LastInsertId(); err != nil {
			return res, err
		}
	} else {
		_, err := tx.ExecContext(ctx, `UPDATE listings SET url = ?, title = ?, price = ?, area = ?, rooms = ?,
			district = ?, data = ?, last_seen = ?, detail_fetched_at = ?, active = 1 WHERE id = ?`,
			l.URL, l.Title, l.Price, l.Area, l.Rooms, l.District, string(b), now.Unix(), detailAt, l.ID)
		if err != nil {
			return res, err
		}
	}
	if l.Price > 0 && (res.New || res.PriceChanged) {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO price_history (listing_id, seen_at, price) VALUES (?, ?, ?)`,
			l.ID, now.Unix(), l.Price); err != nil {
			return res, err
		}
	}
	return res, tx.Commit()
}

// UpdateData rewrites a stored listing's data without touching its
// first/last-seen timestamps or price history (used for offline re-processing).
func (s *Store) UpdateData(ctx context.Context, l *domain.Listing) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE listings SET title = ?, price = ?, area = ?, rooms = ?, district = ?, data = ? WHERE id = ?`,
		l.Title, l.Price, l.Area, l.Rooms, l.District, string(b), l.ID)
	return err
}

// MarkInactive deactivates listings of a source (optionally restricted to
// districts) that were not seen since the given time.
func (s *Store) MarkInactive(ctx context.Context, source string, districts []int, notSeenSince time.Time) (int64, error) {
	q := `UPDATE listings SET active = 0 WHERE source = ? AND active = 1 AND last_seen < ?`
	args := []any{source, notSeenSince.Unix()}
	if len(districts) > 0 {
		q += ` AND district IN (` + placeholders(len(districts)) + `)`
		for _, d := range districts {
			args = append(args, d)
		}
	}
	r, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

const listingCols = `l.id, l.data, l.first_seen, l.last_seen, l.detail_fetched_at, l.active, l.group_id,
	COALESCE((SELECT MAX(price) FROM price_history ph WHERE ph.listing_id = l.id), 0)`

func scanListing(sc interface{ Scan(...any) error }) (*domain.Listing, error) {
	var (
		l                                domain.Listing
		data                             string
		first, last, detail, active, grp int64
		maxPrice                         float64
	)
	if err := sc.Scan(&l.ID, &data, &first, &last, &detail, &active, &grp, &maxPrice); err != nil {
		return nil, err
	}
	id := l.ID
	if err := json.Unmarshal([]byte(data), &l); err != nil {
		return nil, fmt.Errorf("decode listing %d: %w", id, err)
	}
	l.ID = id
	l.FirstSeen = time.Unix(first, 0)
	l.LastSeen = time.Unix(last, 0)
	if detail > 0 {
		l.DetailFetched = time.Unix(detail, 0)
	}
	l.Active = active == 1
	l.GroupID = grp
	l.PrevMaxPrice = maxPrice
	return &l, nil
}

// All returns all listings, optionally only active ones.
func (s *Store) All(ctx context.Context, activeOnly bool) ([]*domain.Listing, error) {
	q := `SELECT ` + listingCols + ` FROM listings l`
	if activeOnly {
		q += ` WHERE l.active = 1`
	}
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.Listing
	for rows.Next() {
		l, err := scanListing(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ErrNotFound is returned when a listing does not exist.
var ErrNotFound = errors.New("not found")

// Get returns one listing by ID.
func (s *Store) Get(ctx context.Context, id int64) (*domain.Listing, error) {
	l, err := scanListing(s.db.QueryRowContext(ctx, `SELECT `+listingCols+` FROM listings l WHERE l.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return l, err
}

// PricePoint is one price observation.
type PricePoint struct {
	At    time.Time
	Price float64
}

// PriceHistory returns the price observations of a listing, oldest first.
func (s *Store) PriceHistory(ctx context.Context, id int64) ([]PricePoint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seen_at, price FROM price_history WHERE listing_id = ? ORDER BY seen_at`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PricePoint
	for rows.Next() {
		var at int64
		var p PricePoint
		if err := rows.Scan(&at, &p.Price); err != nil {
			return nil, err
		}
		p.At = time.Unix(at, 0)
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetGroups replaces all duplicate-group assignments (listing ID → group ID).
func (s *Store) SetGroups(ctx context.Context, groups map[int64]int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE listings SET group_id = 0 WHERE group_id != 0`); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `UPDATE listings SET group_id = ? WHERE id = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for id, g := range groups {
		if _, err := stmt.ExecContext(ctx, g, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// --- profiles ---

// SaveProfile stores a profile's YAML source.
func (s *Store) SaveProfile(ctx context.Context, name, yamlText string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO profiles (name, yaml, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET yaml = excluded.yaml, updated_at = excluded.updated_at`,
		name, yamlText, time.Now().Unix())
	return err
}

// DeleteProfile removes a stored profile.
func (s *Store) DeleteProfile(ctx context.Context, name string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM profiles WHERE name = ?`, name)
	return err
}

// StoredProfile is a profile's YAML source and when it was last saved.
type StoredProfile struct {
	YAML    string
	Updated time.Time
}

// Profiles returns stored profiles by name.
func (s *Store) Profiles(ctx context.Context) (map[string]StoredProfile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, yaml, updated_at FROM profiles`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]StoredProfile{}
	for rows.Next() {
		var n, y string
		var at int64
		if err := rows.Scan(&n, &y, &at); err != nil {
			return nil, err
		}
		out[n] = StoredProfile{YAML: y, Updated: time.Unix(at, 0)}
	}
	return out, rows.Err()
}

// --- key/value ---

// GetKV returns a stored value ("" if missing).
func (s *Store) GetKV(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetKV stores a value.
func (s *Store) SetKV(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO kv (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// --- scrape runs ---

// Run records one scrape of one source.
type Run struct {
	ID                                  int64
	Source                              string
	StartedAt, FinishedAt               time.Time
	Pages, Found, New, Updated, Details int
	Error                               string
}

// StartRun records the start of a scrape run.
func (s *Store) StartRun(ctx context.Context, source string, at time.Time) (int64, error) {
	r, err := s.db.ExecContext(ctx, `INSERT INTO scrape_runs (source, started_at) VALUES (?, ?)`, source, at.Unix())
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

// FinishRun records the outcome of a scrape run.
func (s *Store) FinishRun(ctx context.Context, r *Run) error {
	_, err := s.db.ExecContext(ctx, `UPDATE scrape_runs SET finished_at = ?, pages = ?, found = ?, new = ?,
		updated = ?, details = ?, error = ? WHERE id = ?`,
		r.FinishedAt.Unix(), r.Pages, r.Found, r.New, r.Updated, r.Details, r.Error, r.ID)
	return err
}

// RecentRuns returns the latest scrape runs, newest first.
func (s *Store) RecentRuns(ctx context.Context, limit int) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, source, started_at, finished_at, pages, found, new, updated,
		details, error FROM scrape_runs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		var st, fin int64
		if err := rows.Scan(&r.ID, &r.Source, &st, &fin, &r.Pages, &r.Found, &r.New, &r.Updated, &r.Details, &r.Error); err != nil {
			return nil, err
		}
		r.StartedAt = time.Unix(st, 0)
		if fin > 0 {
			r.FinishedAt = time.Unix(fin, 0)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- market snapshots ---

// Snapshot is a district median on a given day.
type Snapshot struct {
	Day      string
	District int
	Median   float64
	N        int
}

// SaveSnapshots stores (replacing) the medians for a day.
func (s *Store) SaveSnapshots(ctx context.Context, snaps []Snapshot) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, sn := range snaps {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO market_snapshots (day, district, median, n) VALUES (?, ?, ?, ?)`,
			sn.Day, sn.District, sn.Median, sn.N); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Snapshots returns all stored snapshots, oldest first.
func (s *Store) Snapshots(ctx context.Context) ([]Snapshot, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT day, district, median, n FROM market_snapshots ORDER BY day, district`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Snapshot
	for rows.Next() {
		var sn Snapshot
		if err := rows.Scan(&sn.Day, &sn.District, &sn.Median, &sn.N); err != nil {
			return nil, err
		}
		out = append(out, sn)
	}
	return out, rows.Err()
}

// --- geocode cache ---

// GeoEntry is a cached address lookup.
type GeoEntry struct {
	Found       bool
	Lat, Lon    float64
	Precision   string
	Uncertainty float64
	FetchedAt   time.Time
}

// Geocode returns a cached lookup; ok is false if the key was never looked up.
func (s *Store) Geocode(ctx context.Context, key string) (e GeoEntry, ok bool, err error) {
	var found int
	var at int64
	err = s.db.QueryRowContext(ctx, `SELECT found, lat, lon, precision, uncertainty, fetched_at FROM geocode_cache WHERE key = ?`, key).
		Scan(&found, &e.Lat, &e.Lon, &e.Precision, &e.Uncertainty, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return e, false, nil
	}
	if err != nil {
		return e, false, err
	}
	e.Found, e.FetchedAt = found == 1, time.Unix(at, 0)
	return e, true, nil
}

// SaveGeocode caches a lookup result (including "not found").
func (s *Store) SaveGeocode(ctx context.Context, key string, e GeoEntry) error {
	found := 0
	if e.Found {
		found = 1
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO geocode_cache (key, found, lat, lon, precision, uncertainty, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (key) DO UPDATE SET found = excluded.found, lat = excluded.lat,
		lon = excluded.lon, precision = excluded.precision, uncertainty = excluded.uncertainty, fetched_at = excluded.fetched_at`,
		key, found, e.Lat, e.Lon, e.Precision, e.Uncertainty, e.FetchedAt.Unix())
	return err
}
