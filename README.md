# payload-reader-for-agents

**Let AI agents read huge logs, JSON files and message payloads (SWIFT MT, airline Type B) without reading the whole file.**

A 25 MB log is about **16.5 million tokens**, far more than any model's context window. `datamap`, the command in this repo, reads the file once, without AI, and builds a small map of every kind of record in it. The agent reads the map, then asks for only the records it needs.

## Why use it

- **About 130× fewer tokens.** On a real 25 MB supercomputer log with 19 known failure types, an agent with these tools found **17 of 19 using 125K tokens** (Opus 5.5, $0.30). Sending the whole log in chunks found **6 of 19 using 16.5M tokens** (Haiku 5.5, $4.79). The two runs used different models, so compare the token counts rather than the prices. See [Results](#results).
- **Rare events aren't lost.** Every distinct kind of message is its own row in the map, even if it appears once. When the whole log was summarized in chunks, the rare failures were dropped when the summaries were merged.
- **Exact numbers, not estimates.** Counts come from the index, not from the model reading text: `field_values` counts are exact for up to 300,000 records. With these tools, Opus 5.5 scored 29/29 on GitHub event counts and 22/22 on planted SWIFT problems.
- **One tool, four input types.** Text logs, JSON lines, SWIFT MT and IATA Type B, with the same tools for all of them. Odd records (malformed JSON, truncated messages, missing fields) show up as their own small groups.
- **Works with any agent.** The tools are served over MCP (the standard way to connect tools to AI agents) and from the command line. The repair skill uses the open `SKILL.md` format, and `AGENTS.md` tells coding agents how to work in the repo.
- **Fast, local and repeatable.** Building the index uses no AI and no network: the 25 MB test log takes under 3 seconds, and the same file always gives the same map. Only the records the agent asks for are sent to the model.
- **Checked.** Each text-log pattern is tested against every line it covers. Integration tests cover all four input types, the MCP server and the database commands.

## What it builds

`datamap` builds a small index in three parts:

1. **Templates.** Every line is grouped by its "shape" with the [Drain](https://jiemingzhu.github.io/pub/pjhe_icws2017.pdf) algorithm. Changing values (numbers, IDs, IPs, timestamps) become `<*>`. 145,958 lines become **162 templates** in about 2 seconds.
2. **Regexes.** Each template also gets a typed regex (`int`, `ip:port`, `datetime`, `enum`, node-ID shape, …) that pulls the values out as named fields. It is checked against every line, and the result is kept in an editable config file.
3. **Tools.** An MCP server lets an agent read the template map first, then fetch only the lines it needs, by template ID, time range, field value or regex.

JSON lines, SWIFT MT and Type B are grouped by their fields instead of by words (see the table).

**Supported inputs** (`index -format …`):

| format | input | grouped by | values read with |
|---|---|---|---|
| `lines` (default) | text logs, one event per line | Drain templates | a typed regex per template |
| `jsonl` | JSON lines (one object per line) | kind fields + field set ("shapes") | JSON paths, e.g. `repo.name` |
| `swift-mt` | SWIFT FIN MT messages (multi-line, `{1:…}{2:…}{4:` … `-}`) | message type + tags present | tags, e.g. `:32A:amount` |
| `typeb` | airline IATA Type B teletype (MVT, LDM, CPM, DIV, …) | message type + elements present | elements, e.g. `DL.code` |

---

## Contents

- [Install](#install) (and [uninstall](#uninstall))
- [Quick start](#quick-start)
- [JSON files (JSON lines)](#json-files-json-lines)
- [Multi-line text messages (SWIFT MT, airline Type B)](#multi-line-text-messages-swift-mt-airline-type-b)
- [Use it from an AI agent](#use-it-from-an-ai-agent)
- [Scaling to very large files](#scaling-to-very-large-files)
- [Commands](#commands)
- [Agent tools](#agent-tools)
- [Template regexes and the config file](#template-regexes-and-the-config-file)
- [Database: info, backup, restore, export, reset](#database-info-backup-restore-export-reset)
- [Benchmark](#benchmark)
- [Results](#results)
- [Security](#security)
- [Tests](#tests)
- [How it works](#how-it-works)
- [Limitations](#limitations)
- [License](#license)

---

## Install

**macOS and Linux, one line** (installs to `~/.local/bin`, no `sudo`; checks the SHA-256 checksum before installing):

```bash
curl -fsSL https://raw.githubusercontent.com/dekanayake/payload-reader-for-agents/main/install.sh | sh
datamap index -log your.log -db your.db        # text log; add -format jsonl|swift-mt|typeb for other inputs
datamap tool -db your.db overview               # the map an agent reads first
```

Options go after `sh -s --`: `--version v0.1.0` for a specific release, `--dir DIR` for another folder.

**Homebrew** (macOS and Linux):

```bash
brew tap dekanayake/payload-reader-for-agents https://github.com/dekanayake/payload-reader-for-agents
brew install dekanayake/payload-reader-for-agents/datamap
```

**Windows:** download `datamap_<version>_windows_amd64.zip` (or `_arm64`) from [Releases](https://github.com/dekanayake/payload-reader-for-agents/releases), unzip, and put `datamap.exe` in a folder on your `PATH`.

**With Go 1.26 or newer:**

```bash
go install github.com/dekanayake/payload-reader-for-agents/cmd/datamap@latest
```

**From source** (needed for the benchmarks and test data scripts):

```bash
git clone https://github.com/dekanayake/payload-reader-for-agents.git
cd payload-reader-for-agents
go build -o bin/datamap ./cmd/datamap
```

Only for the Claude-powered parts (`bench-*`, `fix-regex`): the [Claude Code CLI](https://code.claude.com) (`claude`), logged in.

**Check a download** (optional): every release archive has signed build provenance, which proves it was built by this repo's release workflow from the tagged commit:

```bash
gh attestation verify datamap_0.1.0_darwin_arm64.tar.gz --repo dekanayake/payload-reader-for-agents
```

### Uninstall

`datamap` is one file with no settings or background service. The MCP server keeps the indexes it makes in your cache folder (`~/Library/Caches/datamap` on macOS, `~/.cache/datamap` on Linux); the install script's `--purge` deletes them, or delete the folder yourself. Indexes, regex configs and exports you made with `-db`/`-out` are your files, and uninstalling never deletes those.

| installed with | uninstall |
|---|---|
| install script | `curl -fsSL https://raw.githubusercontent.com/dekanayake/payload-reader-for-agents/main/install.sh \| sh -s -- --uninstall --purge` (`--purge` also deletes the MCP server's indexes; add `--dir DIR` if you used one) |
| Homebrew | `brew uninstall datamap && brew untap dekanayake/payload-reader-for-agents` |
| Windows | delete `datamap.exe` |
| `go install` | `rm "$(go env GOPATH)/bin/datamap"` |
| from source | delete the cloned folder |

If you connected it to an agent, also remove the MCP entry: `claude mcp remove datamap`, `codex mcp remove datamap`, or delete the `datamap` entry from the client's JSON file.

## Quick start

```bash
# 1. Get a test log: a 25 MB slice of the public BGL supercomputer log (Loghub).
#    Downloads 57 MB once and writes data/bgl_25mb.log + hidden labels in data/ground_truth/.
scripts/get-bgl.sh

# 2. Build the index (templates + regexes). Any text log works; one record per line,
#    indented lines are attached to the line above (stack traces).
bin/datamap index -log data/bgl_25mb.log -db data/bgl_25mb.db
#  indexed 26214376 bytes, 145958 lines, 145958 records -> 162 templates in 1.9s
#  regexes: 0 from config, 160 inferred, 2 fallback (slots widened to \S+; run fix-regex) ...

# 3. Look at the map, the same view an agent gets first.
bin/datamap tool -db data/bgl_25mb.db overview

# 4. Drill down with any tool (name + JSON arguments).
bin/datamap tool -db data/bgl_25mb.db get_samples    '{"id":69,"n":3}'
bin/datamap tool -db data/bgl_25mb.db param_values   '{"id":1}'
bin/datamap tool -db data/bgl_25mb.db template_regex '{"id":1}'
bin/datamap tool -db data/bgl_25mb.db extract        '{"id":1,"fields":["s2","s6"],"n":5}'
bin/datamap tool -db data/bgl_25mb.db grep           '{"pattern":"kernel panic","limit":5}'
```

The index stores the absolute path of the log, so keep the log where it was when you indexed it.

## JSON files (JSON lines)

For files with one JSON object per line, index with `-format jsonl`. Words don't describe JSON well, so records are grouped by **shape** instead:

- **Kind fields** are found automatically from the first 5,000 records. These are short string fields with 2–20 distinct values, no digits or spaces, at most 3 levels deep, and present in at least 1% of records. On GH Archive they were `type`, `payload.action`, `payload.ref_type`, `payload.issue.state`, `payload.pull_request.state` and `payload.pull_request.mergeable_state`.
- **Field set:** each record is flattened to paths (`payload.commits[].author.name`; arrays use their first item). Records with the same kind values join a shape when their field sets overlap by at least `-json-sim` (Jaccard, default 0.8).
- Each shape is described by its kind values and field count, plus how it differs from the main shape of the same kind. Example: `vs main T7: +payload.pull_request.head.repo -payload.pull_request.head.repo.archive_url …` shows schema drift directly in the map.
- The timestamp comes from the first field named `created_at`, `timestamp`, `@timestamp`, `time`, `ts`, `date`, `datetime` or `event_time`.
- Lines that aren't valid JSON go to one `(invalid JSON)` template.

```bash
scripts/get-gharchive.sh            # one hour of GitHub events (26 MB, 11,351 events) -> data/gharchive/gh_25mb.jsonl
bin/datamap index -format jsonl -log data/gharchive/gh_25mb.jsonl -db data/gharchive/gh.db
#  indexed 26129991 bytes, 11351 JSON records -> 51 shapes in 736ms

bin/datamap tool -db data/gharchive/gh.db overview
bin/datamap tool -db data/gharchive/gh.db field_values '{"path":"repo.name","top":5}'          # exact counts, all records
bin/datamap tool -db data/gharchive/gh.db field_values '{"id":7,"path":"payload.pull_request.merged"}'
bin/datamap tool -db data/gharchive/gh.db schema       '{"id":47,"prefix":"payload.pull_request.head"}'
bin/datamap tool -db data/gharchive/gh.db get_samples  '{"id":29,"n":2,"fields":["repo.name","payload.size"]}'
bin/datamap tool -db data/gharchive/gh.db extract      '{"id":29,"fields":["repo.name","payload.ref"],"n":5}'
```

JSON-only tools: **`schema`** (a shape's paths with type, % present and an example) and **`field_values`** (top values of one path, in one shape or across all records; exact up to 300,000 records, sampled beyond; `where` filters by field). `get_samples` and `get_context` show compact `path=value` pairs. `extract` takes field paths. Regexes (`template_regex`, `check-regex`, `fix-regex`) apply to text logs only.

## Multi-line text messages (SWIFT MT, airline Type B)

Some feeds are text but not one-event-per-line: each message spans several lines, and each line starts with a tag. datamap splits the file into messages, parses each into tagged fields, and then groups them exactly like JSON (kind field = message type, shape = set of tags present). The JSON tools (`schema`, `field_values`, `extract`, `get_samples`) work on them unchanged.

| `-format` | message starts at | fields |
|---|---|---|
| `swift-mt` | a line starting `{1:` | `msgtype` (MT103…), `sender`, `receiver`, `priority`, block 3 as `{3}121` etc., every block-4 tag as `:20:`, `:32A:`… (`:32A:` also split into `:32A:date`, `:32A:ccy`, `:32A:amount`), trailer as `{5}` |
| `typeb` | a priority + address line (`QU HDQOOXQ LHRKOXQ`) | `priority`, `to`, `from`, `msgtype` (MVT, LDM, CPM, DIV…), `flight` (+ `flight.airline`, `.number`, `.day`, `.reg`, `.rest`, or `flight.malformed`), elements `AD`, `AA`, `EA`, `DL` (+ `DL.code`, `DL.time`), `PX`, `SI`, `-dest` lines |

Type B timestamps are only day + time (`DDHHMM`), so pass the month with `-base-month YYYY-MM`.

```bash
bin/datamap index -format swift-mt -log data/synth/swift_25mb.txt -db data/synth/swift.db
bin/datamap index -format typeb -base-month 2026-11 -log data/synth/typeb_25mb.txt -db data/synth/typeb.db

# exact counts with filters: path=value, path~text (contains), path (present), !path (missing)
bin/datamap tool -db data/synth/swift.db field_values '{"path":":59:","where":["msgtype=MT103"]}'   # "... field missing in 17"
bin/datamap tool -db data/synth/swift.db field_values '{"path":":20:","top":5}'                     # duplicate references
bin/datamap tool -db data/synth/typeb.db field_values '{"path":"flight.rest","where":["DL.code=75"]}'
```

`field_values` also reports how many values occur more than once, which shows duplicates directly.

**Shapes and required fields:** once a shape has 50 records, any field present in ≥ 99% of them counts as required, and a record missing a required field goes to another shape. Without this rule, one missing tag among 15 barely changes the overlap score, so the record would stay hidden. A record that arrives before its shape reaches 50 records can still join it, so shape counts for rare problems can be slightly low. `field_values` with `where`/`!path` gives exact numbers.

### Test data (synthetic)

Real SWIFT and airline traffic is not public, so `cmd/gensynth` writes **synthetic** files that follow the published layouts. Every bank code (`ZY…`), airline code, registration, account and name is made up. Known problems are mixed in, and an answer key is written alongside:

```bash
go build -o bin/gensynth ./cmd/gensynth
bin/gensynth -format swift-mt -out data/synth/swift_25mb.txt -truth data/synth/swift_truth.json   # 71,093 messages, 25.8 MB
bin/gensynth -format typeb    -out data/synth/typeb_25mb.txt -truth data/synth/typeb_truth.json   # 270,082 messages, 25.9 MB
```

| file | planted problems |
|---|---|
| SWIFT | 17 MT103 without `:59:` beneficiary · 23 amounts with `.` instead of `,` · 12 reused `:20:` references · 40 MT199 cancellation requests from one bank in 10 minutes · 9 messages without the `{5:}` trailer · 31 MT202 COV without UETR `{121:}` · 5 messages without block 2 |
| Type B | 37 diversions (DIV) · 14 malformed flight lines · 21 departures without EA · 6 unknown message id `MV7` · 60 FRA departures delayed with code 75 (de-icing) in 3 hours |

## Use it from an AI agent

`datamap` talks to agents over MCP (Model Context Protocol, the open standard most AI agents use for tools). Add the server once; the agent then indexes whatever file you ask about with the `index_file` tool, so there is no per-file setup:

> *"Index /var/log/app/server.log and tell me what went wrong between 10:00 and 11:00: what failed, where, how often, and the likely cause."*

The server is the command `datamap mcp` over stdio. Use the full path from `which datamap` if the agent can't find it (desktop apps often don't see `~/.local/bin`).

**Claude Code:**
```bash
claude mcp add datamap -- datamap mcp
```

**Codex** (CLI, IDE extension and app share this):
```bash
codex mcp add datamap -- datamap mcp
```
or in `~/.codex/config.toml`:
```toml
[mcp_servers.datamap]
command = "datamap"
args = ["mcp"]
```

**VS Code (GitHub Copilot)**, in `.vscode/mcp.json`:
```json
{ "servers": { "datamap": { "type": "stdio", "command": "datamap", "args": ["mcp"] } } }
```

**Cursor** (`.cursor/mcp.json`), **Gemini CLI** (`~/.gemini/settings.json`), **Claude Desktop** (`claude_desktop_config.json`), **Windsurf** and most other clients:
```json
{ "mcpServers": { "datamap": { "command": "datamap", "args": ["mcp"] } } }
```

Options, added after `mcp` in any of the above:

| option | what it does |
|---|---|
| `-allow DIR,DIR` | Only files under these folders may be indexed or opened (symlinks are resolved first). Recommended when the agent also reads untrusted text, see [Security](#security). |
| `-db FILE` | Start with this index already open. |
| `-index-dir DIR` | Where `index_file` keeps indexes. Default: your cache folder, `~/Library/Caches/datamap/indexes` on macOS and `~/.cache/datamap/indexes` on Linux. |

Indexes are reused while a file is unchanged, and rebuilt when its size or modification time changes. `list_indexes` shows them and `open_index` switches between them.

**Agents without MCP** can call the same tools from the shell: `datamap tool -db FILE NAME '{"json":"args"}'`, after `datamap index -log FILE -db FILE -format auto`.

**Skill and agent instructions.** The repair skill is at `.agents/skills/fix-parsing/SKILL.md`, in the open `SKILL.md` format. `.claude/skills/fix-parsing` is a symlink to it, so Claude Code finds it too. If your agent looks for skills somewhere else (for example `.github/skills/`), link or copy the folder there. `AGENTS.md` has build, test and usage notes for coding agents; `CLAUDE.md` imports it.

## Scaling to very large files

Measured on a 12-core laptop (Apple SSD, 17 GB RAM):

| test | data | time | speed |
|---|---|---|---|
| `datamap index` today (one core: Drain + regex check + SQLite row per line) | BGL 743 MB, 4,747,963 lines | 90 s | 8.3 MB/s |
| one `rg` pass with all 359 template regexes, 14 files in parallel | 10.4 GB (14 × BGL), 66,471,482 lines | 6.4 s | **1.6 GB/s** (~190 MB/s per core), 100% of lines matched |

The second row is the plan for large files. Learn templates from a random sample. Match every line against those known templates with a fast multi-pattern scan in parallel, storing only counts and offsets. Run full Drain only on the lines no template matches (about 1% with a 1% sample). Sampling alone isn't enough: in BGL, a 10% sample still missed a real failure that appears on 1 line.

At 1.6 GB/s, 1 TB takes about 10 minutes. 5 minutes needs about 3.3 GB/s: roughly 18–24 cores and storage that sustains that read speed. These figures are a best case: the 10.4 GB fit in RAM (so the disk was barely tested), the content repeated, `rg` only counted matches, and there were no leftovers. The parallel scanner is not built into datamap yet.

## Commands

| command | what it does |
|---|---|
| `version` | Print the version. |
| `index -log FILE -db FILE [-regex-config config/regex.json] [-sim 0.8] [-depth 4] [-max-children 100]` | Build the index: Drain templates, per-line positions, scores, regexes. Overwrites `-db`. |
| `index -format auto\|jsonl\|swift-mt\|typeb -log FILE -db FILE [-json-sim 0.8] [-base-month YYYY-MM]` | Build a field-based index (shapes instead of templates, no regexes). `-base-month` is for Type B, whose timestamps have no month. |
| `tool -db FILE NAME '{json}'` | Run one agent tool from the shell. |
| `mcp [-db FILE] [-allow DIR,DIR] [-index-dir DIR]` | MCP server on stdio for any MCP client; the agent picks files with `index_file`. See [Use it from an AI agent](#use-it-from-an-ai-agent). |
| `check-regex -db FILE` | Test every line against its template's regex and report misses. Text-log indexes only, like the next three; on other formats they refuse. |
| `regex-todo -db FILE [-id N]` | Show fallback templates with sample lines and the lines their regex rejected. |
| `regex-set -db FILE -id N -regex RE [-source agent\|claude\|manual]` | Test a regex on every line of template N; save it only if all of them match. |
| `fix-regex -db FILE [-fix-model claude-opus-5-5] [-id N] [-max 20]` | Ask Claude (headless `claude -p`) for better regexes for fallback templates. |
| `db-info / db-backup / db-restore / db-export / db-reset` | See [Database](#database-info-backup-restore-export-reset). |
| `bench-agent -db FILE -model M -out DIR [-task FILE]` | Benchmark: Claude investigates through the tools. `-task` replaces the default question. |
| `bench-baseline -log FILE -model M -out DIR [-chunk-bytes 160000] [-parallel 8] [-task FILE]` | Benchmark: send the whole log in chunks, then merge. |

`bin/gensynth -format swift-mt\|typeb -out FILE -truth KEY.json [-mb 25] [-seed 42]` writes synthetic test files with planted problems (build it with `go build -o bin/gensynth ./cmd/gensynth`).

**Drain settings:** `-sim` is how similar two lines must be to share a template (0–1; higher means more, smaller templates). `-depth` is how many leading tokens route lines through the tree (depth − 2). `-max-children` caps the branches per tree node.

## Agent tools

Each tool returns short plain text (cheaper than JSON), capped at about 12K characters. The first three choose the file; the rest work on the open index.

| tool | answers |
|---|---|
| `index_file` | Index a file by path (format detected, or `format=`), make it the open index and return its overview. Reuses the index if the file is unchanged. |
| `open_index` | Switch to an index made earlier. |
| `list_indexes` | The indexes made so far, the file each came from, and which is open. |
| `overview` | Size and time range, plus the **whole template map** when there are ≤ 300 templates (otherwise the top 10). |
| `list_templates` | Templates sorted by `score` (severity words + rarity + burstiness + late first appearance), `count`, `rare` or `first_seen`; `contains=` filters by text. |
| `get_samples` | Real lines of one template, spread evenly over time or within a time range. Field-based indexes show compact `path=value` pairs (`fields=` picks them). |
| `get_context` | The lines around one occurrence, each tagged with its template. |
| `param_values` | For each `<*>` slot, the most common values (which nodes, codes, files). Text logs only. |
| `timeline` | Counts over time for up to 8 templates. |
| `co_occurring` | Templates that appear near a template's occurrences, as candidate causes and effects. |
| `template_regex` | A template's regex, its slot types, match rate and one parsed example. Text logs only. |
| `extract` | A table of chosen fields: regex slots (`s0`, `s1`…) for text logs, field paths for the other formats. |
| `schema` | Field-based indexes: a shape's fields with type, % of records that have it, and an example. |
| `field_values` | Field-based indexes: exact top values of one field, in one shape or all records, with `where` filters (`path=value`, `path~text`, `path`, `!path`). Also reports how many records lack the field and how many values repeat. |
| `grep` | Regex search over the raw log, optionally within a time range. The fallback for things templates don't capture. |

Lines are fetched by byte offset (where each line starts in the file), which is stored at index time. Only `grep` reads the whole file.

## Template regexes and the config file

When you run `index`, each `<*>` slot gets a pattern inferred from up to 200 sample values:

`int` → `float` → `ipv4` → `ip:port` → `datetime` → `hex` → `enum` (a few fixed words) → `shape` (e.g. `[A-Za-z0-9_]+-[A-Za-z0-9_]+:…`) → `\S+`

Every regex is then tested against **all** lines of its template. If a slot rejects a real value, only that slot is widened to `\S+` and the template is marked **`fallback`**. Every line still matches; that slot just isn't parsed precisely.

All regexes are written to **`config/regex.json`**, one entry per template text:

```json
{
  "template": "<*> <*> <*> <*> <*> RAS KERNEL INFO data cache <*> parity error detected. attempting to correct",
  "regex": "^\\s*(?P<s0>-?\\d+)\\s+ ... (?P<s5>(?:flush|search))\\s+parity\\s+error ...$",
  "slots": "s0=int(after \"^\") ... s5=enum(after \"cache\")",
  "source": "claude",
  "verified_lines": 13929,
  "verified_matched": 13929
}
```

| `source` | meaning | on the next `index` |
|---|---|---|
| `inferred` | Generated automatically and matched every line. | Regenerated. |
| `fallback` | Some slots widened to `\S+`. | Regenerated. Fix with the options below. |
| `agent` | Written by an AI agent through `regex-set` (the default source), then verified on every line. | **Reused** if it still matches every line. |
| `claude` | Written by Claude through `fix-regex`, then verified on every line. | **Reused** if it still matches every line. |
| `manual` | Written by a person (via `regex-set -source manual`). | **Reused** if it still matches every line. |

Entries are keyed by template text, not ID, so a fix carries over to future logs with the same message shapes.

### Fixing fallback templates

You have three options, and all of them save through the same every-line check.

```bash
# A. Automatic: Claude writes them (headless, needs the Claude Code CLI), Go verifies, retries up to 3 times.
bin/datamap fix-regex -db data/bgl_25mb.db

# B. Interactive: any agent follows the skill .agents/skills/fix-parsing/SKILL.md
#    (in Claude Code: /fix-parsing). Its regexes are saved with source "agent".
#    On a jsonl / swift-mt / typeb index the skill instead walks through parsing problems
#    ((unparseable), (no block 2), flight.malformed, missing fields) and where to fix the parser.

# C. By hand.
bin/datamap regex-todo -db data/bgl_25mb.db                 # what needs fixing, with example lines
bin/datamap regex-set  -db data/bgl_25mb.db -id 149 -source manual -regex '^\s*(?P<s0>...)...$'
bin/datamap check-regex -db data/bgl_25mb.db                # expect 100%
```

`regex-set` rejects a regex that doesn't compile, that changes the named groups (`s0…sN`, same order), or that misses even one line. Nothing is saved in those cases.

## Database: info, backup, restore, export, reset

The index (`*.db`) is a single SQLite file built entirely from the log, so you can always rebuild it with `index`. `config/regex.json` is **not** rebuilt from anything: it holds the Claude and manual regex fixes. Backups include both.

```bash
# What's in it: size, row counts, metadata, regex sources
bin/datamap db-info -db data/bgl_25mb.db

# Backup: consistent snapshot (SQLite VACUUM INTO) + copy of the regex config
bin/datamap db-backup -db data/bgl_25mb.db                   # -> backups/bgl_25mb-YYYYMMDD-HHMMSS.db
                                                            #    backups/regex-YYYYMMDD-HHMMSS.json
bin/datamap db-backup -db data/bgl_25mb.db -out /some/dir

# Restore (checks the file is a datamap index first)
bin/datamap db-restore -db data/bgl_25mb.db -from backups/bgl_25mb-20261209-153259.db
bin/datamap db-restore -db data/bgl_25mb.db -from backups/bgl_25mb-20261209-153259.db \
                      -from-config backups/regex-20261209-153259.json      # also restore regexes

# Export as plain files
bin/datamap db-export -db data/bgl_25mb.db                   # -> export/meta.json, templates.csv, regex_misses.csv
bin/datamap db-export -db data/bgl_25mb.db -records          # + records.csv (one row per log line: template, offset, time)

# Clear / reset: deletes the index file. The log and config/regex.json are not touched.
bin/datamap db-reset -db data/bgl_25mb.db -yes               # refuses without -yes
bin/datamap index -log data/bgl_25mb.log -db data/bgl_25mb.db  # rebuild

# Full reset, including the regex fixes. Back up first; this loses Claude/manual regexes.
bin/datamap db-backup -db data/bgl_25mb.db
rm config/regex.json
```

The same operations with the `sqlite3` CLI, if you prefer:

```bash
sqlite3 data/bgl_25mb.db "VACUUM INTO 'backups/manual.db'"                  # backup
sqlite3 -header -csv data/bgl_25mb.db "SELECT * FROM templates" > templates.csv  # export
sqlite3 data/bgl_25mb.db "SELECT id, count, template FROM templates ORDER BY count DESC LIMIT 10"
```

Tables: `meta` (key/value), `templates` (one row per template: counts, times, score, regex), `records` (one row per log record: template, byte offset, length, unix time), `regex_misses` (lines a fallback template's inferred regex rejected).

## Benchmark

Both benchmarks call Claude through `claude -p` with no built-in tools, no settings and no CLAUDE.md, and record the exact token counts the CLI reports.

```bash
scripts/get-bgl.sh
bin/datamap index -log data/bgl_25mb.log -db data/bgl_25mb.db

# SWIFT / Type B benchmark (synthetic)
bin/datamap bench-agent -db data/synth/swift.db -model claude-opus-5-5 -task tasks/swift.txt -out runs/swift-agent-opus
scripts/grade_checks.py data/synth/swift_truth.json runs/swift-*/report.md

# JSON benchmark
scripts/get-gharchive.sh
bin/datamap index -format jsonl -log data/gharchive/gh_25mb.jsonl -db data/gharchive/gh.db
bin/datamap bench-agent -db data/gharchive/gh.db -model claude-opus-5-5 -task tasks/gharchive.txt -out runs/gh-agent-opus
scripts/grade_gh.py runs/gh-*/report.md

# Agent with only the datamap tools
bin/datamap bench-agent -db data/bgl_25mb.db -model claude-opus-5-5 -out runs/agent-opus

# Whole log: ~164 chunks of 160 KB (kept under 100K tokens each), then one merge call.
# Finished chunks are cached in OUT/chunks, so an interrupted run resumes.
# Uses ~16.5M input tokens. On a Claude subscription this can use up a 5-hour usage limit.
bin/datamap bench-baseline -log data/bgl_25mb.log -model claude-haiku-5-5 -out runs/baseline-haiku

# Score: how many of the 19 hidden alert types each final answer names
scripts/grade.sh runs/*/report.md
```

Each run writes `report.md` (answer and token table), `summary.json`, and for agents `transcript.jsonl` plus `transcript-tools.txt` (every tool call).

## Results

### Text logs: BGL

Test log: a 25 MB slice of BGL (145,958 lines, 2005-09-29 to 2005-10-29) containing 19 labeled alert types, from 7,006 occurrences down to 1. Run on 2026-12-09. Token counts come from the Claude Code CLI; costs are list prices.

| run | model | total input tokens | output | cost | alert types found |
|---|---|---|---|---|---|
| agent v1 (agent read only the top-25 list) | Haiku 5.5 | 54,743 | 5,726 | $0.0066 | 13/19 |
| agent v3 (full map in `overview`) | Haiku 5.5 | 96,294 | 8,672 | $0.0098 | 13/19 |
| agent v2 | Opus 5.5 | 84,563 | 4,133 | $0.246 | 15/19 |
| agent v3 (full map in `overview`) | Opus 5.5 | 124,978 | 4,157 | $0.297 | **17/19** |
| whole log, 164 chunks + merge | Haiku 5.5 | 16,567,170 | 232,046 | $4.79 | 6/19 |

### JSON: GH Archive, 2015-01-01 15:00–16:00 (11,351 events, 26 MB)

The task (`tasks/gharchive.txt`) asks for exact numbers: count per event type, top 5 repos, top 3 users, pull request counts per action plus merged, and unusual records. `scripts/grade_gh.py` scores 29 checks against answers computed directly from the file.

| run | model | total input tokens | output | cost | score |
|---|---|---|---|---|---|
| agent + datamap tools | Haiku 5.5 | 46,808 | 4,249 | $0.0051 | 28/29 |
| agent + datamap tools | Opus 5.5 | 43,357 | 2,634 | $0.152 | 29/29 |

These runs used an earlier index in which both models reported 35 pushes without commits; the true number is 43. 8 pushes with an empty commit list had been merged into the main PushEvent shape. The required-field rule (see the messages section) now puts them in their own shape (35 + 8). The grader checks that the anomaly is mentioned, not its count.

### Multi-line text messages: synthetic SWIFT MT and Type B (≈ 26 MB each)

Tasks: `tasks/swift.txt`, `tasks/typeb.txt`. Graded with `scripts/grade_checks.py`: a check passes when one line of the answer names the item and gives the exact number.

| file | run | total input tokens | output | score |
|---|---|---|---|---|
| SWIFT (71,093 msgs) | whole file, estimated (1.44 bytes/token) | ~17.9 million | — | not run |
| | agent, Haiku 5.5 | 72,104 | 7,008 | 18/22 |
| | agent, Opus 5.5 | 175,120 | 4,752 | **22/22** |
| Type B (270,082 msgs) | whole file, estimated (1.20 bytes/token) | ~21.6 million | — | not run |
| | agent, Haiku 5.5 | 197,552 | 7,904 | 13/15 |
| | agent, Opus 5.5 | 86,777 | 3,382 | 14/15 |

Opus found every planted SWIFT problem with exact counts. On Type B it found 18 of the 21 departures missing EA: 3 arrived before their shape reached 50 records and stayed hidden. It also reported one false "burst" that was really a pattern in shape creation times. Haiku counted delays by the sender address instead of the departure station, and on SWIFT it reported shape counts instead of exact ones.

### How to read the log results

- "Found" means the final answer names the failure (phrase match, `scripts/grade.sh`). It measures detection only. It does not penalize false alarms or check whether counts and causes are correct.
- The whole-log chunk notes, before merging, contained 17/19. The merge step lost the rare ones. The template map avoids that, because every rare message is already its own row.
- Each setup ran once. The tool design was changed (v1 → v3) after looking at which alerts were missed, so the v3 scores are somewhat optimistic.

## Security

- **Local only.** Indexing and the tools make no network calls. The MCP server talks over stdio (standard input/output with the agent that started it); it does not open a port.
- **Logs are untrusted text.** The tools return raw lines to the agent, and a log can contain text written by anyone (user agents, error messages, payload fields). An agent could treat such text as instructions (prompt injection). Give an agent that reads untrusted logs only the tools it needs. `fix-regex` and the benchmarks run `claude` with no built-in tools for this reason, and every regex an agent proposes is checked against every line before it is saved.
- **The agent chooses which files to read.** `index_file` reads any file you can read, and the tools then show its contents to the agent. Your MCP client normally asks before each tool call, but if the agent also reads untrusted text (a log, a web page), start the server with `-allow DIR,DIR` so only those folders can be read. The check resolves symlinks and `..` first, and also applies to `open_index`.
- **Only open indexes you built.** An index stores the path of the file it was built from, and the tools read that file. An index from someone else could point at another file on your machine (`-allow` blocks this too).
- **Indexes contain your data.** Template text and JSON example values come from the file. Treat `.db` files, exports and backups like the log itself. The folder where the MCP server keeps indexes is created readable only by you (mode 700).
- **Releases** are built by GitHub Actions from the tagged commit, with checksums and signed build provenance (see [Install](#install)). The workflows pin every action to a commit and get only the permissions they need. CI runs `govulncheck` (known vulnerabilities in Go and the dependencies) and `shellcheck` on every push.

Report a vulnerability privately: see [SECURITY.md](SECURITY.md).

## Tests

```bash
go test ./...                 # everything, including integration tests (~3 s)
go test -short ./...          # skip integration tests
go test ./integration/ -v     # integration tests, one line per check
```

`integration/` builds the real `datamap` binary, writes one small file per input type with known counts, indexes it and checks the answers through the CLI and through the MCP server over stdio:

| Fixture | Format | What it checks |
|---|---|---|
| plain text log | `lines` | template counts, score/rare ranking, `param_values`, stack traces kept in one record, `get_context`, `timeline`, `co_occurring`, regex + `extract` + `grep` agree, `check-regex` 100% |
| text log with JSON payloads | `lines` | compact JSON as one slot, pretty-printed JSON kept in one record, key-order splitting (known limitation), every record matches its regex |
| JSON lines | `jsonl` | shapes per kind field, odd shape flagged, malformed lines kept, exact `field_values` with `where`, nested and array paths in `schema`, `extract` by path |
| SWIFT MT | `swift-mt` | shapes per message type, `:32A:` split into date/currency/amount, missing `:59:` found with `!path`, multi-line tag values |
| Type B | `typeb` | MVT/LDM/DIV shapes, truncated message flagged, `field_values` on `SI` and airline |

Every fixture also runs through `db-info`, `db-export`, backup/reset/restore, re-indexing (same result twice) and the MCP server (all 12 tools listed, answers match the CLI). Fixtures are generated in `integration/fixtures_test.go` without randomness, so each expected number can be read off the generator.

## How it works

```
log file ──► mask (tokens with digits, long hex → <*>) ──► Drain tree ──► template id per line
   │                                                                          │
   └──────────── byte offset + timestamp per line ─────────────────────► SQLite index
                                                                              │
              regex per template (typed slots, verified on all lines) ◄───────┤
                                                                              │
   agent ◄── MCP tools: overview → samples / params / timeline / context / extract / grep
```

- **Masking:** any token containing a digit, or a long hex string, becomes `<*>` before grouping.
- **Drain:** routes a line by its token count, then by its first tokens (`depth − 2`), then joins the most similar template if similarity ≥ `-sim`. Similarity is the share of the line's real (unmasked) words that equal the template's. Positions that differ become `<*>`.
- **Score:** `2×severity + log10(total/count) + burstiness + 0.5 if first seen after the first 20% of the log`.
- **Timestamps** recognized: ISO `YYYY-MM-DD hh:mm:ss`, BGL `YYYY-MM-DD-hh.mm.ss`, 10-digit unix seconds, syslog `Mon dd hh:mm:ss`.

## Limitations

- Text logs (`lines`) are one record per line; only *indented* continuation lines, and lines made only of closing brackets (the `}` that ends a pretty-printed JSON payload), are joined to the line above.
- In text logs, a JSON payload written with spaces (`{"a": 1, "b": 2}`) is split into tokens, so the same event with its keys in a different order becomes a different template. Counts still add up across them. Compact JSON (`{"a":1}`) is one token. When the whole line is JSON, use `-format jsonl`. SWIFT MT and Type B have their own message splitters; other multi-line formats need a new `Format` in `internal/textmsg` or a pre-processing step.
- Lines are cut at 64 tokens before grouping, so detail past that point isn't parsed into slots.
- Field-based shapes merge records whose field sets overlap by ≥ 0.8. Missing a field that 99% of a shape has splits a record out, but only once the shape has 50 records, so a few early outliers can hide in a big shape. `field_values` with `where` / `!path` gives exact counts. Raise `-json-sim` to split more finely.
- JSON support is for JSON lines (one object per line). A single big JSON array or pretty-printed JSON needs converting first, e.g. `jq -c '.[]' file.json > file.jsonl`.
- Drain needs tuning per log family. `-sim 0.8` worked here; lower values merge unrelated short messages.
- Regex slot types are inferred from samples. Rare variants cause `fallback` templates, which you repair with the options above.
- The benchmarks are single runs; LLM answers vary between runs. The graders are pattern-based and only spot-checked by hand.
- The SWIFT and Type B files are synthetic, generated by `cmd/gensynth` with problems planted by the same author as the tool. Real traffic will be messier.
- The indexer runs on one core (about 8.3 MB/s); see [Scaling](#scaling-to-very-large-files).

## Data

GH Archive data is from [gharchive.org](https://www.gharchive.org/) (public GitHub events); `scripts/get-gharchive.sh` downloads it.

BGL is from [Loghub](https://github.com/logpai/loghub) (He et al., *Loghub: A Large Collection of System Log Datasets for AI-driven Log Analytics*, ISSRE 2023), downloaded from Zenodo record 8196385. It isn't included in this repository; `scripts/get-bgl.sh` downloads it.

## License

Copyright 2026 Duminda Ekanayake. Licensed under the [Apache License, Version 2.0](LICENSE). The datasets above are not part of this repository and keep their own licenses.
