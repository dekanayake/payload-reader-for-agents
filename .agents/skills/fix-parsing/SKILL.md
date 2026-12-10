---
name: fix-parsing
description: Fix how datamap parses a file. For text logs, repair template regexes that fell back to \S+ ("fallback" templates) by writing precise Go RE2 regexes, verifying each against every line with `datamap regex-set`, and saving accepted ones to config/regex.json. For JSON lines, SWIFT MT and Type B indexes, find records the parser could not read and decide whether the data or the parser is wrong. Use after `datamap index` reports fallback templates or unparseable records, when the user asks to fix, improve or tighten parsing or template regexes, or when `check-regex` shows misses.
---

# Fix parsing: template regexes and unreadable records

Works with any coding agent that can run shell commands. It only uses the `datamap` command line.

`datamap index` gives every Drain template a regex. When a guessed slot type rejects real values, that slot is widened to `\S+` and the template is marked `fallback`. It still matches, but the slot is no longer parsed. Your job is to write a precise regex for each fallback template. The Go code decides whether to accept it: `regex-set` tests it on **every** line of the template and saves it only if all of them match.

Paths below are the defaults. Use the user's own `-db` and `-regex-config` if they named them.

## First: which kind of index is it?

Run `bin/datamap db-info -db <db>` and read `meta format`:

| format | made by | regexes? | what to do |
|---|---|---|---|
| `lines` (or no format row) | `index` (default) | yes, one per template | follow **Steps** below |
| `jsonl` | `index -format jsonl` | no | see **Other formats** |
| `swift-mt` | `index -format swift-mt` | no | see **Other formats** |
| `typeb` | `index -format typeb -base-month YYYY-MM` | no | see **Other formats** |

On a non-text index, `regex-todo`, `regex-set`, `check-regex` and `fix-regex` refuse to run with "works on text-log indexes only". That's expected: don't try to work around it.

## Steps

1. **Build the binary if needed.**
   ```
   go build -o bin/datamap ./cmd/datamap
   ```

2. **List what needs fixing.**
   ```
   bin/datamap regex-todo -db data/bgl_25mb.db
   ```
   For each template it prints:
   - the template text and the fallback slots
   - the **required group names, in order**
   - the current regex
   - lines that must match
   - the lines the inferred regex rejected

   If it says there are no fallback templates, tell the user and stop. For one template, add `-id N`. This works on any template, not only fallback ones.

3. **Write one regex per template**, following the rules below. Work out each fallback slot from the "must match" lines and the "rejected" lines together. The rejected lines show the variant the guess missed (e.g. `R44-M1-NC` vs `R44-M1-NC-C:J17-U11`, or `flush` vs `search`).

4. **Submit each regex.**
   ```
   bin/datamap regex-set -db data/bgl_25mb.db -id N -model-note "<your model id>" -regex '<regex>'
   ```
   - Put the regex in **single quotes**. If it contains a single quote, write it as `'\''`.
   - The source is recorded as `agent` (the default). Use `-source manual` only when the user wrote the regex.
   - `ACCEPTED` means it is saved to `config/regex.json` and the index.
   - `REJECTED` lists the lines that did not match. Fix the regex and resubmit. Give up on a template after 3 rejections; it keeps its working `\S+` fallback.

5. **Confirm.**
   ```
   bin/datamap check-regex -db data/bgl_25mb.db
   ```
   It should report 100% of lines matched. Then tell the user, per template:
   - accepted or not
   - which slots changed, from what to what
   - any slot you deliberately left loose, and why

## Rules for the regex

- **Go RE2 only.** No lookahead or lookbehind, no backreferences, no possessive quantifiers.
- **Same named groups, same order.** Every name `regex-todo` lists must appear exactly once, as `(?P<sN>...)`. Don't add, drop or rename groups, or `regex-set` rejects it. Use `(?:...)` for any extra grouping.
- **Keep the structure.** Start from the current regex: `^\s*`, literal words escaped, `\s+` between tokens, `\s*$`. Change only the fallback slots, unless a non-fallback slot is clearly wrong.
- **Specific, but not overfitted.** Describe the *kind* of value, not the exact values seen:
  - Good: `R\d+-M\d+-N[0-9A-F](?:-[A-Z]:J\d+-U\d+)?` for node IDs.
  - Bad: a list of every node seen.
  - Word lists (`(?:flush|search)`) are fine only when the slot is clearly a small fixed set, such as a mode or state word.
- **Don't fall back to `\S+` or `.*`** for a slot you can describe. Leaving a slot loose because the data really varies (e.g. a truncated tail after `<...>`) is fine, but say so in your report.

## Other formats (jsonl, swift-mt, typeb)

These indexes parse each record into named fields (JSON paths such as `repo.name`; SWIFT tags such as `:32A:amount`; Type B elements such as `DL.code`), so there are no regexes to repair. The equivalent of a "fallback" is a record the parser could not read properly. Find them like this:

1. **List the shapes:** `bin/datamap tool -db <db> list_templates '{"sort":"count","limit":200}'`. Look for:
   - `(unparseable)`: lines that are not valid JSON, or messages with no fields
   - `msgtype=(no block 2)` (SWIFT): the message has no application header
   - `msgtype=(none)` (Type B): no message identifier line
   - `+flight.malformed` (Type B): the flight line did not match `XX1234/DD.REG.STN`
   - small shapes whose `vs main` part shows a missing field that is usually present
2. **Look at examples:** `bin/datamap tool -db <db> get_samples '{"id":N,"n":5}'`. For the original text, use `get_context`.
3. **Decide which kind of problem it is**, and tell the user which:
   - **The data is wrong** (truncated message, missing tag, invalid JSON). Report it with counts from `field_values`, for example `{"path":":59:","where":["msgtype=MT103"]}` gives "field missing in N". Don't change any code.
   - **The parser is wrong** (a valid layout that datamap doesn't know). Change the parser:
     - SWIFT and Type B: `internal/textmsg/textmsg.go`, `swiftMT.Parse` or `typeB.Parse`; for a new message format, add a `Format` and register it in `Lookup`.
     - JSON: `internal/jsonshape/jsonshape.go`.

     Then rebuild, re-index, and confirm the shape is gone or smaller.
4. **Shapes too coarse or too fine?** Re-index with `-json-sim`: higher splits more, default 0.8. Records missing a field that 99% of their shape has (once the shape has 50 records) are split out automatically.

## Never

- Edit `config/regex.json` by hand to mark an entry `agent`, `claude` or `manual`. Only `regex-set` and `fix-regex` write those, because they verify first.
- Save a regex that `regex-set` rejected, or change the template text.
- Run `datamap fix-regex` as part of this skill. That is a separate, unattended repair that calls the Claude Code CLI itself. This skill is the interactive version, for whichever agent is running it.

## Files

- `config/regex.json`: one entry per template, keyed by template text. `source` is `inferred`, `fallback`, `agent`, `claude` or `manual`. On the next `datamap index`, `agent`, `claude` and `manual` entries are reused as long as they still match every line.
- `internal/regexfix/session.go`: `regex-todo` and `regex-set`.
- `internal/regexcfg/regexcfg.go`: the config file and the every-line check.
- `internal/textmsg/textmsg.go`: SWIFT MT and Type B message splitting and parsing.
- `internal/jsonshape/jsonshape.go`: JSON flattening, kind-field detection, shape grouping.
