-- Address lookups (data.wien.gv.at), so each street is geocoded only once.
CREATE TABLE geocode_cache (
    key         TEXT PRIMARY KEY, -- "<postcode>|<normalized query>"
    found       INTEGER NOT NULL,
    lat         REAL    NOT NULL DEFAULT 0,
    lon         REAL    NOT NULL DEFAULT 0,
    precision   TEXT    NOT NULL DEFAULT '',
    uncertainty REAL    NOT NULL DEFAULT 0,
    fetched_at  INTEGER NOT NULL
);
