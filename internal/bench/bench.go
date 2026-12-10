// Package bench runs Claude (through the Claude Code CLI in headless mode) on a
// log two ways and records the exact token usage the CLI reports:
//
//   - agent:    Claude gets only the datamap MCP tools and drills down itself.
//   - baseline: the whole raw log is sent, split into chunks that fit the
//     context window (map), then the chunk findings are merged (reduce).
package bench

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Task is the same question for both approaches.
const Task = `This log comes from a production system. Nobody knows yet what went wrong.
Find the significant problems in it. For each one give: what failed (quote the message pattern),
which components/nodes, when (first and last time), roughly how many times, and how severe.
Then rank the top incidents by severity and give a likely root-cause story for the worst ones.
Include rare but serious events, not only frequent ones. Be concise: at most 600 words.`

// Usage is the token accounting for one or more CLI runs.
type Usage struct {
	Calls         int     `json:"calls"`
	Turns         int     `json:"turns"`
	Input         int     `json:"input_tokens"`
	CacheCreation int     `json:"cache_creation_input_tokens"`
	CacheRead     int     `json:"cache_read_input_tokens"`
	Output        int     `json:"output_tokens"`
	CostUSD       float64 `json:"cost_usd"`
}

// TotalInput is every input token the model processed (fresh + cache write + cache read).
func (u Usage) TotalInput() int { return u.Input + u.CacheCreation + u.CacheRead }

func (u *Usage) Add(o Usage) { u.add(o) }

func (u *Usage) add(o Usage) {
	u.Calls += o.Calls
	u.Turns += o.Turns
	u.Input += o.Input
	u.CacheCreation += o.CacheCreation
	u.CacheRead += o.CacheRead
	u.Output += o.Output
	u.CostUSD += o.CostUSD
}

type cliResult struct {
	Type       string  `json:"type"`
	Subtype    string  `json:"subtype"`
	IsError    bool    `json:"is_error"`
	Result     string  `json:"result"`
	NumTurns   int     `json:"num_turns"`
	TotalCost  float64 `json:"total_cost_usd"`
	DurationMS int     `json:"duration_ms"`
	ModelUsage map[string]struct {
		InputTokens              int     `json:"inputTokens"`
		OutputTokens             int     `json:"outputTokens"`
		CacheReadInputTokens     int     `json:"cacheReadInputTokens"`
		CacheCreationInputTokens int     `json:"cacheCreationInputTokens"`
		CostUSD                  float64 `json:"costUSD"`
	} `json:"modelUsage"`
}

func (r cliResult) usage() Usage {
	u := Usage{Calls: 1, Turns: r.NumTurns, CostUSD: r.TotalCost}
	for _, m := range r.ModelUsage {
		u.Input += m.InputTokens
		u.Output += m.OutputTokens
		u.CacheRead += m.CacheReadInputTokens
		u.CacheCreation += m.CacheCreationInputTokens
	}
	return u
}

// common flags: no built-in tools, no user/project settings, no CLAUDE.md,
// no other MCP servers, so the only input is what we send.
func baseArgs(model, system string) []string {
	return []string{"-p", "--model", model, "--tools", "", "--strict-mcp-config",
		"--setting-sources", "", "--disable-slash-commands", "--no-session-persistence",
		"--system-prompt", system}
}

