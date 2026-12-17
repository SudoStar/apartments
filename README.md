# Wohnungssuche Wien

Finds apartments **for sale** in Vienna on willhaben.at, derStandard Immobilien and ImmoScout24 (immobilienscout24.at). It ranks them against
your search profiles and shows whether each one is priced **below or above the local market**.

- **Hard filters** exclude listings: districts, price, area, rooms, floor, Baurecht, rented-out, gas heating, keywords, …
  A listing that doesn't state a value is *not* excluded. It is flagged "unverified" instead, unless you set
  `strict_unknown: true`.
- **Soft criteria** give a 0–100 score. Each one has a target range, a tolerance band (the score falls
  linearly to 0 across it) and a weight. Unknown values score a neutral 0.5. The detail page shows how much
  each criterion contributed.
- **Public transport** (soft criterion `transit`): closeness to U-Bahn, S-Bahn and tram stops; buses don't
  count. By default U6, U4 and U3 rank highest, then the other U-Bahn lines, then S-Bahn, then trams; every
  value is configurable. Distances are straight-line from the listing's coordinates. When the portal gives
  none, the street address is looked up with the City of Vienna's open address service. A house number
  resolves exactly; a bare street resolves to its midpoint, and only for streets short enough for that to mean
  something. Without a location, the lines the description names are used ("U6 in 3 Gehminuten"). Stop data
  comes from OpenStreetMap (`internal/transit/stops.csv`, refresh with
  `go run ./internal/transit/gen > internal/transit/stops.csv`).
- **Market comparison**: the median asking €/m² is computed from scraped listings in the last 90 days. It
  uses the most specific segment with enough samples: district + size bucket + Altbau/Neubau → district + size →
  district → all of Vienna. The page shows the deviation in %, the percentile and n. Duplicates are counted once.
  New-build project units are left out of the baseline, so it reflects resale prices. You can optionally put an
  external reference table in `data/reference_prices.csv`.
- **Cross-portal dedup**: the same flat on several portals (same district and rooms, area ±1 m², price ±2 %;
  stricter for new-build project units) shows up once, with links to the other listings.
- **Price history** and price drops, a **NEW** tag for listings first seen since you last pressed "Mark all as
  seen", and a **scheduler** that re-scrapes every 6 h by default.
- **PDF export** of a profile's top listings.

## Quick start

You need Go 1.27.4 or newer. There is nothing else to install: the database is SQLite via a pure-Go driver.

```sh
cp config.example.yaml config.yaml   # optional: you can also configure everything in the UI
go run ./cmd/apartments serve        # http://127.0.0.1:8080
```

The database starts empty: set your criteria on the **Settings** page, then start the first search on the
**Search runs** page.

| page | what it shows |
|---|---|
| Results | ranked listings of a profile, with sorting and filtering |
| Listing detail | facts, score breakdown, market comparison with a €/m² histogram, price history, duplicates |
| Search runs | start or cancel a search, live progress, recent runs and their errors |
| Settings | form for all settings |
| Profiles (YAML) | edit, add and delete profiles as YAML |
| Market | median €/m² per district and size, with trend |

### Settings

Configure everything on the **Settings** page: hard filters, soft criteria, public transport, keywords,
scraping, market and server settings. Saving validates the settings, applies them right away, and writes them
to both the database and `config.yaml`. Comments in the file are kept, but trailing-comment alignment is not.
`db`, `listen` and `cache_dir` take effect after a restart. If `config.yaml` is missing, the server starts with
the settings last saved in the UI (or defaults) and creates the file on the first save. When a profile exists in
both the file and the database, the copy saved more recently wins, so hand edits of the file still work.

Besides the Settings form, the **Profiles (YAML)** page edits profiles as YAML, with live validation and a
match count. It also supports several profiles. Saves there are written to the database and `config.yaml`
too. `config.example.yaml` shows the common options; `internal/filter/profile.go` defines every profile option.

### Searching

Start a search on the **Search runs** page. You can choose portals, a page limit, and whether to skip detail
pages or address lookups. While a search runs, the page shows a progress bar, each step's progress and the
estimated time left. Portals are searched in parallel, so the slowest one determines the time left. It is
based on each portal's request rate so far and, until a portal reports its result count, on that portal's
previous run. You can cancel a search: listings fetched up to that point are kept. The
header shows progress on every page.

### Commands

