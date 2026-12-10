package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpClient starts `datamap mcp ARGS...` and returns a call helper.
func mcpClient(t *testing.T, dir string, args ...string) func(name string, in map[string]any) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	cmd := exec.Command(bin, append([]string{"mcp"}, args...)...)
	cmd.Dir = dir
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "it", Version: "0"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { sess.Close() })
	return func(name string, in map[string]any) (string, bool) {
		t.Helper()
		if in == nil {
			in = map[string]any{}
		}
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: in})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
}

// An agent starts the server with no index, indexes files by path, switches
// between them, and gets each format detected.
func TestMCPIndexFilesByPath(t *testing.T) {
	skipShort(t)
	dir := t.TempDir()
	logs := map[string]string{
		"app.log":      plainLog(),
		"events.jsonl": jsonLines(),
		"swift.txt":    swiftMT(),
		"typeb.txt":    typeB(),
	}
	for name, content := range logs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	indexDir := filepath.Join(dir, "indexes")
	call := mcpClient(t, dir, "-index-dir", indexDir)

	if out, isErr := call("overview", nil); !isErr || !strings.Contains(out, "call index_file") {
		t.Errorf("overview before any index should explain what to do, got err=%v %q", isErr, out)
	}

	out, isErr := call("index_file", map[string]any{"path": filepath.Join(dir, "app.log")})
	if isErr {
		t.Fatal(out)
	}
	contains(t, out, "as lines:", "943 records -> 5 templates", "Disk failure on")
	contains(t, mustTool(t, call, "grep", map[string]any{"pattern": "timed out to node-2$"}), "25 matching lines")

	for _, c := range [][2]string{ // fixed order: Type B is indexed last
		{"events.jsonl", "as jsonl:"},
		{"swift.txt", "as swift-mt:"},
		{"typeb.txt", "as typeb:"},
	} {
		out := mustTool(t, call, "index_file", map[string]any{"path": filepath.Join(dir, c[0]), "base_month": "2026-11"})
		contains(t, out, c[1])
	}
	// The last one indexed is open: Type B.
	contains(t, mustTool(t, call, "field_values", map[string]any{"path": "SI", "where": []string{"msgtype=DIV"}}), "DIVERTED DUE WEATHER")

	// Index dir holds one index per file, private to the user.
	list := mustTool(t, call, "list_indexes", nil)
	if n := strings.Count(list, " | db: "); n != 4 {
		t.Errorf("want 4 indexes, got %d:\n%s", n, list)
	}
	if fi, err := os.Stat(indexDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("index dir should be 0700: %v %v", fi.Mode(), err)
	}

	// Switch back to the JSON index without re-indexing.
	var jsonDB string
	for _, l := range strings.Split(list, "\n") {
		if strings.Contains(l, "events.jsonl") {
			jsonDB = strings.TrimSpace(l[strings.Index(l, "db: ")+4:])
		}
	}
	contains(t, mustTool(t, call, "open_index", map[string]any{"db": jsonDB}), "opened", "type=PushEvent")
	contains(t, mustTool(t, call, "field_values", map[string]any{"path": "type"}), "IssuesEvent")

	// An unchanged file is reused; a changed one is indexed again.
	app := filepath.Join(dir, "app.log")
	contains(t, mustTool(t, call, "index_file", map[string]any{"path": app}), "reused the index")
	f, _ := os.OpenFile(app, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("2026-12-09 11:00:00 FATAL dfs.FSDataset: Disk failure on /dev/sdc1\n")
	f.Close()
	contains(t, mustTool(t, call, "index_file", map[string]any{"path": app}), "indexed", "944 records")

	// Bad input is a tool error, not a crash.
	for _, in := range []map[string]any{
		{"path": filepath.Join(dir, "missing.log")},
		{"path": dir},
		{"path": app, "format": "xml"},
		{"path": app, "base_month": "11/2026"},
	} {
		if out, isErr := call("index_file", in); !isErr {
			t.Errorf("index_file %v should fail, got %s", in, out)
		}
	}
	if out, isErr := call("open_index", map[string]any{"db": app}); !isErr {
		t.Errorf("open_index on a log file should fail, got %s", out)
	}
}

// With -allow, files outside the listed folders can't be indexed or opened,
// including through a symlink or an index that points outside.
func TestMCPAllowList(t *testing.T) {
	skipShort(t)
	dir := t.TempDir()
	inside, outside := filepath.Join(dir, "logs"), filepath.Join(dir, "private")
	os.MkdirAll(inside, 0o755)
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(inside, "ok.log"), []byte(plainLog()), 0o644)
	os.WriteFile(filepath.Join(outside, "secret.log"), []byte("2026-12-09 10:00:00 password=hunter2\n"), 0o644)
	os.Symlink(filepath.Join(outside, "secret.log"), filepath.Join(inside, "link.log"))

	// An index of the outside file, made without restrictions.
	free := mcpClient(t, dir, "-index-dir", filepath.Join(dir, "idx-free"))
	out := mustTool(t, free, "index_file", map[string]any{"path": filepath.Join(outside, "secret.log")})
	outsideDB := strings.TrimSpace(strings.SplitN(out[strings.Index(out, "index: ")+7:], "\n", 2)[0])

	call := mcpClient(t, dir, "-allow", inside, "-index-dir", filepath.Join(dir, "idx"))
	contains(t, mustTool(t, call, "index_file", map[string]any{"path": filepath.Join(inside, "ok.log")}), "943 records")
	for _, p := range []string{filepath.Join(outside, "secret.log"), filepath.Join(inside, "link.log"), filepath.Join(inside, "..", "private", "secret.log")} {
		out, isErr := call("index_file", map[string]any{"path": p})
		if !isErr || !strings.Contains(out, "outside the folders") {
			t.Errorf("index_file %s should be refused, got err=%v %s", p, isErr, out)
		}
	}
	if out, isErr := call("open_index", map[string]any{"db": outsideDB}); !isErr || !strings.Contains(out, "outside the folders") {
		t.Errorf("open_index of an index built from an outside file should be refused, got err=%v %s", isErr, out)
	}
	// The open index is still the allowed one.
	contains(t, mustTool(t, call, "overview", nil), "943 records")
}

func mustTool(t *testing.T, call func(string, map[string]any) (string, bool), name string, in map[string]any) string {
	t.Helper()
	out, isErr := call(name, in)
	if isErr {
		t.Fatalf("%s %v: %s", name, in, out)
	}
	return out
}