// runClaude runs the CLI with stdin as the prompt. With streamTo set it uses
// stream-json and saves the full event stream there.
func runClaude(args []string, stdin string, streamTo string, env ...string) (cliResult, error) {
	if streamTo != "" {
		args = append(args, "--output-format", "stream-json", "--verbose")
	} else {
		args = append(args, "--output-format", "json")
	}
	cmd := exec.Command("claude", args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return cliResult{}, fmt.Errorf("claude: %v: %s %s", err, stderr.String(), tail(string(out), 500))
	}
	if streamTo != "" {
		if err := os.WriteFile(streamTo, out, 0o644); err != nil {
			return cliResult{}, err
		}
		// the last "result" event carries totals
		lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
		for i := len(lines) - 1; i >= 0; i-- {
			var r cliResult
			if json.Unmarshal(lines[i], &r) == nil && r.Type == "result" {
				out = lines[i]
				break
			}
		}
	}
	var r cliResult
	if err := json.Unmarshal(out, &r); err != nil {
		return r, fmt.Errorf("parse CLI output: %v: %s", err, tail(string(out), 500))
	}
	if r.IsError {
		return r, fmt.Errorf("claude returned error (%s): %s", r.Subtype, r.Result)
	}
	return r, nil
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// Summary is written as summary.json next to report.md.
type Summary struct {
	Approach   string  `json:"approach"`
	Model      string  `json:"model"`
	Usage      Usage   `json:"usage"`
	TotalInput int     `json:"total_input_tokens"`
	WallSec    float64 `json:"wall_seconds"`
	ToolCalls  int     `json:"tool_calls,omitempty"`
	ToolChars  int     `json:"tool_result_chars,omitempty"`
	Chunks     int     `json:"chunks,omitempty"`
}

func writeReport(dir string, s Summary, answer string) error {
	s.TotalInput = s.Usage.TotalInput()
	j, _ := json.MarshalIndent(s, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), j, 0o644); err != nil {
		return err
	}
	u := s.Usage
	md := fmt.Sprintf("# %s (%s)\n\n| metric | value |\n|---|---|\n| API calls (CLI runs) | %d |\n| model turns | %d |\n| input tokens (fresh) | %d |\n| cache write tokens | %d |\n| cache read tokens | %d |\n| **total input tokens** | **%d** |\n| output tokens | %d |\n| cost (USD, list price) | $%.4f |\n| wall time | %.0fs |\n",
		s.Approach, s.Model, u.Calls, u.Turns, u.Input, u.CacheCreation, u.CacheRead, u.TotalInput(), u.Output, u.CostUSD, s.WallSec)
	if s.ToolCalls > 0 {
		md += fmt.Sprintf("| tool calls | %d |\n| tool result chars | %d |\n", s.ToolCalls, s.ToolChars)
	}
	if s.Chunks > 0 {
		md += fmt.Sprintf("| chunks | %d |\n", s.Chunks)
	}
	md += "\n## Answer\n\n" + answer + "\n"
	return os.WriteFile(filepath.Join(dir, "report.md"), []byte(md), 0o644)
}

// ------------------------------------------------------------------- agent

const agentSystem = `You investigate large files with the datamap tools. The file is far too big to read;
the tools expose an index of it: one template per distinct record shape (text logs: message shapes with
variables as <*>; JSON and multi-line messages such as SWIFT or airline Type B: kind fields plus field set). Start with overview: it shows the template map (the full
map when it is small). Read the whole map before deciding what matters. Then drill down only where needed.
For counting or grouping questions on JSON or messages use field_values (exact counts across all records, with where filters). Keep limits
small. Answer from evidence the tools returned.`

// Agent runs the tool-using investigation. task "" means the default Task.
func Agent(exe, dbPath, model, outDir, task string) (Summary, error) {
	if task == "" {
		task = Task
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return Summary{}, err
	}
	cfg := map[string]any{"mcpServers": map[string]any{
		"datamap": map[string]any{"command": exe, "args": []string{"mcp", "-db", dbPath}},
	}}
	j, _ := json.Marshal(cfg)
	cfgPath := filepath.Join(outDir, "mcp.json")
	if err := os.WriteFile(cfgPath, j, 0o644); err != nil {
		return Summary{}, err
	}
	args := append(baseArgs(model, agentSystem), "--mcp-config", cfgPath, "--allowedTools", "mcp__datamap")
	start := time.Now()
	streamPath := filepath.Join(outDir, "transcript.jsonl")
	r, err := runClaude(args, task, streamPath)
	if err != nil {
		return Summary{}, err
	}
	calls, chars := toolStats(streamPath)
	s := Summary{Approach: "agent + datamap tools", Model: model, Usage: r.usage(),
		WallSec: time.Since(start).Seconds(), ToolCalls: calls, ToolChars: chars}
	return s, writeReport(outDir, s, r.Result)
}

