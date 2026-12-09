package index

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"logmap/internal/jsonshape"
	"logmap/internal/logparse"
)

// invalidID is the template id for lines that are not valid JSON (ids of
// shapes start at 1, so 0 can mean "all templates" in tools).
const invalidID = 1_000_000

// ProfileRecords: how many leading records are used to find discriminators.
const ProfileRecords = 5000

// BuildJSON indexes a JSON-lines file (one object per line): records are
// grouped by shape (kind fields + field paths) instead of by words.
func BuildJSON(logPath, dbPath string, simTh float64) (Stats, error) {
	start := time.Now()
	var st Stats
	f, err := os.Open(logPath)
	if err != nil {
		return st, err
	}
	defer f.Close()

	// pass 1: profile the first records to find discriminator ("kind") fields
	prof := jsonshape.NewProfiler()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<28)
	for n := 0; n < ProfileRecords && sc.Scan(); n++ {
		if fields, err := jsonshape.Flatten(sc.Bytes()); err == nil {
			prof.Add(fields)
		}
	}
	if err := sc.Err(); err != nil {
		return st, err
	}
	disc := prof.Discriminators()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return st, err
	}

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

	g := jsonshape.NewGrouper(disc, simTh)
	invalid := &jsonshape.Shape{ID: -1, Kind: "(invalid JSON)", Paths: map[string]int{}, Types: map[string]string{}, Example: map[string]string{}}
	stats := map[int]*cstat{}
	tx, err := db.Begin()
	if err != nil {
		return st, err
	}
	ins, err := tx.Prepare("INSERT INTO records(rec,cluster,offset,len,ts) VALUES(?,?,?,?,?)")
	if err != nil {
		return st, err
	}
	r := bufio.NewReaderSize(f, 1<<20)
	var (
		offset, lastTS int64
		minTS          int64 = math.MaxInt64
		maxTS          int64
		rec            int
	)
	for {
		b, rerr := r.ReadBytes('\n')
		if len(b) > 0 {
			st.Lines++
			n := int64(len(b))
			line := bytes.TrimRight(b, "\r\n")
			if len(bytes.TrimSpace(line)) > 0 {
				rec++
				var shape *jsonshape.Shape
				ts := int64(0)
				fields, err := jsonshape.Flatten(line)
				if err != nil {
					shape = invalid
					invalid.Size++
				} else {
					shape = g.Add(fields)
					ts = recordTime(fields)
				}
				if ts == 0 {
					ts = lastTS
				}
				lastTS = ts
				if ts != 0 {
					minTS, maxTS = min(minTS, ts), max(maxTS, ts)
				}
				id := shape.ID
				if id == -1 {
					id = invalidID // invalid JSON lines share one template
				}
				s := stats[id]
				if s == nil {
					s = &cstat{firstTS: ts, firstRec: rec}
					stats[id] = s
				}
				s.count++
				s.lastTS, s.lastRec = ts, rec
				if _, err := ins.Exec(rec, id, offset, n, ts); err != nil {
					return st, err
				}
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
	if err := tx.Commit(); err != nil {
		return st, err
	}
	if minTS == math.MaxInt64 {
		minTS = 0
	}

	var tpls []Tmpl
	ftx, err := db.Begin()
	if err != nil {
		return st, err
	}
	fins, err := ftx.Prepare("INSERT INTO json_fields VALUES(?,?,?,?,?)")
	if err != nil {
		return st, err
	}
	for _, sh := range g.Shapes {
		s := stats[sh.ID]
		tpls = append(tpls, Tmpl{ID: sh.ID, Text: g.Describe(sh), Count: s.count, FirstTS: s.firstTS, LastTS: s.lastTS, FirstRec: s.firstRec, LastRec: s.lastRec})
		for p, n := range sh.Paths {
			if _, err := fins.Exec(sh.ID, p, sh.Types[p], n, sh.Example[p]); err != nil {
				return st, err
			}
		}
	}
	if s := stats[invalidID]; s != nil {
		tpls = append(tpls, Tmpl{ID: invalidID, Text: "(invalid JSON) - lines that failed to parse", Count: s.count, FirstTS: s.firstTS, LastTS: s.lastTS, FirstRec: s.firstRec, LastRec: s.lastRec})
	}
	if err := ftx.Commit(); err != nil {
		return st, err
	}
	meta := map[string]string{
		"log_path": logPath, "format": "jsonl", "bytes": fmt.Sprint(offset), "lines": fmt.Sprint(st.Lines),
		"records": fmt.Sprint(rec), "templates": fmt.Sprint(len(tpls)),
		"min_ts": fmt.Sprint(minTS), "max_ts": fmt.Sprint(maxTS),
		"drain":          fmt.Sprintf("json shapes: kind fields + field paths, jaccard>=%.2f", simTh),
		"discriminators": strings.Join(disc, " "),
	}
	if err := finish(db, tpls, rec, minTS, maxTS, meta); err != nil {
		return st, err
	}
	st.Records, st.Templates, st.Bytes, st.Elapsed = rec, len(tpls), offset, time.Since(start)
	return st, nil
}

// recordTime takes the first known time field, preferring top-level ones.
func recordTime(fields []jsonshape.Field) int64 {
	best, bestDepth := int64(0), 99
	for _, f := range fields {
		if f.Type != "str" && f.Type != "int" {
			continue
		}
		name := f.Path[strings.LastIndexByte(f.Path, '.')+1:]
		for _, t := range jsonshape.TimeFields {
			if name == t {
				if d := strings.Count(f.Path, "."); d < bestDepth {
					if ts := logparse.Timestamp(f.Value); ts != 0 {
						best, bestDepth = ts, d
					}
				}
			}
		}
	}
	return best
}
