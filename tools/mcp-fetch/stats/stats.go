package stats

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/dustin/go-humanize"

	"go.jacobcolvin.com/dotfiles/tools/mcp-fetch/store"
)

// statsOutcomeOrder is the display order for outcomes in the summary
// report. Outcomes not in this list are appended in insertion order.
var statsOutcomeOrder = []string{
	store.OutcomeOK,
	store.OutcomeDenied,
	store.OutcomeRobotsDenied,
	store.OutcomeHTTPError,
	store.OutcomeFetchError,
	store.OutcomeInvalidURL,
	store.OutcomeBadPattern,
	store.OutcomeInternalError,
}

// Summary is the structured view of stats output. [Format] renders this;
// tests assert on its fields directly so they don't churn on whitespace
// tweaks.
type Summary struct {
	Window        Window
	DBPath        string
	Outcomes      []OutcomeRow
	TopHosts      []store.HostCount
	Recent        []store.FetchRecord
	Total         int
	ResponseBytes int64
	OutputBytes   int64
	AvgDurationMs float64
	CacheHits     int
	TopLimit      int
}

// Window describes the time bounds of the rows aggregated by [Summary].
type Window struct {
	Since    time.Time // zero = "all time"
	Earliest time.Time
	Latest   time.Time
}

// OutcomeRow is one row of the outcome breakdown.
type OutcomeRow struct {
	Outcome string
	Count   int
	Pct     float64
}

// Run executes the `stats` subcommand: it parses flags, opens the store,
// aggregates the history, and prints the report. It returns a process
// exit code.
func Run(args []string) int {
	fs := flag.NewFlagSet("stats", flag.ContinueOnError)

	dbPath := fs.String("db", "", "path to SQLite store (default: $XDG_STATE_HOME/mcp-fetch/fetches.db)")
	sinceStr := fs.String("since", "", "only count rows newer than this (e.g. 24h, 30m, 7d)")
	last := fs.Int("last", 0, "if >0, append the most recent N rows below the summary")
	top := fs.Int("top", 10, "how many hosts to list under Top hosts")

	err := fs.Parse(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}

		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)

		return 2
	}

	resolved, err := ResolveDBPath(*dbPath)
	if err != nil {
		return bail("%s", err.Error())
	}

	_, statErr := os.Stat(resolved)
	if os.IsNotExist(statErr) {
		return bail("no fetch database at %s", resolved)
	}

	since, err := ParseSince(*sinceStr)
	if err != nil {
		return bailCode(2, "invalid --since: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	st, err := store.Open(ctx, resolved)
	if err != nil {
		return bail("opening store: %v", err)
	}

	defer func() {
		closeErr := st.Close()
		if closeErr != nil {
			bail("closing store: %v", closeErr)
		}
	}()

	var sinceTime time.Time

	if since > 0 {
		sinceTime = time.Now().Add(-since)
	}

	summaryStats, err := st.Summary(ctx, sinceTime)
	if err != nil {
		return bail("querying summary: %v", err)
	}

	hosts, err := st.TopHosts(ctx, sinceTime, *top)
	if err != nil {
		return bail("querying top hosts: %v", err)
	}

	var recent []store.FetchRecord

	if *last > 0 {
		recent, err = st.RecentFetches(ctx, *last)
		if err != nil {
			return bail("querying recent fetches: %v", err)
		}
	}

	summary := Build(resolved, summaryStats, hosts, recent, *top)
	summary.Window.Since = sinceTime

	err = Format(os.Stdout, summary)
	if err != nil {
		return bail("%v", err)
	}

	return 0
}

// bail prints msg to stderr and returns 1.
func bail(format string, a ...any) int {
	return bailCode(1, format, a...)
}

// bailCode prints msg to stderr and returns code.
func bailCode(code int, format string, a ...any) int {
	_, _ = fmt.Fprintf(os.Stderr, format+"\n", a...)

	return code
}

// ResolveDBPath honors an explicit --db, then $XDG_STATE_HOME, then
// $HOME/.local/state. Returns an error when none of those resolve.
func ResolveDBPath(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}

	if state := os.Getenv("XDG_STATE_HOME"); state != "" {
		return filepath.Join(state, "mcp-fetch", "fetches.db"), nil
	}

	if home := os.Getenv("HOME"); home != "" {
		return filepath.Join(home, ".local", "state", "mcp-fetch", "fetches.db"), nil
	}

	return "", errors.New(
		"cannot resolve default --db path: $XDG_STATE_HOME and $HOME both unset; pass --db explicitly",
	)
}

// Build turns the raw store output into the display-ready [Summary]. No
// IO, so tests can hit it with fixtures.
func Build(
	dbPath string,
	stats store.SummaryStats,
	hosts []store.HostCount,
	recent []store.FetchRecord,
	topLimit int,
) Summary {
	out := Summary{
		DBPath:        dbPath,
		Window:        Window{Earliest: stats.Earliest, Latest: stats.Latest},
		Total:         stats.Total,
		TopHosts:      hosts,
		ResponseBytes: stats.TotalResponseBytes,
		OutputBytes:   stats.TotalOutputBytes,
		AvgDurationMs: stats.AvgDurationMs,
		CacheHits:     stats.CacheHits,
		Recent:        recent,
		TopLimit:      topLimit,
	}

	out.Outcomes = orderedOutcomes(stats.OutcomeCounts, stats.Total)

	return out
}