// toolStats counts tool calls and the size of tool results in a stream-json transcript,
// and writes a readable trace of the calls next to it.
func toolStats(path string) (calls, chars int) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	var trace strings.Builder
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var ev struct {
			Type    string `json:"type"`
			Message struct {
				Content []struct {
					Type    string          `json:"type"`
					Name    string          `json:"name"`
					Input   json.RawMessage `json:"input"`
					Content json.RawMessage `json:"content"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		for _, c := range ev.Message.Content {
			switch c.Type {
			case "tool_use":
				calls++
				fmt.Fprintf(&trace, "%d. %s %s\n", calls, strings.TrimPrefix(c.Name, "mcp__datamap__"), string(c.Input))
			case "tool_result":
				var s string
				if json.Unmarshal(c.Content, &s) == nil {
					chars += len(s)
				} else {
					var parts []struct {
						Text string `json:"text"`
					}
					json.Unmarshal(c.Content, &parts)
					for _, p := range parts {
						chars += len(p.Text)
					}
				}
			}
		}
	}
	os.WriteFile(strings.TrimSuffix(path, ".jsonl")+"-tools.txt", []byte(trace.String()), 0o644)
	return
}

// ---------------------------------------------------------------- baseline

const chunkSystem = `You are one of many analysts. Each analyst sees one consecutive slice of a large log.
Report what is significant in YOUR slice only, as terse bullet points: message pattern (quote it), affected
components/nodes, first and last time, approximate count, severity. Include rare serious events.
At most 250 words. No preamble.`

const reduceSystem = `You merge findings from many log analysts, each of whom saw one consecutive slice of the
same log, into one report. Combine duplicates across slices, sum counts, and take the earliest first-seen and
latest last-seen times.`

// Each chunk is read once, so a cache write (billed above the normal input
// price) would be wasted. Token counts are the same either way.
const noCache = "DISABLE_PROMPT_CACHING=1"

// Chunks splits a file into pieces of about size bytes, cut at line ends.
func Chunks(path string, size int) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []string
	for len(data) > 0 {
		n := min(size, len(data))
		if n < len(data) {
			if k := bytes.LastIndexByte(data[:n], '\n'); k > 0 {
				n = k + 1
			}
		}
		out = append(out, string(data[:n]))
		data = data[n:]
	}
	return out, nil
}

type chunkResult struct {
	Index  int    `json:"index"`
	Result string `json:"result"`
	Usage  Usage  `json:"usage"`
}

// Baseline sends the whole log in chunks, then merges. Finished chunks are
// cached in outDir/chunks so an interrupted run can resume.
func Baseline(logPath, model, outDir string, chunkBytes, parallel, maxChunks int, task string) (Summary, error) {
	if task == "" {
		task = Task
	}
	chunks, err := Chunks(logPath, chunkBytes)
	if err != nil {
		return Summary{}, err
	}
	if maxChunks > 0 && maxChunks < len(chunks) {
		chunks = chunks[:maxChunks]
	}
	cdir := filepath.Join(outDir, "chunks")
	if err := os.MkdirAll(cdir, 0o755); err != nil {
		return Summary{}, err
	}
	start := time.Now()
	results := make([]chunkResult, len(chunks))
	var mu sync.Mutex
	var firstErr error
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, c := range chunks {
		p := filepath.Join(cdir, fmt.Sprintf("%03d.json", i))
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &results[i]) == nil {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, c string, p string) {
			defer wg.Done()
			defer func() { <-sem }()
			prompt := fmt.Sprintf("<log slice=\"%d of %d\">\n%s</log>\n\nWhat is significant in this slice?", i+1, len(chunks), c)
			var r cliResult
			var err error
			for attempt := 0; attempt < 3; attempt++ {
				if r, err = runClaude(baseArgs(model, chunkSystem), prompt, "", noCache); err == nil {
					break
				}
				time.Sleep(time.Duration(5*(attempt+1)) * time.Second)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("chunk %d: %w", i, err)
				}
				return
			}
			results[i] = chunkResult{Index: i, Result: r.Result, Usage: r.usage()}
			b, _ := json.MarshalIndent(results[i], "", "  ")
			os.WriteFile(p, b, 0o644)
			fmt.Fprintf(os.Stderr, "chunk %d/%d: %d input tokens\n", i+1, len(chunks), results[i].Usage.TotalInput())
		}(i, c, p)
	}
	wg.Wait()
	if firstErr != nil {
		return Summary{}, firstErr
	}

	var total Usage
	sort.Slice(results, func(a, b int) bool { return results[a].Index < results[b].Index })
	var merged strings.Builder
	for _, r := range results {
		total.add(r.Usage)
		fmt.Fprintf(&merged, "### slice %d of %d\n%s\n\n", r.Index+1, len(chunks), r.Result)
	}
	prompt := fmt.Sprintf("Findings from %d analysts (slices are in time order):\n\n%s\n\n%s", len(chunks), merged.String(), task)
	r, err := runClaude(baseArgs(model, reduceSystem), prompt, "", noCache)
	if err != nil {
		return Summary{}, fmt.Errorf("reduce: %w", err)
	}
	total.add(r.usage())
	s := Summary{Approach: "baseline: whole log in chunks (map-reduce)", Model: model, Usage: total,
		WallSec: time.Since(start).Seconds(), Chunks: len(chunks)}
	return s, writeReport(outDir, s, r.Result)
}

// Ask sends one prompt to Claude through the CLI (no tools, no settings) and
// returns the text answer and token usage.
func Ask(model, system, prompt string) (string, Usage, error) {
	r, err := runClaude(baseArgs(model, system), prompt, "")
	if err != nil {
		return "", Usage{}, err
	}
	return r.Result, r.usage(), nil
}
