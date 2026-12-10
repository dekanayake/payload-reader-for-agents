package mcpserver

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dekanayake/payload-reader-for-agents/internal/index"
	"github.com/dekanayake/payload-reader-for-agents/internal/query"
)

// Session is the index the query tools work on, which the agent can change
// with index_file and open_index while the server runs.
type Session struct {
	IndexDir string   // where index_file stores indexes
	Allow    []string // if set, only files under these folders may be indexed or opened

	mu      sync.RWMutex // guards e and db; query tools hold it for reading
	e       *query.Engine
	db      string
	buildMu sync.Mutex // one index build at a time
}

// DefaultIndexDir is <user cache dir>/datamap/indexes.
func DefaultIndexDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "datamap", "indexes")
}

// NewSession returns a session with no index open. allow entries are folders;
// they are made absolute and symlinks in them are resolved.
func NewSession(indexDir string, allow []string) (*Session, error) {
	s := &Session{IndexDir: indexDir}
	for _, a := range allow {
		if a = strings.TrimSpace(a); a == "" {
			continue
		}
		r, err := resolve(a)
		if err != nil {
			return nil, fmt.Errorf("-allow %s: %w", a, err)
		}
		s.Allow = append(s.Allow, r)
	}
	return s, nil
}

// WithEngine wraps an already open engine (for the CLI).
func WithEngine(e *query.Engine) *Session { return &Session{IndexDir: DefaultIndexDir(), e: e} }

// Open makes dbPath the current index. It checks Allow against the file the
// index was built from, because the tools read that file.
func (s *Session) Open(dbPath string) error {
	e, err := query.Open(dbPath)
	if err != nil {
		return fmt.Errorf("open index %s: %w", dbPath, err)
	}
	if _, err := s.allowed(e.Meta("log_path")); err != nil {
		e.Close()
		return fmt.Errorf("index %s was built from %s: %w", dbPath, e.Meta("log_path"), err)
	}
	s.mu.Lock()
	old := s.e
	s.e, s.db = e, dbPath
	s.mu.Unlock()
	if old != nil {
		old.Close()
	}
	return nil
}

// Close closes the current index.
func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.e != nil {
		s.e.Close()
		s.e = nil
	}
}

var errNoIndex = errors.New("no index is open: call index_file with the path of the log or data file first (or open_index for an existing index; list_indexes shows them)")

// with runs fn on the current engine, holding it open for the call.
func (s *Session) with(fn func(*query.Engine) (string, error)) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.e == nil {
		return "", errNoIndex
	}
	return fn(s.e)
}

// resolve makes p absolute (expanding a leading ~/) and resolves symlinks.
func resolve(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// allowed resolves p and checks it against Allow.
func (s *Session) allowed(p string) (string, error) {
	r, err := resolve(p)
	if err != nil {
		return "", err
	}
	if len(s.Allow) == 0 {
		return r, nil
	}
	for _, root := range s.Allow {
		rel, err := filepath.Rel(root, r)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return r, nil
		}
	}
	return "", fmt.Errorf("%s is outside the folders this server may read (-allow %s)", r, strings.Join(s.Allow, ","))
}

// paths returns where index_file keeps the index and regex config for a file:
// <IndexDir>/<file name>-<hash of its full path>.db
func (s *Session) paths(log string) (db, regexCfg string) {
	sum := sha256.Sum256([]byte(log))
	base := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '_'
	}, filepath.Base(log))
	if len(base) > 40 {
		base = base[:40]
	}
	stem := filepath.Join(s.IndexDir, base+"-"+hex.EncodeToString(sum[:6]))
	return stem + ".db", stem + ".regex.json"
}

// readMeta reads an index's meta table, or nil if it isn't an index.
func readMeta(dbPath string) map[string]string {
	if _, err := os.Stat(dbPath); err != nil {
		return nil
	}
	db, err := index.Open(dbPath)
	if err != nil {
		return nil
	}
	defer db.Close()
	rows, err := db.Query("SELECT key, value FROM meta")
	if err != nil {
		return nil
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var k string
		var v sql.NullString
		if rows.Scan(&k, &v) == nil {
			m[k] = v.String
		}
	}
	return m
}

// IndexFileIn is the input of index_file.
type IndexFileIn struct {
	Path      string `json:"path" jsonschema:"the log or data file to index: an absolute path is best; ~/ is expanded"`
	Format    string `json:"format,omitempty" jsonschema:"auto (default: detected from the first lines), lines (text log), jsonl (one JSON object per line), swift-mt, typeb"`
	BaseMonth string `json:"base_month,omitempty" jsonschema:"typeb only: YYYY-MM for its day-hour-minute timestamps (default: current month)"`
	Rebuild   bool   `json:"rebuild,omitempty" jsonschema:"index again even if the file has not changed since the last index"`
}

