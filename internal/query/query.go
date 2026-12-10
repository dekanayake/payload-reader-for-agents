// Package query implements the drill-down tools an agent uses on an index.
// Every tool returns compact plain text (cheaper in tokens than JSON) and is
// capped at MaxOut characters.
package query

import (
	"bufio"
	"database/sql"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dekanayake/payload-reader-for-agents/internal/drain"
	"github.com/dekanayake/payload-reader-for-agents/internal/index"
	"github.com/dekanayake/payload-reader-for-agents/internal/logparse"
)

// MaxOut caps every tool result.
const MaxOut = 12000

// FullMapMax: overview includes every template when there are at most this many.
const FullMapMax = 300

// MaxLine caps each raw line shown.
const MaxLine = 400

// Engine answers tool calls from an index + the raw log.
type Engine struct {
	db           *sql.DB
	log          *os.File
	minTS, maxTS int64
	records      int
	meta         map[string]string
}

// Open loads the index; the raw log path comes from the index meta.
func Open(dbPath string) (*Engine, error) {
	db, err := index.Open(dbPath)
	if err != nil {
		return nil, err
	}
	e := &Engine{db: db, meta: map[string]string{}}
	rows, err := db.Query("SELECT key, value FROM meta")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		e.meta[k] = v
	}
	rows.Close()
	e.minTS, _ = strconv.ParseInt(e.meta["min_ts"], 10, 64)
	e.maxTS, _ = strconv.ParseInt(e.meta["max_ts"], 10, 64)
	e.records, _ = strconv.Atoi(e.meta["records"])
	if e.log, err = os.Open(e.meta["log_path"]); err != nil {
		return nil, err
	}
	return e, nil
}

// Meta returns one metadata value of the index (e.g. "log_path", "format").
func (e *Engine) Meta(key string) string { return e.meta[key] }

// Close releases the index and the log file.
func (e *Engine) Close() error {
	if e.log != nil {
		e.log.Close()
	}
	return e.db.Close()
}

func capOut(s string) string { return capN(s, MaxOut) }

func capN(s string, n int) string {
	if len(s) > n {
		return s[:n] + "\n[output truncated - narrow the request]"
	}
	return s
}

// Compact merges runs of wildcards: "<*> <*> <*>" -> "<*x3>". Saves tokens in listings.
func Compact(t string) string {
	toks := strings.Split(t, " ")
	var out []string
	for i := 0; i < len(toks); {
		j := i
		for j < len(toks) && toks[j] == drain.Wild {
			j++
		}
		switch {
		case j-i >= 2:
			out = append(out, fmt.Sprintf("<*x%d>", j-i))
			i = j
		default:
			out = append(out, toks[i])
			i++
		}
	}
	return strings.Join(out, " ")
}

// short renders a timestamp as MM-DD hh:mm.
func short(ts int64) string {
	if ts == 0 {
		return "?"
	}
	return logparse.FormatTS(ts)[5:16]
}