func orderedOutcomes(counts map[string]int, total int) []OutcomeRow {
	if total == 0 {
		return nil
	}

	seen := map[string]bool{}
	out := make([]OutcomeRow, 0, len(counts))

	for _, name := range statsOutcomeOrder {
		count, ok := counts[name]
		if !ok {
			continue
		}

		out = append(out, OutcomeRow{
			Outcome: name,
			Count:   count,
			Pct:     percent(count, total),
		})

		seen[name] = true
	}

	// Append any unknown outcomes in alphabetical order so the listing
	// remains deterministic.
	var extras []string

	for name := range counts {
		if !seen[name] {
			extras = append(extras, name)
		}
	}

	sort.Strings(extras)

	for _, name := range extras {
		out = append(out, OutcomeRow{
			Outcome: name,
			Count:   counts[name],
			Pct:     percent(counts[name], total),
		})
	}

	return out
}

func percent(part, total int) float64 {
	if total == 0 {
		return 0
	}

	return float64(part) * 100 / float64(total)
}

// Format writes a human-readable report to w. The report holds only
// ASCII, in tab-aligned columns. Programs should read [Summary] in
// place of the report. Format builds the whole report before it writes
// to w, and it returns the error of that write.
func Format(w io.Writer, s Summary) error {
	var b bytes.Buffer

	fmt.Fprintf(&b, "DB:      %s\n", s.DBPath)
	fmt.Fprintf(&b, "Window:  %s\n\n", formatWindow(s.Window, s.Total))

	if s.Total == 0 {
		fmt.Fprintln(&b, "No records.")

		return writeReport(w, &b)
	}

	fmt.Fprintln(&b, "Outcomes")

	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)

	for _, row := range s.Outcomes {
		tableRowf(tw, "  %-14s\t%5d\t%5.1f%%\t\n", row.Outcome, row.Count, row.Pct)
	}

	flushTable(tw)

	if len(s.TopHosts) > 0 {
		fmt.Fprintf(&b, "\nTop hosts (%d)\n", s.TopLimit)

		tw = tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		for _, h := range s.TopHosts {
			tableRowf(tw, "  %-28s\t%5d\t\n", h.Host, h.Count)
		}

		flushTable(tw)
	}

	fmt.Fprintln(&b, "\nTotals")
	fmt.Fprintf(&b, "  Bytes fetched   %s (response) / %s (returned)\n",
		humanize.IBytes(uint64(max(s.ResponseBytes, 0))),
		humanize.IBytes(uint64(max(s.OutputBytes, 0))))
	fmt.Fprintf(&b, "  Avg duration    %.0f ms\n", s.AvgDurationMs)
	fmt.Fprintf(&b, "  Cache hits      %d / %d (%.1f%%)\n",
		s.CacheHits, s.Total, percent(s.CacheHits, s.Total))

	if len(s.Recent) > 0 {
		fmt.Fprintln(&b, "\nRecent")

		tw = tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		tableRowf(tw, "  TIMESTAMP\tOUTCOME\tSTATUS\tHOST\tURL\n")

		for i := range s.Recent {
			r := &s.Recent[i]
			tableRowf(tw, "  %s\t%s\t%d\t%s\t%s\n",
				r.Timestamp.Format(time.DateTime),
				r.Outcome, r.StatusCode, r.Host, r.URL)
		}

		flushTable(tw)
	}

	return writeReport(w, &b)
}

// tableRowf writes a row of a table to tw, whose writer is a
// [bytes.Buffer]. A write to a [bytes.Buffer] does not fail, so neither
// does the write to tw.
func tableRowf(tw *tabwriter.Writer, format string, a ...any) {
	fmt.Fprintf(tw, format, a...) //nolint:errcheck // A write to a bytes.Buffer does not fail.
}

// flushTable flushes tw, whose writer is a [bytes.Buffer]. A write to
// a [bytes.Buffer] does not fail, so neither does the flush.
func flushTable(tw *tabwriter.Writer) {
	_ = tw.Flush() //nolint:errcheck // A write to a bytes.Buffer does not fail.
}

// writeReport writes the report in b to w.
func writeReport(w io.Writer, b *bytes.Buffer) error {
	_, err := b.WriteTo(w)
	if err != nil {
		return fmt.Errorf("writing the report: %w", err)
	}

	return nil
}

func formatWindow(w Window, total int) string {
	if total == 0 && w.Since.IsZero() {
		return "all time (no records)"
	}

	prefix := "all time"
	if !w.Since.IsZero() {
		prefix = fmt.Sprintf("since %s", w.Since.Format(time.DateTime))
	}

	if total == 0 {
		return fmt.Sprintf("%s (no records)", prefix)
	}

	return fmt.Sprintf("%s (%d records, %s -> %s)",
		prefix, total,
		w.Earliest.Format(time.DateTime),
		w.Latest.Format(time.DateTime))
}

// ParseSince parses the `--since` flag. [time.ParseDuration] does not
// accept a `d` unit, so values matching exactly `^[0-9]+d$` are rewritten
// to `<N>*24h` before parsing. Anything else - `1.5d`, `7d12h`, `7D` - is
// passed straight to [time.ParseDuration] and surfaces its native parse
// error.
func ParseSince(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}

	if isIntegerDays(s) {
		days, err := time.ParseDuration(s[:len(s)-1] + "h")
		if err != nil {
			return 0, fmt.Errorf("parsing days: %w", err)
		}

		return days * 24, nil
	}

	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("parsing duration: %w", err)
	}

	return d, nil
}

func isIntegerDays(s string) bool {
	if len(s) < 2 || s[len(s)-1] != 'd' {
		return false
	}

	for _, r := range s[:len(s)-1] {
		if r < '0' || r > '9' {
			return false
		}
	}

	return true
}