// IndexFile indexes a file (or reuses a fresh index of it), makes it the
// current index and returns its overview.
func (s *Session) IndexFile(in IndexFileIn) (string, error) {
	if strings.TrimSpace(in.Path) == "" {
		return "", errors.New("path is required")
	}
	log, err := s.allowed(in.Path)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(log)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", log)
	}
	var month time.Time
	if in.BaseMonth != "" {
		if month, err = time.Parse("2006-01", in.BaseMonth); err != nil {
			return "", fmt.Errorf("base_month must be YYYY-MM: %w", err)
		}
	}
	if err := os.MkdirAll(s.IndexDir, 0o700); err != nil { // indexes hold data from the file
		return "", err
	}
	db, cfg := s.paths(log)

	s.buildMu.Lock()
	defer s.buildMu.Unlock()
	head := ""
	m := readMeta(db)
	dbInfo, _ := os.Stat(db)
	wantFormat := in.Format
	if wantFormat == "" {
		wantFormat = "auto"
	}
	fresh := m != nil && dbInfo != nil && !in.Rebuild &&
		m["log_path"] == log && m["bytes"] == fmt.Sprint(fi.Size()) && !dbInfo.ModTime().Before(fi.ModTime()) &&
		(wantFormat == "auto" || wantFormat == m["format"] || (m["format"] == "" && wantFormat == "lines"))
	if fresh {
		head = fmt.Sprintf("reused the index of %s (file unchanged since it was indexed; rebuild=true to index again)\n", log)
	} else {
		st, format, err := index.BuildAny(log, db, index.AnyOptions{Format: in.Format, BaseMonth: month, RegexConfig: cfg})
		if err != nil {
			return "", fmt.Errorf("index %s: %w", log, err)
		}
		head = fmt.Sprintf("indexed %s as %s: %d bytes, %d records -> %d templates in %s\n",
			log, format, st.Bytes, st.Records, st.Templates, st.Elapsed.Round(time.Millisecond))
	}
	if err := s.Open(db); err != nil {
		return "", err
	}
	ov, err := s.with(func(e *query.Engine) (string, error) { return e.Overview(query.OverviewIn{}) })
	return head + "index: " + db + "\n\n" + ov, err
}

// OpenIndexIn is the input of open_index.
type OpenIndexIn struct {
	DB string `json:"db" jsonschema:"path of an index (.db) from list_indexes or index_file"`
}

// OpenIndex switches to an existing index and returns its overview.
func (s *Session) OpenIndex(in OpenIndexIn) (string, error) {
	if !strings.HasSuffix(in.DB, ".db") {
		return "", errors.New("db must be a .db index file (see list_indexes)")
	}
	db, err := resolve(in.DB)
	if err != nil {
		return "", err
	}
	if readMeta(db) == nil {
		return "", fmt.Errorf("%s is not a datamap index", db)
	}
	if err := s.Open(db); err != nil {
		return "", err
	}
	ov, err := s.with(func(e *query.Engine) (string, error) { return e.Overview(query.OverviewIn{}) })
	return "opened " + db + "\n\n" + ov, err
}

// ListIndexesIn is the (empty) input of list_indexes.
type ListIndexesIn struct{}

// ListIndexes lists the indexes in IndexDir and marks the open one.
func (s *Session) ListIndexes(ListIndexesIn) (string, error) {
	files, _ := filepath.Glob(filepath.Join(s.IndexDir, "*.db"))
	s.mu.RLock()
	cur := s.db
	s.mu.RUnlock()
	if cur != "" && !strings.HasPrefix(cur, s.IndexDir+string(filepath.Separator)) {
		files = append(files, cur)
	}
	sort.Strings(files)
	var b strings.Builder
	fmt.Fprintf(&b, "indexes in %s (* = open):\n", s.IndexDir)
	n := 0
	for _, f := range files {
		m := readMeta(f)
		if m == nil {
			continue
		}
		n++
		mark := " "
		if f == cur {
			mark = "*"
		}
		format := m["format"]
		if format == "" {
			format = "lines"
		}
		fmt.Fprintf(&b, "%s %s | %s | %s records, %s templates | db: %s\n", mark, m["log_path"], format, m["records"], m["templates"], f)
	}
	if n == 0 {
		b.WriteString("(none yet: call index_file with a file path)\n")
	}
	return b.String(), nil
}
