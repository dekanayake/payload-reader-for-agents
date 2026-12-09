---
name: fix-log-regex
description: Repair logmap template regexes that fell back to \S+ ("fallback" templates) by writing precise Go RE2 regexes, verifying each against every log line with `logmap regex-set`, and saving accepted ones to config/regex.json. Use after `logmap index` reports fallback templates, when the user asks to fix, improve or tighten log template regexes, or when `check-regex` shows misses.
---

# Fix log template regexes

`logmap index` gives every Drain template a regex. When a guessed slot type rejects real values, that slot is widened to `\S+` and the template is marked `fallback`. It still matches, but the slot is no longer parsed. Your job is to write a precise regex for each fallback template. The Go code decides whether to accept it: `regex-set` tests it on **every** line of the template and saves it only if all of them match.

Paths below are the defaults. Use the user's own `-db` and `-regex-config` if they named them.

## Steps

1. **Build the binary if needed.**
   ```
   go build -o bin/logmap ./cmd/logmap
   ```

2. **List what needs fixing.**
   ```
   bin/logmap regex-todo -db data/bgl_25mb.db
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
   bin/logmap regex-set -db data/bgl_25mb.db -id N -source claude -model-note "<your model id>" -regex '<regex>'
   ```
   - Put the regex in **single quotes**. If it contains a single quote, write it as `'\''`.
   - `ACCEPTED` means it is saved to `config/regex.json` and the index.
   - `REJECTED` lists the lines that did not match. Fix the regex and resubmit. Give up on a template after 3 rejections; it keeps its working `\S+` fallback.

5. **Confirm.**
   ```
   bin/logmap check-regex -db data/bgl_25mb.db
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

## Never

- Edit `config/regex.json` by hand to mark an entry `claude` or `manual`. Only `regex-set` writes those, because it verifies first.
- Save a regex that `regex-set` rejected, or change the template text.
- Run `logmap fix-regex` as part of this skill. That is the headless version that calls `claude -p` itself. This skill is the interactive alternative.

## Files

- `config/regex.json`: one entry per template, keyed by template text. `source` is `inferred`, `fallback`, `claude` or `manual`. On the next `logmap index`, `claude` and `manual` entries are reused as long as they still match every line.
- `internal/regexfix/session.go`: `regex-todo` and `regex-set`.
- `internal/regexcfg/regexcfg.go`: the config file and the every-line check.
