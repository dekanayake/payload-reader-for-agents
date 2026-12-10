package query

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/dekanayake/payload-reader-for-agents/internal/jsonshape"
	"github.com/dekanayake/payload-reader-for-agents/internal/textmsg"
)

// isJSON reports whether records are field-based (JSON lines or parsed text
// messages such as SWIFT MT / Type B) rather than free-text log lines.
func (e *Engine) isJSON() bool { f := e.meta["format"]; return f != "" && f != "lines" }

// flatten turns one stored record into fields, using the index's format.
func (e *Engine) flatten(text string) ([]jsonshape.Field, error) {
	if e.meta["format"] == "jsonl" {
		return jsonshape.Flatten([]byte(text))
	}
	f, ok := textmsg.Lookup(e.meta["format"], time.Time{})
	if !ok {
		return nil, fmt.Errorf("unknown format %q", e.meta["format"])
	}
	fields, _ := f.Parse(text)
	return fields, nil
}

// compactJSON renders a JSON record as path=value pairs. With fields given,
// only those paths; otherwise the kind fields plus shallow scalar fields,
// skipping URLs and empty values.
func (e *Engine) compactJSON(line string, fields []string) string {
	flat, err := e.flatten(line)
	if err != nil {
		return clip(line, MaxLine)
	}
	by := map[string]jsonshape.Field{}
	for _, f := range flat {
		if _, ok := by[f.Path]; !ok {
			by[f.Path] = f
		}
	}
	var keys []string
	if len(fields) > 0 {
		keys = fields
	} else {
		disc := map[string]bool{}
		for _, d := range strings.Fields(e.meta["discriminators"]) {
			disc[d] = true
			if _, ok := by[d]; ok {
				keys = append(keys, d)
			}
		}
		var rest []string
		for _, f := range flat {
			low := strings.ToLower(f.Path)
			if disc[f.Path] || strings.Count(f.Path, ".") > 2 || strings.HasSuffix(low, "url") ||
				f.Value == "" || f.Type == "obj" || f.Type == "null" || strings.Contains(low, "gravatar") {
				continue
			}
			rest = append(rest, f.Path)
		}
		sort.Slice(rest, func(i, j int) bool {
			di, dj := strings.Count(rest[i], "."), strings.Count(rest[j], ".")
			if di != dj {
				return di < dj
			}
			return rest[i] < rest[j]
		})
		keys = append(keys, rest...)
		if len(keys) > 24 {
			keys = keys[:24]
		}
	}
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteString(" ")
		}
		f, ok := by[k]
		switch {
		case !ok:
			fmt.Fprintf(&b, "%s=(missing)", k)
		case f.Type == "arr":
			fmt.Fprintf(&b, "%s=(%s items)", k, f.Value)
		case f.Type == "null":
			fmt.Fprintf(&b, "%s=null", k)
		default:
			v := strings.ReplaceAll(f.Value, "\n", "⏎")
			fmt.Fprintf(&b, "%s=%s", k, clip(v, 80))
		}
	}
	return b.String()
}

// ------------------------------------------------------------------ schema

type SchemaIn struct {
	ID     int    `json:"id" jsonschema:"template (shape) id"`
	Prefix string `json:"prefix,omitempty" jsonschema:"only paths starting with this, e.g. payload.pull_request"`
	Limit  int    `json:"limit,omitempty" jsonschema:"max paths, default 120"`
}

// Schema lists a JSON shape's field paths with type, presence and an example value.
func (e *Engine) Schema(in SchemaIn) (string, error) {
	if !e.isJSON() {
		return "", fmt.Errorf("schema is for JSON indexes; use template_regex for text logs")
	}
	if in.Limit <= 0 {
		in.Limit = 120
	}
	var tmpl string
	var count int
	if err := e.db.QueryRow("SELECT template, count FROM templates WHERE id=?", in.ID).Scan(&tmpl, &count); err != nil {
		return "", fmt.Errorf("no template T%d", in.ID)
	}
	rows, err := e.db.Query("SELECT path, type, present, example FROM json_fields WHERE template_id=? AND path LIKE ? ORDER BY path LIMIT ?", in.ID, in.Prefix+"%", in.Limit)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	fmt.Fprintf(&b, "T%d: %s\n%d records. path | type | present%% | example\n", in.ID, tmpl, count)
	for rows.Next() {
		var p, t, ex string
		var n int
		rows.Scan(&p, &t, &n, &ex)
		fmt.Fprintf(&b, "%s | %s | %d | %s\n", p, t, n*100/max(1, count), clip(ex, 60))
	}
	return capOut(b.String()), nil
}

// ------------------------------------------------------------ field_values

type FieldValuesIn struct {
	Path   string   `json:"path" jsonschema:"field path, e.g. repo.name or payload.pull_request.user.login (array items: payload.commits[].author.name, first item only)"`
	ID     int      `json:"id,omitempty" jsonschema:"template id; omit or 0 for ALL records"`
	Top    int      `json:"top,omitempty" jsonschema:"top values, default 15"`
	Sample int      `json:"sample,omitempty" jsonschema:"max records scanned, default 300000 (counts are exact when records <= sample)"`
	Where  []string `json:"where,omitempty" jsonschema:"only records matching ALL of these: path=value (exact), path~text (contains), path (field present), !path (field missing). e.g. [\"msgtype=MT103\"]"`
}

