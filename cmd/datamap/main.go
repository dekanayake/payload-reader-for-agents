// datamap: index a large log with Drain, expose drill-down tools to an agent,
// and benchmark the token cost against sending the whole log.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dekanayake/payload-reader-for-agents/internal/bench"
	"github.com/dekanayake/payload-reader-for-agents/internal/dbops"
	"github.com/dekanayake/payload-reader-for-agents/internal/index"
	"github.com/dekanayake/payload-reader-for-agents/internal/mcpserver"
	"github.com/dekanayake/payload-reader-for-agents/internal/query"
	"github.com/dekanayake/payload-reader-for-agents/internal/regexfix"
	"github.com/dekanayake/payload-reader-for-agents/internal/textmsg"
)

// version is set at release time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `usage:
  datamap version                                      print the version
  datamap index -log FILE -db FILE -format jsonl [-json-sim 0.8]     JSON lines: group by kind fields + field paths
  datamap index -log FILE -db FILE -format swift-mt|typeb [-base-month 2026-11]   multi-line text messages by tag set
  datamap index -log FILE -db FILE [-regex-config config/regex.json] [-depth 4] [-sim 0.8] [-max-children 100]
  datamap fix-regex -db FILE [-regex-config config/regex.json] [-fix-model claude-opus-5-5] [-id N] [-max 20]
  datamap tool  -db FILE NAME ['{"json":"args"}']      run one tool and print its output
  datamap regex-todo -db FILE [-id N]                   fallback templates + lines, for writing a regex
  datamap regex-set  -db FILE -id N -regex RE [-source agent|claude|manual]   verify on every line, save if all match
  datamap db-info    -db FILE                           size, row counts, metadata
  datamap db-backup  -db FILE [-out backups]            snapshot index + regex config (timestamped)
  datamap db-restore -db FILE -from BACKUP.db [-from-config regex-STAMP.json]
  datamap db-export  -db FILE [-out export] [-records]  meta.json, templates.csv, regex_misses.csv (+records.csv)
  datamap db-reset   -db FILE -yes                      delete the index (log + regex config untouched)
  datamap check-regex -db FILE                          test every line against its template's regex
  datamap mcp   [-db FILE] [-allow DIR,DIR] [-index-dir DIR]   MCP server on stdio; the agent indexes files with index_file
  datamap bench-agent    -db FILE -model M -out DIR [-task FILE]
  datamap bench-baseline -log FILE -model M -out DIR [-chunk-bytes 160000] [-parallel 8] [-max-chunks 0] [-task FILE]
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "version", "-version", "--version":
		fmt.Println("datamap", version)
		return
	case "help", "-h", "-help", "--help":
		fmt.Print(usage)
		return
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	logPath := fs.String("log", "", "log file")
	dbPath := fs.String("db", "", "index database")
	indexDir := fs.String("index-dir", mcpserver.DefaultIndexDir(), "mcp: where index_file stores indexes")
	allow := fs.String("allow", "", "mcp: comma-separated folders; index_file and open_index may only read files under them (default: any file you can read)")
	depth := fs.Int("depth", 4, "drain tree depth")
	sim := fs.Float64("sim", 0.8, "drain similarity threshold")
	maxChildren := fs.Int("max-children", 100, "drain max children per node")
	taskFile := fs.String("task", "", "bench: file with the question to ask (default: find problems in a log)")
	format := fs.String("format", "lines", "index: auto (detect), lines (text logs), jsonl (one JSON object per line), swift-mt (SWIFT FIN MT messages), typeb (IATA Type B: MVT, LDM, DIV, ...)")
	baseMonth := fs.String("base-month", "", "typeb: YYYY-MM for DDHHMM timestamps (default: current month)")
	jsonSim := fs.Float64("json-sim", 0.8, "jsonl: field-set overlap (Jaccard) needed to join a shape")
	regexCfg := fs.String("regex-config", "config/regex.json", "template regex config (JSON)")
	from := fs.String("from", "", "db-restore: backup .db file")
	fromCfg := fs.String("from-config", "", "db-restore: backup regex .json file (optional)")
	withRecords := fs.Bool("records", false, "db-export: also export records.csv (one row per log line)")
	yes := fs.Bool("yes", false, "db-reset: confirm deletion")
	setRegex := fs.String("regex", "", "regex-set: the proposed regex")
	setSource := fs.String("source", "agent", "regex-set: agent (any AI agent), claude or manual")
	setModel := fs.String("model-note", "", "regex-set: model name to record")
	fixModel := fs.String("fix-model", "claude-opus-5-5", "model for fix-regex")
	onlyID := fs.Int("id", 0, "fix-regex: only this template id")
	maxFix := fs.Int("max", 20, "fix-regex: at most this many templates")
	model := fs.String("model", "claude-haiku-5-5", "Claude model")
	out := fs.String("out", "", "output directory (db-backup default: backups, db-export default: export)")
	chunkBytes := fs.Int("chunk-bytes", 160000, "baseline chunk size in bytes")
	parallel := fs.Int("parallel", 8, "baseline parallel CLI runs")
	maxChunks := fs.Int("max-chunks", 0, "baseline: only the first N chunks (0 = all)")
	fs.Parse(os.Args[2:])
	taskText := ""
	if *taskFile != "" {
		b, rerr := os.ReadFile(*taskFile)
		if rerr != nil {
			fmt.Fprintln(os.Stderr, "error:", rerr)
			os.Exit(1)
		}
		taskText = string(b)
	}
	if *out == "" {
		switch os.Args[1] {
		case "db-backup":
			*out = "backups"
		case "db-export":
			*out = "export"
		}
	}

	abs := func(p string) string { a, _ := filepath.Abs(p); return a }
	var err error
	switch os.Args[1] {
	case "fix-regex", "regex-todo", "regex-set", "check-regex":
		if f := indexFormat(abs(*dbPath)); f != "lines" {
			fmt.Fprintf(os.Stderr, "error: %s works on text-log indexes only; %s is a %q index (records are parsed into fields, so there are no template regexes). Use the schema and field_values tools instead.\n", os.Args[1], *dbPath, f)
			os.Exit(1)
		}
	}
	switch os.Args[1] {
	case "index":
		var st index.Stats
		if *format == "auto" {
			if *format, err = index.DetectFormat(abs(*logPath)); err != nil {
				break
			}
			fmt.Println("detected format:", *format)
		}
		if tf, ok := textmsg.Lookup(*format, parseMonth(*baseMonth)); ok {
			st, err = index.BuildText(abs(*logPath), abs(*dbPath), *jsonSim, tf)
			if err == nil {
				fmt.Printf("indexed %d bytes, %d lines, %d %s messages -> %d shapes in %s\n", st.Bytes, st.Lines, st.Records, *format, st.Templates, st.Elapsed.Round(1e6))
			}
			break
		}
		if *format == "jsonl" {
			st, err = index.BuildJSON(abs(*logPath), abs(*dbPath), *jsonSim)
			if err == nil {
				fmt.Printf("indexed %d bytes, %d JSON records -> %d shapes in %s\n", st.Bytes, st.Records, st.Templates, st.Elapsed.Round(1e6))
			}
			break
		}
		st, err = index.Build(abs(*logPath), abs(*dbPath), index.Options{Depth: *depth, SimTh: *sim, MaxChildren: *maxChildren, RegexConfig: abs(*regexCfg)})
		if err == nil {
			fmt.Printf("indexed %d bytes, %d lines, %d records -> %d templates in %s\n", st.Bytes, st.Lines, st.Records, st.Templates, st.Elapsed.Round(1e6))
			r := st.Regex
			fmt.Printf("regexes: %d from config, %d inferred, %d fallback (slots widened to \\S+; run fix-regex), %d config entries no longer matched -> %s\n", r.Config, r.Inferred, r.Fallback, r.ConfigFailed, *regexCfg)
		}
	case "tool":
		var e *query.Engine
		if e, err = query.Open(abs(*dbPath)); err == nil {
			args := []byte(fs.Arg(1))
			var s string
			if s, err = mcpserver.Call(mcpserver.WithEngine(e), fs.Arg(0), args); err == nil {
				fmt.Println(s)
			}
		}
	case "fix-regex":
		var reps []regexfix.Report
		reps, err = regexfix.Fix(abs(*dbPath), abs(*regexCfg), *fixModel, *onlyID, *maxFix, 3)
		var total bench.Usage
		for _, r := range reps {
			total.Add(r.Usage)
			state := "REJECTED, kept fallback"
			if r.Accepted {
				state = "ACCEPTED"
			}
			fmt.Printf("T%d: %s after %d call(s): %s; tokens in %d out %d\n   %s\n", r.ID, state, r.Tries, r.Reason, r.Usage.TotalInput(), r.Usage.Output, r.Regex)
		}
		fmt.Printf("fix-regex: %d templates, total input %d tokens, output %d, cost $%.4f -> %s\n", len(reps), total.TotalInput(), total.Output, total.CostUSD, *regexCfg)
	case "regex-todo":
		var s string
		if s, err = regexfix.Todo(abs(*dbPath), abs(*regexCfg), *onlyID); err == nil {
			fmt.Print(s)
		}
	case "regex-set":
		var s string
		if s, err = regexfix.Set(abs(*dbPath), abs(*regexCfg), *onlyID, *setRegex, *setSource, *setModel); err == nil {
			fmt.Println(s)
		}
	case "db-info":
		var s string
		if s, err = dbops.Info(abs(*dbPath)); err == nil {
			fmt.Print(s)
		}
	case "db-backup":
		var files []string
		if files, err = dbops.Backup(abs(*dbPath), abs(*regexCfg), abs(*out)); err == nil {
			for _, f := range files {
				fmt.Println("wrote", f)
			}
		}
	case "db-restore":
		cfg := ""
		if *fromCfg != "" {
			cfg = abs(*fromCfg)
		}
		if err = dbops.Restore(abs(*dbPath), abs(*from), abs(*regexCfg), cfg); err == nil {
			fmt.Printf("restored %s from %s\n", *dbPath, *from)
			if cfg != "" {
				fmt.Printf("restored %s from %s\n", *regexCfg, *fromCfg)
			}
		}
	case "db-export":
		var files []string
		if files, err = dbops.Export(abs(*dbPath), abs(*out), *withRecords); err == nil {
			for _, f := range files {
				fmt.Println("wrote", f)
			}
		}
	case "db-reset":
		if !*yes {
			err = fmt.Errorf("db-reset deletes %s; re-run with -yes (take a backup first: datamap db-backup -db %s)", *dbPath, *dbPath)
			break
		}
		if err = dbops.Reset(abs(*dbPath)); err == nil {
			fmt.Printf("deleted %s (log file and %s untouched); rebuild with: datamap index -log LOG -db %s\n", *dbPath, *regexCfg, *dbPath)
		}
	case "check-regex":
		err = checkRegex(abs(*dbPath))
	case "mcp":
		var s *mcpserver.Session
		if s, err = mcpserver.NewSession(abs(*indexDir), strings.Split(*allow, ",")); err != nil {
			break
		}
		if *dbPath != "" { // optional: start with this index open
			if err = s.Open(abs(*dbPath)); err != nil {
				break
			}
		}
		err = mcpserver.Serve(context.Background(), s, version)
		s.Close()
	case "bench-agent":
		exe, _ := os.Executable()
		var s bench.Summary
		if s, err = bench.Agent(exe, abs(*dbPath), *model, abs(*out), taskText); err == nil {
			fmt.Printf("%s: total input %d tokens, output %d, cost $%.4f -> %s/report.md\n", s.Approach, s.Usage.TotalInput(), s.Usage.Output, s.Usage.CostUSD, *out)
		}
	case "bench-baseline":
		var s bench.Summary
		if s, err = bench.Baseline(abs(*logPath), *model, abs(*out), *chunkBytes, *parallel, *maxChunks, taskText); err == nil {
			fmt.Printf("%s: total input %d tokens, output %d, cost $%.4f -> %s/report.md\n", s.Approach, s.Usage.TotalInput(), s.Usage.Output, s.Usage.CostUSD, *out)
		}
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func parseMonth(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse("2006-01", s)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: -base-month must be YYYY-MM")
		os.Exit(2)
	}
	return t
}

// indexFormat reads the index's format ("lines" for text logs; older indexes
// without the key are text logs too).
func indexFormat(dbPath string) string {
	db, err := index.Open(dbPath)
	if err != nil {
		return "lines"
	}
	defer db.Close()
	var f string
	if db.QueryRow("SELECT value FROM meta WHERE key='format'").Scan(&f) != nil || f == "" {
		return "lines"
	}
	return f
}
