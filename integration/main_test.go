// Package integration runs the real datamap binary end to end: it builds the
// CLI once, writes a small synthetic file per input format with known counts,
// indexes it, and checks what the query tools report (via the CLI and via the
// MCP server over stdio) against those counts.
//
// Run with: go test ./integration/   (skipped with -short)
package integration

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// bin is the datamap binary built by TestMain.
var bin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "datamap-it-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	bin = filepath.Join(dir, "datamap")
	build := exec.Command("go", "build", "-o", bin, "../cmd/datamap")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "building datamap:", err)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// skipShort skips integration tests under `go test -short`.
func skipShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test; run without -short")
	}
}

// run executes datamap from dir and returns combined output and the error.
func run(dir string, args ...string) (string, error) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// mustRun fails the test if datamap exits non-zero.
func mustRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := run(dir, args...)
	if err != nil {
		t.Fatalf("datamap %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// indexed is one input file indexed into a database inside a temp dir.
type indexed struct {
	dir, log, db, format string
}

// index writes content to a file and indexes it with the given format
// ("lines", "jsonl", "swift-mt", "typeb"). The regex config goes to the temp
// dir, so tests never touch the repo's config/regex.json.
func index(t *testing.T, format, name, content string, extra ...string) (indexed, string) {
	t.Helper()
	dir := t.TempDir()
	ix := indexed{dir: dir, log: filepath.Join(dir, name), db: filepath.Join(dir, "index.db"), format: format}
	if err := os.WriteFile(ix.log, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"index", "-log", ix.log, "-db", ix.db, "-format", format,
		"-regex-config", filepath.Join(dir, "regex.json")}
	out := mustRun(t, dir, append(args, extra...)...)
	return ix, out
}

// tool runs one query tool through the CLI.
func (ix indexed) tool(t *testing.T, name, args string) string {
	t.Helper()
	return mustRun(t, ix.dir, "tool", "-db", ix.db, name, args)
}

// template is one row of list_templates.
type template struct {
	id, count int
	text      string
}

var rowRe = regexp.MustCompile(`(?m)^T(\d+)\|(\d+)\|[^|]*\|[^|]*\|(.*)$`)

// templates returns every template of the index.
func (ix indexed) templates(t *testing.T) []template {
	t.Helper()
	out := ix.tool(t, "list_templates", `{"sort":"count","limit":400}`)
	var ts []template
	for _, m := range rowRe.FindAllStringSubmatch(out, -1) {
		id, _ := strconv.Atoi(m[1])
		n, _ := strconv.Atoi(m[2])
		ts = append(ts, template{id: id, count: n, text: m[3]})
	}
	if len(ts) == 0 {
		t.Fatalf("no templates parsed from:\n%s", out)
	}
	return ts
}

// find returns the templates whose text contains sub.
func find(ts []template, sub string) []template {
	var r []template
	for _, x := range ts {
		if strings.Contains(x.text, sub) {
			r = append(r, x)
		}
	}
	return r
}

// one returns the single template containing sub, failing otherwise.
func one(t *testing.T, ts []template, sub string) template {
	t.Helper()
	r := find(ts, sub)
	if len(r) != 1 {
		t.Fatalf("want exactly 1 template containing %q, got %d: %+v", sub, len(r), r)
	}
	return r[0]
}

// sum adds the counts of the templates.
func sum(ts []template) int {
	n := 0
	for _, x := range ts {
		n += x.count
	}
	return n
}

// valueCount parses a field_values / param_values row "COUNT  VALUE".
func valueCount(t *testing.T, out, value string) int {
	t.Helper()
	re := regexp.MustCompile(`(?m)^\s*(\d+)\s+` + regexp.QuoteMeta(value) + `\s*$`)
	m := re.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("value %q not found in:\n%s", value, out)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// contains fails unless out has every substring.
func contains(t *testing.T, out string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in:\n%s", s, out)
		}
	}
}
