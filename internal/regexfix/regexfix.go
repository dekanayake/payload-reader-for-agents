// Package regexfix asks Claude to write a precise regex for templates whose
// inferred regex had to fall back to \S+ slots, verifies the answer against
// every line of the template, and stores accepted regexes in the config.
package regexfix

import (
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/dekanayake/payload-reader-for-agents/internal/bench"
	"github.com/dekanayake/payload-reader-for-agents/internal/regexcfg"
)

const system = `You write Go (RE2) regular expressions that parse log lines into fields.
RE2 has no lookarounds and no backreferences. Use (?P<name>...) for named groups.`

const prompt = `A log template was mined with Drain; <*> marks a variable token.
Template:
%s

The regex inferred from sample values was too strict, so these slots were widened to \S+ (match anything):
%s

Current regex:
%s

Lines of this template that MUST match (spread across the log):
%s
Lines that the original inferred regex did NOT match:
%s
Write one regex for this template that:
- matches every line above and other lines of the same kind;
- is anchored with ^ and $ and allows \s+ between tokens;
- has exactly these named groups, in this order, each capturing one variable: %s;
- makes every group as specific as the data shows (e.g. a node-id shape, a number, a word list)
  but general enough for unseen values of the same kind.
Reply with only the regex inside <regex></regex>.`

var tagRe = regexp.MustCompile(`(?s)<regex>\s*(.*?)\s*</regex>`)

// Report is the outcome for one template.
type Report struct {
	ID       int
	Accepted bool
	Regex    string
	Tries    int
	Usage    bench.Usage
	Reason   string
}