// matchWhere checks the where conditions against a record's fields.
func matchWhere(flat []jsonshape.Field, where []string) bool {
	if len(where) == 0 {
		return true
	}
	vals := map[string]string{}
	for _, f := range flat {
		if _, ok := vals[f.Path]; !ok {
			vals[f.Path] = f.Value
		}
	}
	for _, w := range where {
		w = strings.TrimSpace(w)
		switch {
		case strings.HasPrefix(w, "!"):
			if _, ok := vals[w[1:]]; ok {
				return false
			}
		case strings.Contains(w, "~"):
			k, v, _ := strings.Cut(w, "~")
			if !strings.Contains(vals[k], v) {
				return false
			}
		case strings.Contains(w, "="):
			k, v, _ := strings.Cut(w, "=")
			if got, ok := vals[k]; !ok || got != v {
				return false
			}
		default:
			if _, ok := vals[w]; !ok {
				return false
			}
		}
	}
	return true
}

// FieldValues counts the values of one field across a template or all records.
func (e *Engine) FieldValues(in FieldValuesIn) (string, error) {
	if !e.isJSON() {
		return "", fmt.Errorf("field_values is for JSON indexes; use param_values for text logs")
	}
	if in.Top <= 0 {
		in.Top = 15
	}
	if in.Sample <= 0 {
		in.Sample = 300000
	}
	q, args := "SELECT offset, len FROM records ORDER BY rec", []any{}
	total := e.records
	if in.ID > 0 {
		q, args = "SELECT offset, len FROM records WHERE cluster=? ORDER BY rec", []any{in.ID}
		e.db.QueryRow("SELECT count FROM templates WHERE id=?", in.ID).Scan(&total)
	}
	stride := max(1, total/in.Sample)
	rows, err := e.db.Query(q, args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	counts := map[string]int{}
	scanned, missing, matched, i := 0, 0, 0, 0
	for rows.Next() {
		var off, n int64
		rows.Scan(&off, &n)
		i++
		if (i-1)%stride != 0 {
			continue
		}
		scanned++
		flat, err := e.flatten(e.readFull(off, n))
		if err != nil || !matchWhere(flat, in.Where) {
			continue
		}
		matched++
		found := false
		for _, f := range flat {
			if f.Path == in.Path {
				v := f.Value
				switch f.Type {
				case "null":
					v = "null"
				case "arr":
					v = "(" + f.Value + " items)"
				}
				counts[clip(v, 100)]++
				found = true
				break
			}
		}
		if !found {
			missing++
		}
	}
	type kv struct {
		k string
		v int
	}
	var all []kv
	for k, v := range counts {
		all = append(all, kv{k, v})
	}
	sort.Slice(all, func(a, b int) bool { return all[a].v > all[b].v || (all[a].v == all[b].v && all[a].k < all[b].k) })
	scope := "all records"
	if in.ID > 0 {
		scope = fmt.Sprintf("T%d", in.ID)
	}
	exact := "exact"
	if stride > 1 {
		exact = fmt.Sprintf("sampled 1 in %d", stride)
	}
	var b strings.Builder
	if len(in.Where) > 0 {
		scope += fmt.Sprintf(" where %s (%d matched)", strings.Join(in.Where, " and "), matched)
	}
	repeated := 0
	for _, x := range all {
		if x.v > 1 {
			repeated++
		}
	}
	fmt.Fprintf(&b, "%s in %s: scanned %d records (%s); %d distinct values (%d of them occur more than once); field missing in %d\n", in.Path, scope, scanned, exact, len(all), repeated, missing)
	for j, x := range all {
		if j >= in.Top {
			fmt.Fprintf(&b, "… %d more values\n", len(all)-in.Top)
			break
		}
		fmt.Fprintf(&b, "%d  %s\n", x.v, x.k)
	}
	return capOut(b.String()), nil
}

// readFull reads a whole record (JSON records can be long).
func (e *Engine) readFull(off, n int64) string {
	n = max(0, min(n, 4<<20)) // a damaged index must not crash a tool
	buf := make([]byte, n)
	k, _ := e.log.ReadAt(buf, off)
	return strings.TrimRight(string(buf[:k]), "\r\n")
}

// extractJSON returns chosen field paths of a shape's records as a table.
func (e *Engine) extractJSON(in ExtractIn) (string, error) {
	if len(in.Fields) == 0 {
		return "", fmt.Errorf("fields required: JSON paths, see schema")
	}
	if in.N <= 0 {
		in.N = 20
	}
	in.N = min(in.N, 200)
	f, t, err := e.tsRange(in.From, in.To)
	if err != nil {
		return "", err
	}
	rows, err := e.db.Query("SELECT rec, offset, len FROM records WHERE cluster=? AND ts BETWEEN ? AND ? ORDER BY rec LIMIT ?", in.ID, f, t, in.N)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	b.WriteString("rec\t" + strings.Join(in.Fields, "\t") + "\n")
	for rows.Next() {
		var rec int
		var off, n int64
		rows.Scan(&rec, &off, &n)
		flat, err := e.flatten(e.readFull(off, n))
		if err != nil {
			continue
		}
		by := map[string]string{}
		for _, fl := range flat {
			if _, ok := by[fl.Path]; !ok {
				v := fl.Value
				if fl.Type == "null" {
					v = "null"
				}
				by[fl.Path] = strings.ReplaceAll(v, "\n", "⏎")
			}
		}
		fmt.Fprintf(&b, "#%d", rec)
		for _, p := range in.Fields {
			v, ok := by[p]
			if !ok {
				v = "(missing)"
			}
			b.WriteString("\t" + clip(v, 80))
		}
		b.WriteString("\n")
	}
	return capOut(b.String()), nil
}