func clip(s string, n int) string {
	s = strings.TrimRight(s, "\n")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func (e *Engine) readRec(off, n int64) string {
	n = max(0, min(n, 4096)) // a damaged index must not crash a tool
	buf := make([]byte, n)
	k, _ := e.log.ReadAt(buf, off)
	return string(buf[:k])
}

func parseTime(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	if ts := logparse.Timestamp(s); ts != 0 {
		return ts, nil
	}
	return 0, fmt.Errorf("cannot parse time %q (use 'YYYY-MM-DD HH:MM:SS' UTC or unix seconds)", s)
}

func (e *Engine) tsRange(from, to string) (int64, int64, error) {
	f, err := parseTime(from)
	if err != nil {
		return 0, 0, err
	}
	t, err := parseTime(to)
	if err != nil {
		return 0, 0, err
	}
	if f == 0 {
		f = e.minTS
	}
	if t == 0 {
		t = e.maxTS
	}
	return f, t, nil
}

// ---------------------------------------------------------------- overview

type OverviewIn struct{}

func (e *Engine) Overview(OverviewIn) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "log: %s bytes, %s lines, %s records, %s templates\n",
		e.meta["bytes"], e.meta["lines"], e.meta["records"], e.meta["templates"])
	fmt.Fprintf(&b, "time: %s .. %s UTC\n", logparse.FormatTS(e.minTS), logparse.FormatTS(e.maxTS))
	fmt.Fprintf(&b, "miner: drain %s; variable tokens shown as <*>\n", e.meta["drain"])
	var sing, small int
	e.db.QueryRow("SELECT SUM(count=1), SUM(count<=10) FROM templates").Scan(&sing, &small)
	fmt.Fprintf(&b, "templates seen once: %d, seen <=10 times: %d\n", sing, small)
	var nT int
	e.db.QueryRow("SELECT COUNT(*) FROM templates").Scan(&nT)
	if nT <= FullMapMax {
		// small enough: the whole map is the best first view, and costs only a few thousand tokens
		fmt.Fprintf(&b, "all %d templates, most interesting first:\n", nT)
		all, err := e.ListTemplates(ListIn{Limit: nT})
		if err != nil {
			return "", err
		}
		b.WriteString(all)
		return b.String(), nil
	}
	fmt.Fprintf(&b, "%d templates: too many to show at once; page through list_templates (sort=score, sort=rare, contains=)\n", nT)
	b.WriteString("top 10 by volume:\n")
	rows, err := e.db.Query("SELECT id, count, template FROM templates ORDER BY count DESC LIMIT 10")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var id, c int
		var t string
		rows.Scan(&id, &c, &t)
		fmt.Fprintf(&b, "  T%d x%d  %s\n", id, c, clip(Compact(t), 160))
	}
	return b.String(), nil
}

// ---------------------------------------------------------- list_templates

type ListIn struct {
	Sort     string `json:"sort,omitempty" jsonschema:"score (default: interestingness = severity words + rarity + burstiness + late first appearance), count, rare, first_seen"`
	Limit    int    `json:"limit,omitempty" jsonschema:"max rows, default 40, max 400"`
	Offset   int    `json:"offset,omitempty" jsonschema:"rows to skip, for paging"`
	Contains string `json:"contains,omitempty" jsonschema:"only templates containing this text (case-insensitive)"`
}

