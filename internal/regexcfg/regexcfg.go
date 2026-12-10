// Package regexcfg stores template regexes in a JSON config file and verifies
// a regex against every line of a template.
//
// Entries are keyed by the template text (not the numeric id, which can change
// between index runs), so a regex fixed once - by Claude or by hand - is reused
// the next time the same message shape appears, in this log or another one.
package regexcfg

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Sources, in priority order: manual, agent and claude entries are used
// as-is on the next index run; inferred and fallback entries are regenerated.
const (
	SourceManual   = "manual"   // written or edited by a person
	SourceAgent    = "agent"    // written by any AI agent via regex-set, verified on every line
	SourceClaude   = "claude"   // written by Claude via fix-regex, verified on every line
	SourceInferred = "inferred" // generated from sample values, matched every line
	SourceFallback = "fallback" // some slots widened to \S+ because the inferred type rejected real values
)

// Entry is one template's regex.
type Entry struct {
	Template string `json:"template"`
	Regex    string `json:"regex"`
	Slots    string `json:"slots"`
	Source   string `json:"source"`
	Model    string `json:"model,omitempty"`
	Lines    int    `json:"verified_lines"`
	Matched  int    `json:"verified_matched"`
	Updated  string `json:"updated"`
	Note     string `json:"note,omitempty"`
}

// Config is the whole file.
type Config struct {
	Version int      `json:"version"`
	Entries []*Entry `json:"templates"`
	byTmpl  map[string]*Entry
}

// Load reads a config; a missing file gives an empty config.
func Load(path string) (*Config, error) {
	c := &Config{Version: 1}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		c.index()
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, err
	}
	c.index()
	return c, nil
}

func (c *Config) index() {
	c.byTmpl = map[string]*Entry{}
	for _, e := range c.Entries {
		c.byTmpl[e.Template] = e
	}
}

// Get returns the entry for a template text, or nil.
func (c *Config) Get(tmpl string) *Entry { return c.byTmpl[tmpl] }

// Pinned reports whether an entry should be used instead of re-inferring.
func (e *Entry) Pinned() bool {
	return e != nil && IsPinnedSource(e.Source)
}

// IsPinnedSource reports whether a source is one a person or agent wrote,
// which regex-set may save and the next index run keeps.
func IsPinnedSource(s string) bool {
	return s == SourceManual || s == SourceAgent || s == SourceClaude
}

// Put adds or replaces an entry and stamps it.
func (c *Config) Put(e *Entry) {
	e.Updated = time.Now().UTC().Format(time.RFC3339)
	if old := c.byTmpl[e.Template]; old != nil {
		*old = *e
		return
	}
	c.Entries = append(c.Entries, e)
	c.byTmpl[e.Template] = e
}

// Save writes the config, sorted by template for stable diffs.
func (c *Config) Save(path string) error {
	sort.Slice(c.Entries, func(i, j int) bool { return c.Entries[i].Template < c.Entries[j].Template })
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// FirstLine returns the first line of a record.
func FirstLine(s string) string {
	if k := strings.IndexByte(s, '\n'); k >= 0 {
		s = s[:k]
	}
	return strings.TrimRight(s, "\r")
}

// ReadRecord reads one record's first line from the log.
func ReadRecord(f *os.File, off, n int64) string {
	buf := make([]byte, max(0, min(n, 4096)))
	k, _ := f.ReadAt(buf, off)
	return FirstLine(string(buf[:k]))
}

// Result of checking a regex against all lines of a template.
type Result struct {
	Lines, Matched int
	Missed         []string // up to maxMissed examples
}

// Verify matches re against every line of template id.
func Verify(db *sql.DB, f *os.File, id int, re *regexp.Regexp, maxMissed int) (Result, error) {
	var r Result
	rows, err := db.Query("SELECT offset, len FROM records WHERE cluster=? ORDER BY rec", id)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var off, n int64
		if err := rows.Scan(&off, &n); err != nil {
			return r, err
		}
		line := ReadRecord(f, off, n)
		r.Lines++
		if re.MatchString(line) {
			r.Matched++
		} else if len(r.Missed) < maxMissed {
			r.Missed = append(r.Missed, line)
		}
	}
	return r, rows.Err()
}

// Samples returns up to n lines of a template, evenly spread.
func Samples(db *sql.DB, f *os.File, id, count, n int) ([]string, error) {
	stride := max(1, count/n)
	rows, err := db.Query("SELECT offset, len FROM records WHERE cluster=? ORDER BY rec", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for i := 0; rows.Next(); i++ {
		var off, ln int64
		rows.Scan(&off, &ln)
		if i%stride == 0 && len(out) < n {
			out = append(out, ReadRecord(f, off, ln))
		}
	}
	return out, rows.Err()
}