// Fix repairs fallback templates (or one id). maxTries counts Claude calls per template.
func Fix(dbPath, cfgPath, model string, onlyID, maxTemplates, maxTries int) ([]Report, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var logPath string
	if err := db.QueryRow("SELECT value FROM meta WHERE key='log_path'").Scan(&logPath); err != nil {
		return nil, err
	}
	f, err := os.Open(logPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, err := regexcfg.Load(cfgPath)
	if err != nil {
		return nil, err
	}

	q := "SELECT id, count, template, regex, slots FROM templates WHERE regex_source='fallback' ORDER BY count DESC"
	args := []any{}
	if onlyID > 0 {
		q = "SELECT id, count, template, regex, slots FROM templates WHERE id=?"
		args = append(args, onlyID)
	}
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	type tpl struct {
		id, count             int
		text, regex, slotDesc string
	}
	var todo []tpl
	for rows.Next() {
		var t tpl
		rows.Scan(&t.id, &t.count, &t.text, &t.regex, &t.slotDesc)
		todo = append(todo, t)
	}
	rows.Close()
	if maxTemplates > 0 && len(todo) > maxTemplates {
		todo = todo[:maxTemplates]
	}

	var out []Report
	for _, t := range todo {
		rep := Report{ID: t.id}
		cur := regexp.MustCompile(t.regex)
		want := slices.DeleteFunc(cur.SubexpNames(), func(s string) bool { return s == "" })
		samples, err := regexcfg.Samples(db, f, t.id, t.count, 12)
		if err != nil {
			return out, err
		}
		// lines with new value shapes in any slot, plus the lines the inferred regex rejected
		samples = append(samples, variedLines(db, f, t.id, cur, 8)...)
		missed, err := storedMisses(db, t.id)
		if err != nil {
			return out, err
		}

		var fallbackSlots []string
		for _, s := range strings.Fields(t.slotDesc) {
			if strings.Contains(s, "fallback") {
				fallbackSlots = append(fallbackSlots, strings.SplitN(s, "=", 2)[0])
			}
		}
		msg := fmt.Sprintf(prompt, t.text, strings.Join(fallbackSlots, ", "), t.regex,
			numbered(samples), numbered(missed), strings.Join(want, ", "))
		for rep.Tries < maxTries {
			rep.Tries++
			text, u, err := bench.Ask(model, system, msg)
			rep.Usage.Add(u)
			if err != nil {
				rep.Reason = err.Error()
				break
			}
			m := tagRe.FindStringSubmatch(text)
			if m == nil {
				rep.Reason = "no <regex> in answer"
				msg += "\n\nYour answer had no <regex></regex> tags. Reply with only the regex inside them."
				continue
			}
			cand := strings.TrimSpace(m[1])
			c, err := regexp.Compile(cand)
			if err != nil {
				rep.Reason = "does not compile: " + err.Error()
				msg += fmt.Sprintf("\n\nYour regex %s does not compile in Go RE2: %v. Fix it.", cand, err)
				continue
			}
			got := slices.DeleteFunc(c.SubexpNames(), func(s string) bool { return s == "" })
			if !slices.Equal(got, want) {
				rep.Reason = fmt.Sprintf("groups %v, want %v", got, want)
				msg += fmt.Sprintf("\n\nYour regex has groups %v; it must have exactly %v in that order.", got, want)
				continue
			}
			r, err := regexcfg.Verify(db, f, t.id, c, 5)
			if err != nil {
				return out, err
			}
			if r.Matched < r.Lines {
				rep.Reason = fmt.Sprintf("matched %d/%d lines", r.Matched, r.Lines)
				msg += fmt.Sprintf("\n\nYour regex %s matched only %d of %d lines. These did not match:\n%s\nFix it.", cand, r.Matched, r.Lines, numbered(r.Missed))
				continue
			}
			rep.Accepted, rep.Regex, rep.Reason = true, cand, fmt.Sprintf("matched all %d lines", r.Lines)
			slots := describe(t.slotDesc, fallbackSlots)
			cfg.Put(&regexcfg.Entry{Template: t.text, Regex: cand, Slots: slots, Source: regexcfg.SourceClaude,
				Model: model, Lines: r.Lines, Matched: r.Matched,
				Note: fmt.Sprintf("replaced fallback slots %s; %d Claude call(s), %d input + %d output tokens", strings.Join(fallbackSlots, ","), rep.Tries, rep.Usage.TotalInput(), rep.Usage.Output)})
			if _, err := db.Exec("UPDATE templates SET regex=?, slots=?, regex_match=1, regex_source='claude' WHERE id=?", cand, slots, t.id); err != nil {
				return out, err
			}
			break
		}
		out = append(out, rep)
	}
	return out, cfg.Save(cfgPath)
}

// storedMisses returns the lines the inferred regex rejected at index time.
func storedMisses(db *sql.DB, id int) ([]string, error) {
	rows, err := db.Query("SELECT line FROM regex_misses WHERE template_id=?", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var l string
		rows.Scan(&l)
		out = append(out, l)
	}
	return out, rows.Err()
}

// variedLines returns lines that differ in the widened slots, to show Claude the variety.
func variedLines(db *sql.DB, f *os.File, id int, re *regexp.Regexp, n int) []string {
	rows, err := db.Query("SELECT offset, len FROM records WHERE cluster=? ORDER BY rec", id)
	if err != nil {
		return nil
	}
	defer rows.Close()
	seen := map[string]bool{}
	var out []string
	for rows.Next() && len(out) < n {
		var off, ln int64
		rows.Scan(&off, &ln)
		line := regexcfg.ReadRecord(f, off, ln)
		m := re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		var key []string
		for i, name := range re.SubexpNames() {
			if name != "" {
				key = append(key, shapeKey(m[i]))
			}
		}
		k := strings.Join(key, "|")
		if !seen[k] {
			seen[k] = true
			out = append(out, line)
		}
	}
	return out
}

// shapeKey reduces a value to its character classes so lines with new shapes stand out.
func shapeKey(v string) string {
	var b strings.Builder
	var last byte
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= '0' && c <= '9':
			c = '9'
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			c = 'a'
		}
		if c != last {
			b.WriteByte(c)
		}
		last = c
	}
	return b.String()
}

func numbered(lines []string) string {
	var b strings.Builder
	for i, l := range lines {
		if len(l) > 400 {
			l = l[:400]
		}
		fmt.Fprintf(&b, "%d. %s\n", i+1, l)
	}
	if len(lines) == 0 {
		b.WriteString("(none)\n")
	}
	return b.String()
}

func describe(old string, fixed []string) string {
	parts := strings.Fields(old)
	for i, p := range parts {
		for _, s := range fixed {
			if strings.HasPrefix(p, s+"=") {
				parts[i] = strings.Replace(p, "any(fallback)", "claude", 1)
			}
		}
	}
	return strings.Join(parts, " ")
}
