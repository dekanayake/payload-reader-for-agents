// Package index streams a log file once, mines templates with Drain and
// writes a SQLite index: one row per template, one row per record (cluster id,
// byte offset, length, timestamp). The raw log is never loaded into memory.
package index

import (
	"bufio"
	"database/sql"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/dekanayake/payload-reader-for-agents/internal/drain"
	"github.com/dekanayake/payload-reader-for-agents/internal/logparse"
	"github.com/dekanayake/payload-reader-for-agents/internal/regexcfg"
	"github.com/dekanayake/payload-reader-for-agents/internal/regexgen"
)

// Options control the miner.
type Options struct {
	Depth       int
	SimTh       float64
	MaxChildren int
	RegexConfig string // JSON file with template regexes (read, then updated)
}

// Stats is what Build reports.
type Stats struct {
	Lines, Records, Templates int
	Bytes                     int64
	Elapsed                   time.Duration
	Regex                     RegexStats
}

const schema = `
CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT);
CREATE TABLE templates(id INTEGER PRIMARY KEY, template TEXT, count INTEGER,
  first_ts INTEGER, last_ts INTEGER, first_rec INTEGER, last_rec INTEGER,
  score REAL, why TEXT, regex TEXT, slots TEXT, regex_match REAL, regex_source TEXT);
CREATE TABLE json_fields(template_id INTEGER, path TEXT, type TEXT, present INTEGER, example TEXT);
CREATE TABLE regex_misses(template_id INTEGER, line TEXT);
CREATE TABLE records(rec INTEGER PRIMARY KEY, cluster INTEGER, offset INTEGER, len INTEGER, ts INTEGER);
`

type cstat struct {
	count             int
	firstTS, lastTS   int64
	firstRec, lastRec int
}

// Open opens an index database.
func Open(dbPath string) (*sql.DB, error) { return sql.Open("sqlite", dbPath) }

// Build indexes logPath into dbPath (overwriting it).
func Build(logPath, dbPath string, o Options) (Stats, error) {
	start := time.Now()
	var st Stats
	_ = os.Remove(dbPath)
	db, err := Open(dbPath)
	if err != nil {
		return st, err
	}
	defer db.Close()
	for _, p := range []string{"PRAGMA journal_mode=OFF", "PRAGMA synchronous=OFF", schema} {
		if _, err := db.Exec(p); err != nil {
			return st, err
		}
	}

	f, err := os.Open(logPath)
	if err != nil {
		return st, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)

	d := drain.New(o.Depth, o.SimTh, o.MaxChildren)
	stats := map[int]*cstat{}

	tx, err := db.Begin()
	if err != nil {
		return st, err
	}
	ins, err := tx.Prepare("INSERT INTO records(rec,cluster,offset,len,ts) VALUES(?,?,?,?,?)")
	if err != nil {
		return st, err
	}

	// current record being assembled (first line + continuation lines)
	var (
		cur      string
		curOff   int64
		curLen   int64
		haveCur  bool
		offset   int64
		lastTS   int64
		minTS    int64 = math.MaxInt64
		maxTS    int64
		recCount int
	)

	flush := func() error {
		if !haveCur {
			return nil
		}
		ts := logparse.Timestamp(cur)
		if ts == 0 {
			ts = lastTS // carry forward for lines without a timestamp
		}
		lastTS = ts
		if ts != 0 {
			minTS = min(minTS, ts)
			maxTS = max(maxTS, ts)
		}
		c := d.Add(logparse.Mask(logparse.Tokens(cur)))
		recCount++
		s := stats[c.ID]
		if s == nil {
			s = &cstat{firstTS: ts, firstRec: recCount}
			stats[c.ID] = s
		}
		s.count++
		s.lastTS, s.lastRec = ts, recCount
		if _, err := ins.Exec(recCount, c.ID, curOff, curLen, ts); err != nil {
			return err
		}
		if recCount%200000 == 0 { // keep transactions bounded
			if err := tx.Commit(); err != nil {
				return err
			}
			if tx, err = db.Begin(); err != nil {
				return err
			}
			if ins, err = tx.Prepare("INSERT INTO records(rec,cluster,offset,len,ts) VALUES(?,?,?,?,?)"); err != nil {
				return err
			}
		}
		return nil
	}

	for {
		b, rerr := r.ReadBytes('\n')
		if len(b) > 0 {
			st.Lines++
			n := int64(len(b))
			line := strings.TrimRight(string(b), "\r\n")
			if haveCur && logparse.IsContinuation(line) {
				curLen += n
			} else {
				if err := flush(); err != nil {
					return st, err
				}
				cur, curOff, curLen, haveCur = line, offset, n, true
			}
			offset += n
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return st, rerr
		}
	}
	if err := flush(); err != nil {
		return st, err
	}
	if err := tx.Commit(); err != nil {
		return st, err
	}
	if minTS == math.MaxInt64 {
		minTS = 0
	}

	var tpls []Tmpl
	for _, c := range d.Clusters {
		s := stats[c.ID]
		tpls = append(tpls, Tmpl{ID: c.ID, Text: c.Template(), Count: s.count, FirstTS: s.firstTS, LastTS: s.lastTS, FirstRec: s.firstRec, LastRec: s.lastRec})
	}
	meta := map[string]string{
		"log_path": logPath, "format": "lines", "bytes": fmt.Sprint(offset), "lines": fmt.Sprint(st.Lines),
		"records": fmt.Sprint(recCount), "templates": fmt.Sprint(len(d.Clusters)),
		"min_ts": fmt.Sprint(minTS), "max_ts": fmt.Sprint(maxTS),
		"drain": fmt.Sprintf("depth=%d sim=%.2f maxChildren=%d", o.Depth, o.SimTh, o.MaxChildren),
	}
	if err := finish(db, tpls, recCount, minTS, maxTS, meta); err != nil {
		return st, err
	}
	if st.Regex, err = buildRegexes(db, f, 200, o.RegexConfig); err != nil {
		return st, fmt.Errorf("regexes: %w", err)
	}
	st.Records, st.Templates, st.Bytes, st.Elapsed = recCount, len(d.Clusters), offset, time.Since(start)
	return st, nil
}

