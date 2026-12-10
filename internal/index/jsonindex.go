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

	"github.com/dekanayake/payload-reader-for-agents/internal/jsonshape"
	"github.com/dekanayake/payload-reader-for-agents/internal/logparse"
	"github.com/dekanayake/payload-reader-for-agents/internal/textmsg"
)

// invalidID is the template id for lines that are not valid JSON (ids of
// shapes start at 1, so 0 can mean "all templates" in tools).
const invalidID = 1_000_000

// ProfileRecords: how many leading records are used to find discriminators.
const ProfileRecords = 5000

// BuildJSON indexes a JSON-lines file (one object per line): records are
// grouped by shape (kind fields + field paths) instead of by words.
func BuildJSON(logPath, dbPath string, simTh float64) (Stats, error) {
	f, err := os.Open(logPath)
	if err != nil {
		return Stats{}, err
	}
	// pass 1: profile the first records to find discriminator ("kind") fields
	prof := jsonshape.NewProfiler()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<28)
	for n := 0; n < ProfileRecords && sc.Scan(); n++ {
		if fields, err := jsonshape.Flatten(sc.Bytes()); err == nil {
			prof.Add(fields)
		}
	}
	f.Close()
	if err := sc.Err(); err != nil {
		return Stats{}, err
	}
	return buildRecords(logPath, dbPath, simTh, "jsonl", prof.Discriminators(), newJSONSource)
}

// BuildText indexes multi-line text messages (SWIFT MT, airline Type B) by
// parsing each message into tagged fields and grouping them like JSON records.
func BuildText(logPath, dbPath string, simTh float64, f textmsg.Format) (Stats, error) {
	return buildRecords(logPath, dbPath, simTh, f.Name(), f.Kind(), func(r io.Reader) source {
		return &textSource{rd: textmsg.NewReader(r, f), f: f}
	})
}

// source yields records with their fields; ok=false means unparseable.
type source interface {
	next() (off, n int64, lines int, fields []jsonshape.Field, ts int64, ok bool, err error)
}

type jsonSource struct {
	r      *bufio.Reader
	offset int64
}

func newJSONSource(r io.Reader) source { return &jsonSource{r: bufio.NewReaderSize(r, 1<<20)} }

func (s *jsonSource) next() (int64, int64, int, []jsonshape.Field, int64, bool, error) {
	for {
		b, err := s.r.ReadBytes('\n')
		off := s.offset
		s.offset += int64(len(b))
		if len(bytes.TrimSpace(b)) > 0 {
			fields, perr := jsonshape.Flatten(bytes.TrimRight(b, "\r\n"))
			if perr != nil {
				return off, int64(len(b)), 1, nil, 0, false, nil
			}
			return off, int64(len(b)), 1, fields, recordTime(fields), true, nil
		}
		if err != nil {
			return 0, 0, 0, nil, 0, false, err
		}
	}
}

type textSource struct {
	rd *textmsg.Reader
	f  textmsg.Format
}

func (s *textSource) next() (int64, int64, int, []jsonshape.Field, int64, bool, error) {
	rec, err := s.rd.Next()
	if err != nil {
		return 0, 0, 0, nil, 0, false, err
	}
	fields, ts := s.f.Parse(rec.Text)
	return rec.Offset, rec.Len, rec.Lines, fields, ts, len(fields) > 0, nil
}

func buildRecords(logPath, dbPath string, simTh float64, format string, disc []string, mk func(io.Reader) source) (Stats, error) {
	start := time.Now()
	var st Stats
	f, err := os.Open(logPath)
	if err != nil {
		return st, err
	}
	defer f.Close()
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
	stats := map[int]*cstat{}
	tx, err := db.Begin()
	if err != nil {
		return st, err
	}
	ins, err := tx.Prepare("INSERT INTO records(rec,cluster,offset,len,ts) VALUES(?,?,?,?,?)")
	if err != nil {
		return st, err
	}
	var (
		lastTS, bytesRead int64
		minTS             int64 = math.MaxInt64
		maxTS             int64
		rec               int
	)
	src := mk(f)
	for {
		off, n, lines, fields, ts, ok, err := src.next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return st, err
		}
		st.Lines += lines
		bytesRead = max(bytesRead, off+n)
		rec++
		id := invalidID
		if ok {
			id = g.Add(fields).ID
		}
		if ts == 0 {
			ts = lastTS
		}
		lastTS = ts
		if ts != 0 {
			minTS, maxTS = min(minTS, ts), max(maxTS, ts)
		}
		s := stats[id]
		if s == nil {
			s = &cstat{firstTS: ts, firstRec: rec}
			stats[id] = s
		}
		s.count++
		s.lastTS, s.lastRec = ts, rec
		if _, err := ins.Exec(rec, id, off, n, ts); err != nil {
			return st, err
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
		tpls = append(tpls, Tmpl{ID: invalidID, Text: "(unparseable) - records that failed to parse", Count: s.count, FirstTS: s.firstTS, LastTS: s.lastTS, FirstRec: s.firstRec, LastRec: s.lastRec})
	}
	if err := ftx.Commit(); err != nil {
		return st, err
	}
	meta := map[string]string{
		"log_path": logPath, "format": format, "bytes": fmt.Sprint(bytesRead), "lines": fmt.Sprint(st.Lines),
		"records": fmt.Sprint(rec), "templates": fmt.Sprint(len(tpls)),
		"min_ts": fmt.Sprint(minTS), "max_ts": fmt.Sprint(maxTS),
		"drain":          fmt.Sprintf("%s shapes: kind fields + field set, jaccard>=%.2f", format, simTh),
		"discriminators": strings.Join(disc, " "),
	}
	if err := finish(db, tpls, rec, minTS, maxTS, meta); err != nil {
		return st, err
	}
	st.Records, st.Templates, st.Bytes, st.Elapsed = rec, len(tpls), bytesRead, time.Since(start)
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