func (e *Engine) ListTemplates(in ListIn) (string, error) {
	order := map[string]string{
		"": "score DESC", "score": "score DESC", "count": "count DESC",
		"rare": "count ASC, score DESC", "first_seen": "first_ts ASC",
	}[in.Sort]
	if order == "" {
		return "", fmt.Errorf("unknown sort %q", in.Sort)
	}
	if in.Limit <= 0 {
		in.Limit = 40
	}
	in.Limit = min(in.Limit, 400)
	q := "SELECT id, count, first_ts, last_ts, score, template FROM templates"
	args := []any{}
	if in.Contains != "" {
		q += " WHERE lower(template) LIKE ?"
		args = append(args, "%"+strings.ToLower(in.Contains)+"%")
	}
	q += " ORDER BY " + order + " LIMIT ? OFFSET ?"
	args = append(args, in.Limit, in.Offset)
	rows, err := e.db.Query(q, args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	b.WriteString("id | count | first..last (UTC, MM-DD hh:mm) | score | template  (<*x5> = 5 variable tokens in a row)\n")
	for rows.Next() {
		var id, c int
		var f, l int64
		var s float64
		var t string
		rows.Scan(&id, &c, &f, &l, &s, &t)
		fmt.Fprintf(&b, "T%d|%d|%s..%s|%.1f|%s\n", id, c, short(f), short(l), s, clip(Compact(t), 200))
	}
	return capN(b.String(), 40000), nil
}

// ------------------------------------------------------------- get_samples

type SamplesIn struct {
	ID     int      `json:"id" jsonschema:"template id (the number after T)"`
	N      int      `json:"n,omitempty" jsonschema:"number of raw lines, default 3, max 50"`
	From   string   `json:"from,omitempty" jsonschema:"start time, 'YYYY-MM-DD HH:MM:SS' UTC"`
	To     string   `json:"to,omitempty" jsonschema:"end time"`
	Fields []string `json:"fields,omitempty" jsonschema:"JSON indexes only: field paths to show (default: kind fields + shallow scalar fields)"`
}

func (e *Engine) Samples(in SamplesIn) (string, error) {
	if in.N <= 0 {
		in.N = 3
	}
	in.N = min(in.N, 50)
	f, t, err := e.tsRange(in.From, in.To)
	if err != nil {
		return "", err
	}
	var total int
	e.db.QueryRow("SELECT COUNT(*) FROM records WHERE cluster=? AND ts BETWEEN ? AND ?", in.ID, f, t).Scan(&total)
	if total == 0 {
		return fmt.Sprintf("T%d: no records in range", in.ID), nil
	}
	var b strings.Builder
	k := min(in.N, total)
	fmt.Fprintf(&b, "T%d: %d records in range; %d evenly spread samples:\n", in.ID, total, k)
	for i := 0; i < k; i++ {
		pos := 0
		if k > 1 {
			pos = i * (total - 1) / (k - 1)
		}
		var rec int
		var off, n int64
		err := e.db.QueryRow("SELECT rec, offset, len FROM records WHERE cluster=? AND ts BETWEEN ? AND ? ORDER BY rec LIMIT 1 OFFSET ?", in.ID, f, t, pos).Scan(&rec, &off, &n)
		if err != nil {
			return "", err
		}
		if e.isJSON() {
			fmt.Fprintf(&b, "#%d %s\n", rec, e.compactJSON(e.readFull(off, n), in.Fields))
		} else {
			fmt.Fprintf(&b, "#%d %s\n", rec, clip(e.readRec(off, n), MaxLine))
		}
	}
	return capOut(b.String()), nil
}

// ------------------------------------------------------------- get_context

type ContextIn struct {
	ID         int `json:"id" jsonschema:"template id"`
	Occurrence int `json:"occurrence,omitempty" jsonschema:"which occurrence: 0 = first (default), 1 = second, -1 = last"`
	Before     int `json:"before,omitempty" jsonschema:"records before, default 8, max 40"`
	After      int `json:"after,omitempty" jsonschema:"records after, default 4, max 40"`
}

func (e *Engine) Context(in ContextIn) (string, error) {
	if in.Before == 0 {
		in.Before = 8
	}
	if in.After == 0 {
		in.After = 4
	}
	in.Before, in.After = min(in.Before, 40), min(in.After, 40)
	q := "SELECT rec FROM records WHERE cluster=? ORDER BY rec ASC LIMIT 1 OFFSET ?"
	occ := in.Occurrence
	if occ < 0 {
		q = "SELECT rec FROM records WHERE cluster=? ORDER BY rec DESC LIMIT 1 OFFSET ?"
		occ = -occ - 1
	}
	var rec int
	if err := e.db.QueryRow(q, in.ID, occ).Scan(&rec); err != nil {
		return "", fmt.Errorf("T%d has no occurrence %d", in.ID, in.Occurrence)
	}
	rows, err := e.db.Query("SELECT rec, cluster, offset, len FROM records WHERE rec BETWEEN ? AND ? ORDER BY rec", rec-in.Before, rec+in.After)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var r, c int
		var off, n int64
		rows.Scan(&r, &c, &off, &n)
		mark := " "
		if r == rec {
			mark = ">"
		}
		line := clip(e.readRec(off, n), MaxLine)
		if e.isJSON() {
			line = clip(e.compactJSON(e.readFull(off, n), nil), MaxLine)
		}
		fmt.Fprintf(&b, "%s#%d [T%d] %s\n", mark, r, c, line)
	}
	return capOut(b.String()), nil
}

// ------------------------------------------------------------ param_values

type ParamsIn struct {
	ID     int `json:"id" jsonschema:"template id"`
	Top    int `json:"top,omitempty" jsonschema:"top values per <*> slot, default 8"`
	Sample int `json:"sample,omitempty" jsonschema:"records to scan, default 5000"`
}

