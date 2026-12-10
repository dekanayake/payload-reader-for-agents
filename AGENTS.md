# AGENTS.md

Instructions for AI coding agents (Claude Code, Codex, Gemini CLI, Copilot, Cursor and others) working in this repo.

## What this is

`datamap` reads a large file once and builds a small SQLite index: a map of the record shapes in it. An agent reads the map and asks for only the records it needs, instead of reading the file. It handles text logs (`-format lines`), JSON lines (`jsonl`), SWIFT MT (`swift-mt`) and IATA Type B (`typeb`). See README.md for details.

## Build and test

```bash
go build -o bin/datamap ./cmd/datamap
go vet ./...
go test ./...          # includes integration tests in integration/ (~3 s)
go test -short ./...   # skips them
```

Run `gofmt -w` on Go files you change. A change to parsing or grouping needs an integration test in `integration/` with a fixture whose counts are known.

## Using the tool on a file

```bash
bin/datamap index -log FILE -db FILE.db [-format auto|lines|jsonl|swift-mt|typeb]
bin/datamap tool -db FILE.db overview '{}'          # start here
bin/datamap tool -db FILE.db list_templates '{"sort":"score"}'
```

Over MCP (stdio), start `bin/datamap mcp` with no arguments: call `index_file` with a file path first, then the query tools. `-allow DIR,DIR` limits which files it may read. Setup for each agent is in README.md, "Use it from an AI agent".

## Skills

- `.agents/skills/fix-parsing/SKILL.md`: repair template regexes that fell back to `\S+`, and find records the parser could not read. Use it after `index` reports fallback templates or unparseable records. Save regexes only through `datamap regex-set`, which checks them against every line.

## Do not

- Commit anything under `data/`, `runs/`, `bin/` or `*.db`: they are local datasets, results and build output.
- Edit `config/regex.json` by hand to mark entries `agent`, `claude` or `manual`.
