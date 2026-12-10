// Package dbops: info, backup, restore, export and reset for a datamap index.
//
// The index is fully derived from the log file, so it can always be rebuilt
// with `datamap index`. The regex config (config/regex.json) is NOT derived: it
// holds regexes fixed by Claude or by hand, so backups include it.
package dbops

import (
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var tables = []string{"meta", "templates", "records", "regex_misses"}

func openExisting(dbPath string) (*sql.DB, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("index %s: %w", dbPath, err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM meta").Scan(&n); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s is not a datamap index: %w", dbPath, err)
	}
	return db, nil
}

// Info prints size, row counts and metadata.
func Info(dbPath string) (string, error) {
	db, err := openExisting(dbPath)
	if err != nil {
		return "", err
	}
	defer db.Close()
	st, _ := os.Stat(dbPath)
	var b strings.Builder
	fmt.Fprintf(&b, "index: %s (%.1f MB)\n", dbPath, float64(st.Size())/1e6)
	for _, t := range tables {
		var n int
		if db.QueryRow("SELECT COUNT(*) FROM "+t).Scan(&n) == nil {
			fmt.Fprintf(&b, "  %-13s %d rows\n", t, n)
		}
	}
	rows, err := db.Query("SELECT key, value FROM meta ORDER BY key")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		fmt.Fprintf(&b, "  meta %-9s %s\n", k, v)
	}
	rows2, err := db.Query("SELECT COALESCE(regex_source,'none'), COUNT(*) FROM templates GROUP BY 1")
	if err == nil {
		defer rows2.Close()
		b.WriteString("  regex sources:")
		for rows2.Next() {
			var s string
			var n int
			rows2.Scan(&s, &n)
			fmt.Fprintf(&b, " %s=%d", s, n)
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}

// Backup writes a consistent snapshot of the index (SQLite VACUUM INTO) and a
// copy of the regex config into dir, both stamped with the same time.
func Backup(dbPath, cfgPath, dir string) ([]string, error) {
	db, err := openExisting(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	stamp := time.Now().Format("20060102-150405")
	base := strings.TrimSuffix(filepath.Base(dbPath), filepath.Ext(dbPath))
	dbOut := filepath.Join(dir, fmt.Sprintf("%s-%s.db", base, stamp))
	if _, err := db.Exec("VACUUM INTO ?", dbOut); err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	out := []string{dbOut}
	if _, err := os.Stat(cfgPath); err == nil {
		cfgOut := filepath.Join(dir, fmt.Sprintf("regex-%s.json", stamp))
		if err := copyFile(cfgPath, cfgOut); err != nil {
			return out, err
		}
		out = append(out, cfgOut)
	}
	return out, nil
}

// Restore replaces the index with a backup (after checking it is a datamap
// index) and, if given, the regex config with a config backup.
func Restore(dbPath, fromDB, cfgPath, fromCfg string) error {
	src, err := openExisting(fromDB)
	if err != nil {
		return err
	}
	src.Close()
	tmp := dbPath + ".restoring"
	if err := copyFile(fromDB, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, dbPath); err != nil {
		return err
	}
	if fromCfg != "" {
		var c map[string]any
		b, err := os.ReadFile(fromCfg)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &c); err != nil || c["templates"] == nil {
			return fmt.Errorf("%s is not a regex config", fromCfg)
		}
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			return err
		}
		return os.WriteFile(cfgPath, b, 0o644)
	}
	return nil
}

// Export writes the index as plain files: meta.json, templates.csv,
// regex_misses.csv and, with records=true, records.csv (one row per log record).
func Export(dbPath, dir string, records bool) ([]string, error) {
	db, err := openExisting(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var out []string

	meta := map[string]string{}
	rows, err := db.Query("SELECT key, value FROM meta")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		meta[k] = v
	}
	rows.Close()
	j, _ := json.MarshalIndent(meta, "", "  ")
	p := filepath.Join(dir, "meta.json")
	if err := os.WriteFile(p, append(j, '\n'), 0o644); err != nil {
		return nil, err
	}
	out = append(out, p)

	exports := []struct{ file, query string }{
		{"templates.csv", `SELECT id, count, datetime(first_ts,'unixepoch') AS first_seen, datetime(last_ts,'unixepoch') AS last_seen,
			score, why, COALESCE(regex_source,'') AS regex_source, ROUND(COALESCE(regex_match,0),4) AS regex_match,
			template, COALESCE(regex,'') AS regex, COALESCE(slots,'') AS slots FROM templates ORDER BY id`},
		{"regex_misses.csv", `SELECT template_id, line FROM regex_misses`},
	}
	if records {
		exports = append(exports, struct{ file, query string }{"records.csv",
			`SELECT rec, cluster AS template_id, offset, len, ts, datetime(ts,'unixepoch') AS time FROM records ORDER BY rec`})
	}
	for _, e := range exports {
		p := filepath.Join(dir, e.file)
		if err := writeCSV(db, e.query, p); err != nil {
			return out, fmt.Errorf("%s: %w", e.file, err)
		}
		out = append(out, p)
	}
	return out, nil
}

func writeCSV(db *sql.DB, query, path string) error {
	rows, err := db.Query(query)
	if err != nil {
		return err
	}
	defer rows.Close()
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	cols, _ := rows.Columns()
	w.Write(cols)
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	rec := make([]string, len(cols))
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		for i, v := range vals {
			switch x := v.(type) {
			case nil:
				rec[i] = ""
			case []byte:
				rec[i] = string(x)
			case float64:
				rec[i] = strconv.FormatFloat(x, 'f', -1, 64)
			default:
				rec[i] = fmt.Sprint(x)
			}
		}
		w.Write(rec)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	return rows.Err()
}

// Reset deletes the index file (and SQLite side files). The log and the regex
// config are not touched; rebuild with `datamap index`.
func Reset(dbPath string) error {
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s does not exist; nothing to reset", dbPath)
	}
	for _, p := range []string{dbPath, dbPath + "-journal", dbPath + "-wal", dbPath + "-shm"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