func (e *Engine) ParamValues(in ParamsIn) (string, error) {
	if e.isJSON() {
		return "", fmt.Errorf("param_values is for text logs; for JSON use schema and field_values")
	}
	if in.Top <= 0 {
		in.Top = 8
	}
	if in.Sample <= 0 {
		in.Sample = 5000
	}
	var tmpl string
	var count int
	if err := e.db.QueryRow("SELECT template, count FROM templates WHERE id=?", in.ID).Scan(&tmpl, &count); err != nil {
		return "", fmt.Errorf("no template T%d", in.ID)
	}
	tt := strings.Split(tmpl, " ")
	var slots []int
	for i, t := range tt {
		if t == drain.Wild {
			slots = append(slots, i)
		}
	}
	if len(slots) == 0 {
		return fmt.Sprintf("T%d has no variable slots", in.ID), nil
	}
	stride := max(1, count/in.Sample)
	// stride sampling over the cluster's records
	rows, err := e.db.Query("SELECT offset, len FROM records WHERE cluster=? ORDER BY rec", in.ID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	counts := make([]map[string]int, len(slots))
	for i := range counts {
		counts[i] = map[string]int{}
	}
	scanned, i := 0, 0
	for rows.Next() {
		var off, n int64
		rows.Scan(&off, &n)
		i++
		if (i-1)%stride != 0 {
			continue
		}
		line := e.readRec(off, n)
		if k := strings.IndexByte(line, '\n'); k >= 0 {
			line = line[:k]
		}
		toks := logparse.Tokens(line)
		if len(toks) != len(tt) {
			continue
		}
		scanned++
		for si, p := range slots {
			counts[si][toks[p]]++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "T%d: %s\nscanned %d of %d records\n", in.ID, clip(tmpl, 220), scanned, count)
	for si, p := range slots {
		type kv struct {
			k string
			v int
		}
		var all []kv
		for k, v := range counts[si] {
			all = append(all, kv{k, v})
		}
		sort.Slice(all, func(a, b int) bool { return all[a].v > all[b].v || (all[a].v == all[b].v && all[a].k < all[b].k) })
		prev := "^"
		if p > 0 {
			prev = tt[p-1]
		}
		fmt.Fprintf(&b, "slot %d (token %d, after %q): %d distinct:", si, p, prev, len(all))
		for j, x := range all {
			if j >= in.Top {
				b.WriteString(" …")
				break
			}
			fmt.Fprintf(&b, " %s=%d", clip(x.k, 60), x.v)
		}
		b.WriteString("\n")
	}
	return capOut(b.String()), nil
}

// ---------------------------------------------------------------- timeline

type TimelineIn struct {
	IDs     []int  `json:"ids" jsonschema:"template ids to chart (max 8)"`
	Buckets int    `json:"buckets,omitempty" jsonschema:"number of time buckets, default 30"`
	From    string `json:"from,omitempty" jsonschema:"start time"`
	To      string `json:"to,omitempty" jsonschema:"end time"`
}

func (e *Engine) Timeline(in TimelineIn) (string, error) {
	if len(in.IDs) == 0 {
		return "", fmt.Errorf("ids required")
	}
	if len(in.IDs) > 8 {
		in.IDs = in.IDs[:8]
	}
	if in.Buckets <= 0 {
		in.Buckets = 30
	}
	f, t, err := e.tsRange(in.From, in.To)
	if err != nil {
		return "", err
	}
	size := max(int64(1), (t-f)/int64(in.Buckets)+1)
	var b strings.Builder
	fmt.Fprintf(&b, "bucket = %ds; only non-empty buckets shown (bucket start UTC: count)\n", size)
	for _, id := range in.IDs {
		rows, err := e.db.Query("SELECT (ts-?)/?, COUNT(*) FROM records WHERE cluster=? AND ts BETWEEN ? AND ? GROUP BY 1 ORDER BY 1", f, size, id, f, t)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "T%d:", id)
		for rows.Next() {
			var k int64
			var n int
			rows.Scan(&k, &n)
			fmt.Fprintf(&b, " %s=%d", logparse.FormatTS(f+k*size), n)
		}
		rows.Close()
		b.WriteString("\n")
	}
	return capOut(b.String()), nil
}

// ------------------------------------------------------------ co_occurring

type CoIn struct {
	ID     int `json:"id" jsonschema:"template id"`
	Window int `json:"window,omitempty" jsonschema:"seconds before/after each occurrence, default 60"`
	Top    int `json:"top,omitempty" jsonschema:"rows, default 15"`
}

// CoOccurring finds templates that show up near the given template's
// occurrences more often than their overall share would predict (lift).
func (e *Engine) CoOccurring(in CoIn) (string, error) {
	if in.Window <= 0 {
		in.Window = 60
	}
	if in.Top <= 0 {
		in.Top = 15
	}
	var count int
	e.db.QueryRow("SELECT count FROM templates WHERE id=?", in.ID).Scan(&count)
	if count == 0 {
		return "", fmt.Errorf("no template T%d", in.ID)
	}
	// up to 100 occurrences, evenly spread
	stride := max(1, count/100)
	rows, err := e.db.Query("SELECT ts FROM records WHERE cluster=? ORDER BY rec", in.ID)
	if err != nil {
		return "", err
	}
	var tss []int64
	i := 0
	for rows.Next() {
		var ts int64
		rows.Scan(&ts)
		if i%stride == 0 {
			tss = append(tss, ts)
		}
		i++
	}
	rows.Close()
	support := map[int]int{}
	for _, ts := range tss {
		rs, err := e.db.Query("SELECT DISTINCT cluster FROM records WHERE ts BETWEEN ? AND ?", ts-int64(in.Window), ts+int64(in.Window))
		if err != nil {
			return "", err
		}
		for rs.Next() {
			var c int
			rs.Scan(&c)
			if c != in.ID {
				support[c]++
			}
		}
		rs.Close()
	}
	type row struct {
		id, sup, cnt int
		lift         float64
		t            string
	}
	var out []row
	for id, s := range support {
		var c int
		var t string
		e.db.QueryRow("SELECT count, template FROM templates WHERE id=?", id).Scan(&c, &t)
		base := float64(c) / float64(e.records)
		out = append(out, row{id, s, c, (float64(s) / float64(len(tss))) / max(base, 1e-9), t})
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].sup != out[b].sup {
			return out[a].sup > out[b].sup
		}
		return out[a].lift > out[b].lift
	})
	var b strings.Builder
	fmt.Fprintf(&b, "T%d: checked %d occurrences, window ±%ds. support = occurrences with the other template nearby\n", in.ID, len(tss), in.Window)
	for j, r := range out {
		if j >= in.Top {
			break
		}
		fmt.Fprintf(&b, "T%d support=%d/%d total=%d | %s\n", r.id, r.sup, len(tss), r.cnt, clip(r.t, 160))
	}
	return capOut(b.String()), nil
}

