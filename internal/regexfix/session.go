package regexfix

// Commands for repairing regexes from an interactive session (the
// fix-log-regex skill): Todo prints what needs fixing, Set verifies a
// proposed regex against every line and saves it only if all lines match.

import (
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/dekanayake/payload-reader-for-agents/internal/regexcfg"
)

type env struct {
	db  *sql.DB
	f   *os.File
	cfg *regexcfg.Config
}

func open(dbPath, cfgPath string) (*env, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	var logPath string
	if err := db.QueryRow("SELECT value FROM meta WHERE key='log_path'").Scan(&logPath); err != nil {
		return nil, fmt.Errorf("not a datamap index: %w", err)
	}
	f, err := os.Open(logPath)
	if err != nil {
		return nil, err
	}
	cfg, err := regexcfg.Load(cfgPath)
	if err != nil {
		return nil, err
	}
	return &env{db, f, cfg}, nil
}

func (e *env) close() { e.f.Close(); e.db.Close() }

func groupNames(re *regexp.Regexp) []string {
	return slices.DeleteFunc(re.SubexpNames(), func(s string) bool { return s == "" })
}

// Todo describes every fallback template (or one id): everything needed to write a better regex.
func Todo(dbPath, cfgPath string, onlyID int) (string, error) {
	e, err := open(dbPath, cfgPath)
	if err != nil {
		return "", err
	}
	defer e.close()
	q := "SELECT id, count, template, regex, slots FROM templates WHERE regex_source='fallback' ORDER BY count DESC"
	args := []any{}
	if onlyID > 0 {
		q, args = "SELECT id, count, template, regex, slots FROM templates WHERE id=?", []any{onlyID}
	}
	rows, err := e.db.Query(q, args...)
	if err != nil {
		return "", err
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
	if len(todo) == 0 {
		return "No fallback templates: every template has a precise regex.\n", nil
	}
	var b strings.Builder
	for _, t := range todo {
		cur := regexp.MustCompile(t.regex)
		samples, err := regexcfg.Samples(e.db, e.f, t.id, t.count, 12)
		if err != nil {
			return "", err
		}
		samples = append(samples, variedLines(e.db, e.f, t.id, cur, 8)...)
		missed, err := storedMisses(e.db, t.id)
		if err != nil {
			return "", err
		}
		var fb []string
		for _, s := range strings.Fields(t.slotDesc) {
			if strings.Contains(s, "fallback") {
				fb = append(fb, strings.SplitN(s, "=", 2)[0])
			}
		}
		fmt.Fprintf(&b, "=== T%d (%d lines)\ntemplate: %s\nfallback slots (widened to \\S+): %s\nrequired groups, in order: %s\nslots: %s\ncurrent regex:\n%s\nlines that must match:\n%slines the inferred regex rejected:\n%s\n",
			t.id, t.count, t.text, strings.Join(fb, ", "), strings.Join(groupNames(cur), ", "), t.slotDesc, t.regex, numbered(samples), numbered(missed))
	}
	return b.String(), nil
}

// Set verifies regex against every line of template id and, if all match and
// the named groups are unchanged, saves it to the config and the index.
func Set(dbPath, cfgPath string, id int, regex, source, model string) (string, error) {
	if !regexcfg.IsPinnedSource(source) {
		return "", fmt.Errorf("-source %q: use agent (any AI agent), claude or manual", source)
	}
	e, err := open(dbPath, cfgPath)
	if err != nil {
		return "", err
	}
	defer e.close()
	var text, curRe, slotDesc string
	if err := e.db.QueryRow("SELECT template, regex, slots FROM templates WHERE id=?", id).Scan(&text, &curRe, &slotDesc); err != nil {
		return "", fmt.Errorf("no template T%d", id)
	}
	c, err := regexp.Compile(regex)
	if err != nil {
		return "", fmt.Errorf("REJECTED: does not compile in Go RE2: %v", err)
	}
	want := groupNames(regexp.MustCompile(curRe))
	if got := groupNames(c); !slices.Equal(got, want) {
		return "", fmt.Errorf("REJECTED: named groups %v, must be exactly %v in that order", got, want)
	}
	r, err := regexcfg.Verify(e.db, e.f, id, c, 5)
	if err != nil {
		return "", err
	}
	if r.Matched < r.Lines {
		return "", fmt.Errorf("REJECTED: matched %d of %d lines; nothing saved. Lines that did not match:\n%s", r.Matched, r.Lines, numbered(r.Missed))
	}
	var fb []string
	for _, s := range strings.Fields(slotDesc) {
		if strings.Contains(s, "fallback") {
			fb = append(fb, strings.SplitN(s, "=", 2)[0])
		}
	}
	slots := describe(slotDesc, fb)
	e.cfg.Put(&regexcfg.Entry{Template: text, Regex: regex, Slots: slots, Source: source, Model: model,
		Lines: r.Lines, Matched: r.Matched, Note: "set via regex-set; replaced fallback slots " + strings.Join(fb, ",")})
	if _, err := e.db.Exec("UPDATE templates SET regex=?, slots=?, regex_match=1, regex_source=? WHERE id=?", regex, slots, source, id); err != nil {
		return "", err
	}
	if err := e.cfg.Save(cfgPath); err != nil {
		return "", err
	}
	return fmt.Sprintf("ACCEPTED: T%d regex matched all %d lines; saved to %s (source=%s)", id, r.Lines, cfgPath, source), nil
}
