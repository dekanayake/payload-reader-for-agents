// Package mcpserver exposes the query tools over MCP (stdio) and to the CLI.
package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dekanayake/payload-reader-for-agents/internal/query"
)

// Tool is one tool usable from MCP or the command line.
type Tool struct {
	Name, Desc string
	register   func(s *mcp.Server)
	call       func(raw []byte) (string, error)
}

func def[In any](name, desc string, fn func(In) (string, error)) Tool {
	return Tool{
		Name: name, Desc: desc,
		register: func(s *mcp.Server) {
			mcp.AddTool(s, &mcp.Tool{Name: name, Description: desc},
				func(_ context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
					out, err := fn(in)
					if err != nil {
						return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil, nil
					}
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out}}}, nil, nil
				})
		},
		call: func(raw []byte) (string, error) {
			var in In
			if len(raw) > 0 {
				if err := json.Unmarshal(raw, &in); err != nil {
					return "", err
				}
			}
			return fn(in)
		},
	}
}

// q makes a query tool that runs on the session's current index.
func q[In any](s *Session, name, desc string, m func(*query.Engine, In) (string, error)) Tool {
	return def(name, desc, func(in In) (string, error) {
		return s.with(func(e *query.Engine) (string, error) { return m(e, in) })
	})
}

// Tools lists every tool of a session: three to choose the file, then the
// query tools, which work on whichever index is open.
func Tools(s *Session) []Tool {
	return []Tool{
		def("index_file", "Index a log or data file so the other tools can query it, and return its overview (the template map). Call this first with the file the user is asking about. Formats: text logs, JSON lines, SWIFT MT, airline Type B; detected automatically. Re-indexing an unchanged file is instant. Large files take a while (about 8 MB/s).", s.IndexFile),
		def("open_index", "Switch to an index made earlier (see list_indexes) and return its overview.", s.OpenIndex),
		def("list_indexes", "List the indexes already made, with the file each came from, and which one is open.", s.ListIndexes),
		q(s, "overview", "Size and time range of the open index plus its template map: every template when there are at most 300, otherwise the top 10 by volume.", (*query.Engine).Overview),
		q(s, "list_templates", "List log templates (Drain clusters: one row per distinct message shape, variables shown as <*>) with count, first/last time and an interestingness score. Use sort=score to find suspicious ones, sort=rare for one-off events, contains= to filter by text.", (*query.Engine).ListTemplates),
		q(s, "get_samples", "Records of one template, evenly spread over time (optionally within a time range). Text logs: raw lines. JSON: compact path=value pairs (choose paths with fields=).", (*query.Engine).Samples),
		q(s, "get_context", "Raw lines surrounding one occurrence of a template (with each line's template id), to see what happened just before/after it.", (*query.Engine).Context),
		q(s, "param_values", "For each <*> slot of a template, the most common concrete values (e.g. which nodes, error codes, files). Use it to see WHO/WHAT is affected.", (*query.Engine).ParamValues),
		q(s, "timeline", "Counts over time for up to 8 templates, to see bursts, start/stop times and whether events line up.", (*query.Engine).Timeline),
		q(s, "co_occurring", "Templates that appear within a time window around a template's occurrences: candidate causes and effects.", (*query.Engine).CoOccurring),
		q(s, "template_regex", "The regex generated for a template: fixed words literal, each <*> a named, typed capture group (int, ip:port, datetime, hex, enum, shape...). Shows slot meanings, match rate and a parsed example. Use the regex with grep or extract.", (*query.Engine).TemplateRegex),
		q(s, "extract", "Return chosen fields of a template's records as a table. Text logs: regex slot names (s0, s1, ...). JSON: field paths (e.g. repo.name, payload.size).", (*query.Engine).Extract),
		q(s, "schema", "JSON / message indexes: a shape's field paths with type, % of records that have it, and an example value. Use prefix= to zoom into a sub-object.", (*query.Engine).Schema),
		q(s, "field_values", "JSON / message indexes: most common values of one field path, in one shape (id) or across ALL records (omit id), optionally filtered with where (path=value, path~text, path, !path). Exact counts up to 300,000 records; also reports how many matching records LACK the field. Use it for counting/grouping questions and to check value-level problems (duplicates, odd formats) that do not change a record's shape.", (*query.Engine).FieldValues),
		q(s, "grep", "Regex search over the raw file (optionally only a time range). Returns total match count and the first matching lines. Fallback for things templates don't capture.", (*query.Engine).Grep),
	}
}

// Serve runs an MCP server over stdio for a session.
func Serve(ctx context.Context, s *Session, version string) error {
	srv := mcp.NewServer(&mcp.Implementation{Name: "datamap", Version: version}, nil)
	for _, t := range Tools(s) {
		t.register(srv)
	}
	return srv.Run(ctx, &mcp.StdioTransport{})
}

// Call runs one tool by name with JSON arguments (for the CLI).
func Call(s *Session, name string, args []byte) (string, error) {
	var names []string
	for _, t := range Tools(s) {
		if t.Name == name {
			return t.call(args)
		}
		names = append(names, t.Name)
	}
	sort.Strings(names)
	return "", fmt.Errorf("unknown tool %q; have %v", name, names)
}
