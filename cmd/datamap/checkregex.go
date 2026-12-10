package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/dekanayake/payload-reader-for-agents/internal/index"
)

// checkRegex matches every record against its own template's regex and
// reports coverage: the regex is only useful if it matches all of its lines.
func checkRegex(dbPath string) error {
	db, err := index.Open(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	var logPath string
	if err := db.QueryRow("SELECT value FROM meta WHERE key='log_path'").Scan(&logPath); err != nil {
		return err
	}
	f, err := os.Open(logPath)
	if err != nil {
		return err
	}
	defer f.Close()
	res := map[int]*regexp.Regexp{}
	tmpl := map[int]string{}
	rows, err := db.Query("SELECT id, regex, template FROM templates")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int
		var re, t string
		rows.Scan(&id, &re, &t)
		if res[id], err = regexp.Compile(re); err != nil {
			return fmt.Errorf("T%d: %w", id, err)
		}
		tmpl[id] = t
	}
	rows.Close()
	total, miss := 0, map[int]int{}
	count := map[int]int{}
	var example = map[int]string{}
	rows, err = db.Query("SELECT cluster, offset, len FROM records")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var off, n int64
		rows.Scan(&id, &off, &n)
		buf := make([]byte, max(0, min(n, 4096)))
		k, _ := f.ReadAt(buf, off)
		line := strings.TrimRight(strings.SplitN(string(buf[:k]), "\n", 2)[0], "\r")
		total++
		count[id]++
		if !res[id].MatchString(line) {
			miss[id]++
			if example[id] == "" {
				example[id] = line
			}
		}
	}
	m := 0
	for _, v := range miss {
		m += v
	}
	fmt.Printf("%d of %d lines matched their template's regex (%.3f%%); %d templates have misses\n", total-m, total, 100*float64(total-m)/float64(total), len(miss))
	for id, v := range miss {
		fmt.Printf("T%d: %d/%d missed, e.g. %.200s\n", id, v, count[id], example[id])
	}
	return nil
}
