// Command apartments finds apartments for sale in Vienna, ranks them against
// search profiles and compares their price with the local market.
//
// Usage:
//
//	apartments [-config config.yaml] serve                 # web UI + scheduler
//	apartments [-config config.yaml] scrape [flags]        # one scrape run
//	apartments [-config config.yaml] list [-p profile]     # print ranked results
//	apartments [-config config.yaml] market                # print district medians
//	apartments [-config config.yaml] export [-p profile] [-n 10] [-o file.pdf]
//	apartments [-config config.yaml] reextract             # re-run text extraction offline
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"apartments/internal/app"
	"apartments/internal/config"
	"apartments/internal/domain"
	"apartments/internal/export"
	"apartments/internal/filter"
	"apartments/internal/store"
	"apartments/internal/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	global := flag.NewFlagSet("apartments", flag.ExitOnError)
	cfgPath := global.String("config", "config.yaml", "path to config file")
	verbose := global.Bool("v", false, "verbose (debug) logging")
	global.Usage = func() {
		fmt.Fprintf(global.Output(), "usage: apartments [-config file] [-v] <serve|scrape|list|market|export|reextract> [flags]\n")
		global.PrintDefaults()
	}
	global.Parse(os.Args[1:])
	if global.NArg() == 0 {
		global.Usage()
		os.Exit(2)
	}

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(*cfgPath)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return err
	}
	if missing {
		cfg = config.Default()
	}
	st, err := store.Open(cfg.DB)
	if err != nil {
		return err
	}
	defer st.Close()
	if missing {
		// Fall back to the settings last saved from the web UI, else defaults.
		stored, ok, err := app.StoredConfig(ctx, st)
		switch {
		case err != nil:
			return err
		case ok:
			log.Warn("config file not found; using the settings last saved in the web UI", "path", *cfgPath)
			cfg = stored
		default:
			log.Warn("config file not found; starting with defaults — configure on the Settings page, it will be saved to "+*cfgPath, "path", *cfgPath)
		}
	}
	a, err := app.New(ctx, cfg, st, log, app.Options{ConfigPath: *cfgPath})
	if err != nil {
		return err
	}

	cmd, args := global.Arg(0), global.Args()[1:]
	switch cmd {
	case "serve":
		return serve(ctx, a, log, args)
	case "scrape":
		return scrape(ctx, a, args)
	case "list":
		return list(ctx, a, args)
	case "market":
		return printMarket(a)
	case "export":
		return exportPDF(ctx, a, args)
	case "reextract":
		n, err := a.Reextract(ctx)
		if err == nil {
			fmt.Printf("re-extracted text features: %d listings updated\n", n)
		}
		return err
	default:
		global.Usage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func serve(ctx context.Context, a *app.App, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", a.Config().Listen, "listen address")
	noSched := fs.Bool("no-scheduler", false, "don't scrape periodically (manual 'scrape now' still works)")
	fs.Parse(args)

	if !*noSched {
		go a.RunScheduler(ctx)
	}

	h, err := web.New(a, log)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: *listen, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Info("web UI listening", "url", "http://"+*listen)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func scrape(ctx context.Context, a *app.App, args []string) error {
	fs := flag.NewFlagSet("scrape", flag.ExitOnError)
	src := fs.String("source", "", "comma-separated sources to scrape (default: all enabled)")
	pages := fs.Int("limit", 0, "max result pages per search (default: config scrape.max_pages)")
	noDetail := fs.Bool("no-detail", false, "skip detail pages")
	noGeo := fs.Bool("no-geocode", false, "skip address lookups (used for public transport scoring)")
	fs.Parse(args)
	opts := app.ScrapeOptions{MaxPages: *pages, NoDetail: *noDetail, NoGeocode: *noGeo}
	if *src != "" {
		opts.Sources = strings.Split(*src, ",")
	}
	return a.Scrape(ctx, opts)
}

func list(ctx context.Context, a *app.App, args []string) error {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	prof := fs.String("p", "default", "profile")
	n := fs.Int("n", 25, "number of results")
	sortBy := fs.String("sort", "score", "score|market|ppm2|price|area|newest")
	fs.Parse(args)
	res, err := a.Results(ctx, app.Query{Profile: *prof, Sort: *sortBy})
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "score\tprice\tm²\trooms\t€/m²\tvs.market\tdistrict\t\ttitle\t")
	for i, r := range res {
		if i >= *n {
			break
		}
		mkt := "–"
		if r.Cmp.OK {
			mkt = fmt.Sprintf("%+.0f%%", r.Cmp.DeviationPct)
		}
		title := r.L.Title
		if len([]rune(title)) > 60 {
			title = string([]rune(title)[:59]) + "…"
		}
		fmt.Fprintf(tw, "%.0f\t%s\t%.0f\t%g\t%s\t%s\t%s\t\t%s\t\n", r.Result.Score, filter.FormatThousands(r.L.Price),
			r.L.Area, r.L.Rooms, filter.FormatThousands(r.L.PricePerM2()), mkt, domain.DistrictLabel(r.L.District), title)
	}
	tw.Flush()
	fmt.Printf("\n%d listings pass profile %q\n", len(res), *prof)
	return nil
}

func printMarket(a *app.App) error {
	ix := a.Market()
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "district\tn\tmedian €/m²\tp25\tp75\treference\t")
	for _, d := range ix.Districts() {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%s\t\n", domain.DistrictLabel(d.District.Postcode), d.N,
			filter.FormatThousands(d.Median), filter.FormatThousands(d.P25), filter.FormatThousands(d.P75), filter.FormatThousands(d.Ref))
	}
	med, n := ix.City()
	fmt.Fprintf(tw, "Vienna\t%d\t%s\t\t\t\t\n", n, filter.FormatThousands(med))
	return tw.Flush()
}

func exportPDF(ctx context.Context, a *app.App, args []string) error {
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	prof := fs.String("p", "default", "profile")
	n := fs.Int("n", 10, "number of listings")
	sortBy := fs.String("sort", "score", "score|market|ppm2|price|area|newest")
	out := fs.String("o", "", "output file (default exports/top<N>-<profile>-<date>.pdf)")
	fs.Parse(args)

	res, err := a.Results(ctx, app.Query{Profile: *prof, Sort: *sortBy})
	if err != nil {
		return err
	}
	matching := len(res)
	if len(res) > *n {
		res = res[:*n]
	}
	p, _, _ := a.Profile(*prof)
	now := time.Now()
	path := *out
	if path == "" {
		path = filepath.Join("exports", fmt.Sprintf("top%d-%s-%s.pdf", *n, *prof, now.Format("2006-01-02-1504")))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	err = export.WritePDF(f, export.Report{Profile: *prof, Criteria: p, Results: res, Matching: matching,
		Generated: now, MarketWindow: a.Config().Market.WindowDays})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return err
	}
	fmt.Printf("wrote %s (%d of %d matching listings)\n", path, len(res), matching)
	return nil
}
