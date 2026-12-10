package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fixture is one input file per supported format.
type fixture struct {
	name, format, file string
	content            func() string
	extra              []string
	records            int
}

var fixtures = []fixture{
	{"plain text log", "lines", "plain.log", plainLog, nil, plainRecords},
	{"text log with JSON", "lines", "mixed.log", mixedLog, nil, mixRecordsNoPty + mixPretty},
	{"JSON lines", "jsonl", "events.jsonl", jsonLines, nil, jsonValid + jsonMalformed},
	{"SWIFT MT", "swift-mt", "swift.txt", swiftMT, nil, swMessages},
	{"Type B", "typeb", "typeb.txt", typeB, []string{"-base-month", "2026-11"}, tbMessages},
}

// eachFixture indexes every fixture and runs fn on it as a subtest.
func eachFixture(t *testing.T, fn func(t *testing.T, f fixture, ix indexed)) {
	skipShort(t)
	for _, f := range fixtures {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			ix, _ := index(t, f.format, f.file, f.content(), f.extra...)
			fn(t, f, ix)
		})
	}
}

func TestEveryFormat_DBInfo(t *testing.T) {
	eachFixture(t, func(t *testing.T, f fixture, ix indexed) {
		out := mustRun(t, ix.dir, "db-info", "-db", ix.db)
		contains(t, out, fmt.Sprintf("records       %d rows", f.records), "meta format    "+f.format)
	})
}

// Indexing the same file twice gives the same map.
func TestEveryFormat_Deterministic(t *testing.T) {
	eachFixture(t, func(t *testing.T, f fixture, ix indexed) {
		first := ix.tool(t, "list_templates", `{"sort":"count","limit":400}`)
		args := []string{"index", "-log", ix.log, "-db", ix.db, "-format", f.format, "-regex-config", filepath.Join(ix.dir, "regex.json")}
		mustRun(t, ix.dir, append(args, f.extra...)...)
		if again := ix.tool(t, "list_templates", `{"sort":"count","limit":400}`); again != first {
			t.Errorf("re-index changed the map:\nfirst:\n%s\nagain:\n%s", first, again)
		}
	})
}

// db-export writes the files the README promises, and records.csv has one
// row per record.
func TestEveryFormat_Export(t *testing.T) {
	eachFixture(t, func(t *testing.T, f fixture, ix indexed) {
		dir := filepath.Join(ix.dir, "export")
		mustRun(t, ix.dir, "db-export", "-db", ix.db, "-out", dir, "-records")
		for _, name := range []string{"meta.json", "templates.csv", "records.csv"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Errorf("db-export: %v", err)
			}
		}
		var meta map[string]any
		b, err := os.ReadFile(filepath.Join(dir, "meta.json"))
		if err != nil || json.Unmarshal(b, &meta) != nil {
			t.Fatalf("meta.json: %v\n%s", err, b)
		}
		recs, _ := os.ReadFile(filepath.Join(dir, "records.csv"))
		if got := strings.Count(string(recs), "\n") - 1; got != f.records {
			t.Errorf("records.csv: %d rows, want %d", got, f.records)
		}
	})
}

// backup, reset and restore bring the index back unchanged.
func TestEveryFormat_BackupResetRestore(t *testing.T) {
	eachFixture(t, func(t *testing.T, f fixture, ix indexed) {
		before := ix.tool(t, "overview", "{}")
		cfg := filepath.Join(ix.dir, "regex.json")
		out := mustRun(t, ix.dir, "db-backup", "-db", ix.db, "-regex-config", cfg, "-out", filepath.Join(ix.dir, "backups"))
		backups, _ := filepath.Glob(filepath.Join(ix.dir, "backups", "*.db"))
		if len(backups) != 1 {
			t.Fatalf("want 1 backup .db, got %v\n%s", backups, out)
		}
		if _, err := run(ix.dir, "db-reset", "-db", ix.db); err == nil {
			t.Error("db-reset without -yes should refuse")
		}
		mustRun(t, ix.dir, "db-reset", "-db", ix.db, "-regex-config", cfg, "-yes")
		if _, err := os.Stat(ix.db); !os.IsNotExist(err) {
			t.Fatalf("db-reset left %s", ix.db)
		}
		if _, err := os.Stat(ix.log); err != nil {
			t.Fatalf("db-reset touched the input file: %v", err)
		}
		mustRun(t, ix.dir, "db-restore", "-db", ix.db, "-regex-config", cfg, "-from", backups[0])
		if after := ix.tool(t, "overview", "{}"); after != before {
			t.Errorf("restore changed the index:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
}

// The MCP server over stdio lists all tools and answers like the CLI.
func TestEveryFormat_MCPServer(t *testing.T) {
	eachFixture(t, func(t *testing.T, f fixture, ix indexed) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		client := mcp.NewClient(&mcp.Implementation{Name: "integration-test", Version: "0"}, nil)
		cmd := exec.Command(bin, "mcp", "-db", ix.db)
		cmd.Dir = ix.dir
		sess, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer sess.Close()

		tools, err := sess.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		have := map[string]bool{}
		for _, tl := range tools.Tools {
			have[tl.Name] = true
		}
		for _, name := range []string{"overview", "list_templates", "get_samples", "get_context", "param_values", "timeline",
			"co_occurring", "template_regex", "extract", "schema", "field_values", "grep"} {
			if !have[name] {
				t.Errorf("MCP server lacks tool %q", name)
			}
		}

		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "overview", Arguments: map[string]any{}})
		if err != nil || res.IsError {
			t.Fatalf("overview: %v %+v", err, res)
		}
		got := res.Content[0].(*mcp.TextContent).Text
		if want := ix.tool(t, "overview", "{}"); strings.TrimSpace(got) != strings.TrimSpace(want) {
			t.Errorf("MCP and CLI disagree:\nMCP:\n%s\nCLI:\n%s", got, want)
		}

		// A missing template id gives a readable answer, not a crash.
		res, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "get_samples", Arguments: map[string]any{"id": 999999}})
		if err != nil {
			t.Fatalf("get_samples on a missing id: %v", err)
		}
		if text := res.Content[0].(*mcp.TextContent).Text; !res.IsError && !strings.Contains(text, "no records") {
			t.Errorf("get_samples on a missing id: %s", text)
		}
	})
}