// Tmpl is one template's totals, written by finish.
type Tmpl struct {
	ID                int
	Text              string
	Count             int
	FirstTS, LastTS   int64
	FirstRec, LastRec int
}

// finish indexes the records table, scores templates (severity, rarity,
// burstiness, novelty) and writes templates and meta.
func finish(db *sql.DB, tpls []Tmpl, recCount int, minTS, maxTS int64, meta map[string]string) error {
	if _, err := db.Exec("CREATE INDEX rec_cluster ON records(cluster, rec); CREATE INDEX rec_ts ON records(ts)"); err != nil {
		return err
	}
	span := maxTS - minTS
	bucket := max(int64(60), span/200)
	nBuckets := float64(span/bucket + 1)
	peak := map[int]int{}
	rows, err := db.Query(`SELECT cluster, MAX(n) FROM (SELECT cluster, (ts-?)/? b, COUNT(*) n FROM records GROUP BY cluster, b) GROUP BY cluster`, minTS, bucket)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, n int
		if err := rows.Scan(&id, &n); err != nil {
			return err
		}
		peak[id] = n
	}
	rows.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	tins, err := tx.Prepare("INSERT INTO templates(id,template,count,first_ts,last_ts,first_rec,last_rec,score,why) VALUES(?,?,?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	for _, t := range tpls {
		score, why := Score(t.Text, t.Count, recCount, peak[t.ID], nBuckets, t.FirstTS, minTS, span)
		if _, err := tins.Exec(t.ID, t.Text, t.Count, t.FirstTS, t.LastTS, t.FirstRec, t.LastRec, score, why); err != nil {
			return err
		}
	}
	for k, v := range meta {
		if _, err := tx.Exec("INSERT INTO meta VALUES(?,?)", k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RegexStats summarises the regex step.
type RegexStats struct{ Config, Inferred, Fallback, ConfigFailed int }

// buildRegexes gives every template a regex and checks it against ALL of the
// template's lines:
//   - a manual/claude entry in the config is used as-is if it still matches every line;
//   - otherwise the regex is inferred from up to n sample lines;
//   - slots whose inferred type rejects real values are widened to \S+ (fallback),
//     so every line still matches; fix-regex can later ask Claude for a precise one.
//
// Every result is written back to the config file.
func buildRegexes(db *sql.DB, f *os.File, n int, cfgPath string) (RegexStats, error) {
	var rs RegexStats
	cfg, err := regexcfg.Load(cfgPath)
	if err != nil {
		return rs, err
	}
	type tpl struct {
		id, count int
		text      string
	}
	var tpls []tpl
	rows, err := db.Query("SELECT id, count, template FROM templates")
	if err != nil {
		return rs, err
	}
	for rows.Next() {
		var t tpl
		rows.Scan(&t.id, &t.count, &t.text)
		tpls = append(tpls, t)
	}
	rows.Close()

	type upd struct {
		id                int
		re, slots, status string
		match             float64
		missed            []string
	}
	var ups []upd
	for _, t := range tpls {
		if e := cfg.Get(t.text); e.Pinned() {
			if c, err := regexp.Compile(e.Regex); err == nil {
				r, err := regexcfg.Verify(db, f, t.id, c, 0)
				if err != nil {
					return rs, err
				}
				if r.Matched == r.Lines {
					e.Lines, e.Matched = r.Lines, r.Matched
					ups = append(ups, upd{id: t.id, re: e.Regex, slots: e.Slots, status: e.Source, match: 1})
					rs.Config++
					continue
				}
			}
			rs.ConfigFailed++ // keep the entry, but infer for this run
		}
		lines, err := regexcfg.Samples(db, f, t.id, t.count, n)
		if err != nil {
			return rs, err
		}
		tmpl := strings.Split(t.text, " ")
		var toks [][]string
		for _, l := range lines {
			toks = append(toks, logparse.Tokens(l))
		}
		re, slots := regexgen.Build(tmpl, toks)
		r, err := regexcfg.Verify(db, f, t.id, regexp.MustCompile(re), 1000)
		if err != nil {
			return rs, err
		}
		source := regexcfg.SourceInferred
		var examples []string
		if r.Matched < r.Lines {
			var missed [][]string
			for _, l := range r.Missed {
				missed = append(missed, logparse.Tokens(l))
			}
			slots, _ = regexgen.Widen(slots, len(tmpl), missed)
			examples = r.Missed[:min(10, len(r.Missed))]
			re = regexgen.Assemble(tmpl, slots)
			if r, err = regexcfg.Verify(db, f, t.id, regexp.MustCompile(re), 0); err != nil {
				return rs, err
			}
			source = regexcfg.SourceFallback
			rs.Fallback++
		} else {
			rs.Inferred++
		}
		desc := regexgen.Describe(slots)
		u := upd{id: t.id, re: re, slots: desc, status: source, match: float64(r.Matched) / float64(max(1, r.Lines))}
		u.missed = examples
		ups = append(ups, u)
		if old := cfg.Get(t.text); !old.Pinned() {
			cfg.Put(&regexcfg.Entry{Template: t.text, Regex: re, Slots: desc, Source: source, Lines: r.Lines, Matched: r.Matched})
		}
	}

	tx, err := db.Begin()
	if err != nil {
		return rs, err
	}
	st, err := tx.Prepare("UPDATE templates SET regex=?, slots=?, regex_match=?, regex_source=? WHERE id=?")
	if err != nil {
		return rs, err
	}
	for _, u := range ups {
		if _, err := st.Exec(u.re, u.slots, u.match, u.status, u.id); err != nil {
			return rs, err
		}
		for _, l := range u.missed {
			if _, err := tx.Exec("INSERT INTO regex_misses VALUES(?,?)", u.id, l); err != nil {
				return rs, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return rs, err
	}
	return rs, cfg.Save(cfgPath)
}

var severity = []struct {
	w     int
	words []string
}{
	{3, []string{"fatal", "panic", "failure", "severe", "critical", "corrupt", "abort", "killed", "segfault", "machine check", "halt"}},
	{2, []string{"error", "exception", "fail", "timeout", "timed out", "refused", "denied", "unable", "cannot", "can't", "lost", "unreachable", "severed", "not found", "no such"}},
	{1, []string{"warn", "retry", "degraded", "invalid", "unexpected", "interrupt"}},
}

// Score ranks how interesting a template is when we don't know what to look for:
// severity words, rarity, burstiness and late first appearance.
func Score(tmpl string, count, total, peak int, nBuckets float64, firstTS, minTS, span int64) (float64, string) {
	low := strings.ToLower(tmpl)
	sev := 0
	for _, s := range severity {
		for _, w := range s.words {
			if strings.Contains(low, w) && s.w > sev {
				sev = s.w
			}
		}
	}
	rarity := math.Log10(float64(total) / float64(count))
	burst := 0.0
	if count >= 20 && peak > 0 {
		burst = math.Min(2, math.Log2(float64(peak)*nBuckets/float64(count))/3)
		burst = math.Max(0, burst)
	}
	novelty := 0.0
	if span > 0 && float64(firstTS-minTS) > 0.2*float64(span) {
		novelty = 0.5
	}
	score := 2*float64(sev) + rarity + burst + novelty
	why := fmt.Sprintf("sev=%d rare=%.1f burst=%.1f new=%.1f", sev, rarity, burst, novelty)
	return math.Round(score*100) / 100, why
}