// -------------------------------------------------------------------- grep

type GrepIn struct {
	Pattern string `json:"pattern" jsonschema:"Go regular expression (RE2 syntax)"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max lines returned, default 20, max 100; total match count is always reported"`
	From    string `json:"from,omitempty" jsonschema:"start time (narrows the scanned byte range)"`
	To      string `json:"to,omitempty" jsonschema:"end time"`
}

func (e *Engine) Grep(in GrepIn) (string, error) {
	re, err := regexp.Compile(in.Pattern)
	if err != nil {
		return "", err
	}
	if in.Limit <= 0 {
		in.Limit = 20
	}
	in.Limit = min(in.Limit, 100)
	start, end := int64(0), int64(-1)
	if in.From != "" || in.To != "" {
		f, t, err := e.tsRange(in.From, in.To)
		if err != nil {
			return "", err
		}
		var s, en sql.NullInt64
		e.db.QueryRow("SELECT MIN(offset), MAX(offset+len) FROM records WHERE ts BETWEEN ? AND ?", f, t).Scan(&s, &en)
		if !s.Valid {
			return "no records in that time range", nil
		}
		start, end = s.Int64, en.Int64
	}
	var r io.Reader = io.NewSectionReader(e.log, start, 1<<62)
	if end >= 0 {
		r = io.NewSectionReader(e.log, start, end-start)
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	var b strings.Builder
	matches := 0
	for sc.Scan() {
		line := sc.Text()
		if re.MatchString(line) {
			matches++
			if matches <= in.Limit {
				b.WriteString(clip(line, MaxLine) + "\n")
			}
		}
	}
	if err := sc.Err(); err != nil {
		// e.g. a line over 16 MB: say so instead of returning a short count
		return capOut(fmt.Sprintf("%d matching lines before the scan stopped (%v); counts are incomplete (showing %d):\n%s", matches, err, min(matches, in.Limit), b.String())), nil
	}
	return capOut(fmt.Sprintf("%d matching lines (showing %d):\n%s", matches, min(matches, in.Limit), b.String())), nil
}

// ---------------------------------------------------------- template_regex

type RegexIn struct {
	ID int `json:"id" jsonschema:"template id"`
}

func (e *Engine) loadRegex(id int) (tmpl, re, slots string, match float64, err error) {
	err = e.db.QueryRow("SELECT template, COALESCE(regex,''), COALESCE(slots,''), COALESCE(regex_match,0) FROM templates WHERE id=?", id).Scan(&tmpl, &re, &slots, &match)
	if err != nil {
		err = fmt.Errorf("no template T%d", id)
	} else if re == "" {
		err = fmt.Errorf("T%d has no regex (re-index with this version)", id)
	}
	return
}

// TemplateRegex shows the generated regex, slot types and one parsed example.
func (e *Engine) TemplateRegex(in RegexIn) (string, error) {
	if e.isJSON() {
		return "", fmt.Errorf("JSON indexes have no regexes; use schema, field_values, or extract with field paths")
	}
	tmpl, re, slots, match, err := e.loadRegex(in.ID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "T%d: %s\nregex: %s\nslots: %s\nmatches %.0f%% of sampled lines\n", in.ID, clip(Compact(tmpl), 200), re, slots, match*100)
	var off, n int64
	if e.db.QueryRow("SELECT offset, len FROM records WHERE cluster=? ORDER BY rec LIMIT 1", in.ID).Scan(&off, &n) == nil {
		line := firstLine(e.readRec(off, n))
		fmt.Fprintf(&b, "example: %s\n", clip(line, MaxLine))
		if c, err := regexp.Compile(re); err == nil {
			if m := c.FindStringSubmatch(line); m != nil {
				b.WriteString("parsed:")
				for i, name := range c.SubexpNames() {
					if name != "" {
						fmt.Fprintf(&b, " %s=%s", name, m[i])
					}
				}
				b.WriteString("\n")
			}
		}
	}
	return b.String(), nil
}

func firstLine(s string) string {
	if k := strings.IndexByte(s, '\n'); k >= 0 {
		s = s[:k]
	}
	return strings.TrimRight(s, "\r")
}

// ----------------------------------------------------------------- extract

type ExtractIn struct {
	ID     int      `json:"id" jsonschema:"template id"`
	Fields []string `json:"fields,omitempty" jsonschema:"slot names to return, e.g. [\"s2\",\"s6\"]; default all (see template_regex for what each slot is)"`
	N      int      `json:"n,omitempty" jsonschema:"rows, default 20, max 200"`
	From   string   `json:"from,omitempty" jsonschema:"start time"`
	To     string   `json:"to,omitempty" jsonschema:"end time"`
}

// Extract applies the template's regex to its lines and returns the captured
// values as a tab-separated table: structured fields instead of raw text.
func (e *Engine) Extract(in ExtractIn) (string, error) {
	if e.isJSON() {
		return e.extractJSON(in)
	}
	_, re, _, _, err := e.loadRegex(in.ID)
	if err != nil {
		return "", err
	}
	c, err := regexp.Compile(re)
	if err != nil {
		return "", err
	}
	if in.N <= 0 {
		in.N = 20
	}
	in.N = min(in.N, 200)
	f, t, err := e.tsRange(in.From, in.To)
	if err != nil {
		return "", err
	}
	names := c.SubexpNames()
	var cols []int
	want := map[string]bool{}
	for _, x := range in.Fields {
		want[x] = true
	}
	for i, nm := range names {
		if nm != "" && (len(want) == 0 || want[nm]) {
			cols = append(cols, i)
		}
	}
	rows, err := e.db.Query("SELECT rec, offset, len FROM records WHERE cluster=? AND ts BETWEEN ? AND ? ORDER BY rec LIMIT ?", in.ID, f, t, in.N)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	b.WriteString("rec")
	for _, i := range cols {
		b.WriteString("\t" + names[i])
	}
	b.WriteString("\n")
	miss := 0
	for rows.Next() {
		var rec int
		var off, n int64
		rows.Scan(&rec, &off, &n)
		m := c.FindStringSubmatch(firstLine(e.readRec(off, n)))
		if m == nil {
			miss++
			continue
		}
		fmt.Fprintf(&b, "#%d", rec)
		for _, i := range cols {
			b.WriteString("\t" + clip(m[i], 80))
		}
		b.WriteString("\n")
	}
	if miss > 0 {
		fmt.Fprintf(&b, "(%d lines did not match the regex)\n", miss)
	}
	return capOut(b.String()), nil
}
