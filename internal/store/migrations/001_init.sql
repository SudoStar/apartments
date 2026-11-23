CREATE TABLE listings (
    id                INTEGER PRIMARY KEY,
    source            TEXT    NOT NULL,
    external_id       TEXT    NOT NULL,
    url               TEXT    NOT NULL DEFAULT '',
    title             TEXT    NOT NULL DEFAULT '',
    price             REAL    NOT NULL DEFAULT 0,
    area              REAL    NOT NULL DEFAULT 0,
    rooms             REAL    NOT NULL DEFAULT 0,
    district          INTEGER NOT NULL DEFAULT 0,
    data              TEXT    NOT NULL,           -- full domain.Listing as JSON
    first_seen        INTEGER NOT NULL,           -- unix seconds
    last_seen         INTEGER NOT NULL,
    detail_fetched_at INTEGER NOT NULL DEFAULT 0,
    active            INTEGER NOT NULL DEFAULT 1,
    group_id          INTEGER NOT NULL DEFAULT 0, -- cross-portal duplicate group
    UNIQUE (source, external_id)
);
CREATE INDEX listings_district ON listings (district);
CREATE INDEX listings_active   ON listings (active, last_seen);

CREATE TABLE price_history (
    listing_id INTEGER NOT NULL REFERENCES listings (id) ON DELETE CASCADE,
    seen_at    INTEGER NOT NULL,
    price      REAL    NOT NULL,
    PRIMARY KEY (listing_id, seen_at)
);

CREATE TABLE profiles (
    name       TEXT PRIMARY KEY,
    yaml       TEXT    NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE scrape_runs (
    id          INTEGER PRIMARY KEY,
    source      TEXT    NOT NULL,
    started_at  INTEGER NOT NULL,
    finished_at INTEGER NOT NULL DEFAULT 0,
    pages       INTEGER NOT NULL DEFAULT 0,
    found       INTEGER NOT NULL DEFAULT 0,
    new         INTEGER NOT NULL DEFAULT 0,
    updated     INTEGER NOT NULL DEFAULT 0,
    details     INTEGER NOT NULL DEFAULT 0,
    error       TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE market_snapshots (
    day      TEXT    NOT NULL, -- YYYY-MM-DD
    district INTEGER NOT NULL,
    median   REAL    NOT NULL,
    n        INTEGER NOT NULL,
    PRIMARY KEY (day, district)
);

CREATE TABLE kv (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