`go run ./cmd/apartments [-config file] [-v] <command> [flags]`; the global flags go before the command.

| command | what it does |
|---|---|
| `serve [-listen addr] [-no-scheduler]` | web UI plus periodic scraping |
| `scrape [-source willhaben,derstandard,immobilienscout24] [-limit N] [-no-detail] [-no-geocode]` | one scrape run |
| `list [-p profile] [-n 25] [-sort score\|market\|ppm2\|price\|area\|newest]` | ranked results in the terminal |
| `market` | median €/m² per district |
| `export [-p profile] [-n 10] [-sort …] [-o file.pdf]` | PDF report of the top listings (default `exports/top<n>-<profile>-<date>.pdf`) |
| `reextract` | re-run text feature extraction on stored listings, offline (after improving the rules) |

`scripts/export-top10.sh [profile] [extra flags]` is a shortcut for the PDF export. It only reads the local
database and never scrapes.

## How scraping works

- Portals are scraped in parallel; if one fails, the others carry on. Address lookups, dedup and the market
  baselines follow once all portals are done.
- willhaben: listing data comes from the `__NEXT_DATA__` JSON embedded in search and detail pages.
  One search covers all selected districts (`areaId = 117222 + district number`), 90 rows per page.
- derStandard: search-result cards are parsed with goquery, one search per district (`/suche/wien-<slug>/kaufen-wohnung`).
  Detail pages use the schema.org `RealEstateListing` JSON-LD plus the cost/metadata list.
- ImmoScout24: search results come from the `window.__INITIAL_STATE__` JSON, one search per district
  (`/regional/wien/wien/<n>-bezirk-<slug>/wohnung-kaufen/seite-<page>`), 15 per page, at most 100 pages.
  New-build project containers are skipped; their units are listed individually. Exposé pages are parsed
  from JSON-LD plus the key facts, costs, Merkmale, Ausstattung, Heizung and Beschreibung sections.
- Detail pages are fetched only for **candidates**: listings that pass some profile's hard filters and have
  no details yet, details older than 7 days (`detail_max_age`), or a changed price. They are
  capped at 150 per portal and run (`detail_max_per_run`).
- Listings are marked inactive when a complete search no longer returns them. If the page limit cut a search
  short, they are marked inactive after 7 days without being seen.
- Requests are polite: at most 1 request every `min_delay` (default 3 s) per site, with jitter. Retries back off
  on 429/5xx, fetches stop on 403/429, and responses are cached on disk.
- Features the portals don't provide as structured data (elevator, floor, commission, Betriebskosten, Baurecht,
  rented, outdoor space, Altbau) are pulled from the German description text (`internal/extract`).

Please keep it low-volume. The portals don't offer public APIs and their terms generally prohibit
automated access, so this is meant for personal use only.

## Adding a portal

1. Create `internal/source/<name>/` and implement `source.Source` (`Search` walks result pages, `Detail` enriches one listing).
2. Call `source.Register("<name>", …)` in `init()`.
3. Add a blank import in `cmd/apartments/sources.go` and an entry under `scrape.sources` in the config.
4. Add trimmed HTML fixtures under `testdata/` and parser tests.

## Layout

```
cmd/apartments        CLI entry point
internal/app          pipeline, scheduler, dedup, profiles, ranking
internal/source/...   portal scrapers (willhaben, derstandard, immobilienscout24) + registry
internal/config       config.yaml: loading, validation, saving
internal/domain       listing and district types
internal/httpx        polite HTTP client (rate limit, retry, cache)
internal/extract      German text feature extraction, number parsing
internal/filter       hard filters and soft scoring
internal/market       €/m² baselines and comparisons
internal/transit      U-Bahn/S-Bahn/tram stops (OSM), distances, transit mentions in texts
internal/geocode      address lookup via data.wien.gv.at
internal/store        SQLite (pure Go, modernc.org/sqlite), embedded migrations
internal/export       PDF report
internal/web          html/template + htmx UI
```

## Development

```sh
go test ./...
go vet ./...
go run honnef.co/go/tools/cmd/staticcheck@latest ./...
```

If a portal changes its layout, the parser tests on `testdata/` fixtures still pass, but live scrapes report
errors such as `__NEXT_DATA__ not found` or `no listing cards found` on the Search runs page. To fix it, save a fresh page as a
fixture and update the parser.

## License

MIT, see [LICENSE](LICENSE).
