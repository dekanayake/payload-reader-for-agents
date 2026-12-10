package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Text log (-format lines): Drain templates, typed regexes, multi-line records.
func TestPlainTextLog(t *testing.T) {
	skipShort(t)
	ix, out := index(t, "lines", "plain.log", plainLog())
	contains(t, out,
		fmt.Sprintf("%d lines, %d records -> 5 templates", plainLines, plainRecords),
		"0 fallback")

	contains(t, ix.tool(t, "overview", "{}"),
		fmt.Sprintf("%d records, 5 templates", plainRecords),
		"time: 2026-12-09 10:00:00 .. 2026-12-09 10:59:54 UTC")

	ts := ix.templates(t)
	receive := one(t, ts, "Receiving block <*> src: <*> dest: <*>")
	timeout := one(t, ts, "ERROR dfs.DataNode: Connection timed out to <*>")
	fatal := one(t, ts, "FATAL dfs.FSDataset: Disk failure on <*>")
	npe := one(t, ts, "NullPointerException")
	for _, c := range []struct {
		tp   template
		want int
	}{{receive, plainReceive}, {one(t, ts, "PacketResponder"), plainResponder}, {timeout, plainTimeouts}, {fatal, plainFatal}, {npe, plainNPE}} {
		if c.tp.count != c.want {
			t.Errorf("T%d %q: count %d, want %d", c.tp.id, c.tp.text, c.tp.count, c.want)
		}
	}

	t.Run("score ranks problems first", func(t *testing.T) {
		out := ix.tool(t, "list_templates", `{"sort":"score","limit":2}`)
		rows := rowRe.FindAllStringSubmatch(out, -1)
		if len(rows) != 2 || !strings.Contains(rows[0][3], "FATAL") || !strings.Contains(rows[1][3], "ERROR") {
			t.Errorf("want FATAL then ERROR on top, got:\n%s", out)
		}
		rare := ix.tool(t, "list_templates", `{"sort":"rare","limit":1}`)
		contains(t, rare, "FATAL")
	})

	t.Run("param_values finds the noisy node", func(t *testing.T) {
		out := ix.tool(t, "param_values", fmt.Sprintf(`{"id":%d}`, timeout.id))
		contains(t, out, "node-2=25", "node-3=5", "node-4=5", "node-5=5")
	})

	t.Run("stack trace stays in one record", func(t *testing.T) {
		out := ix.tool(t, "get_samples", fmt.Sprintf(`{"id":%d,"n":1}`, npe.id))
		contains(t, out, "NullPointerException\n\tat com.example.Store.put", "\tat java.lang.Thread.run")
	})

	t.Run("context around the rare event", func(t *testing.T) {
		out := ix.tool(t, "get_context", fmt.Sprintf(`{"id":%d,"before":2,"after":1}`, fatal.id))
		contains(t, out, fmt.Sprintf(">#644 [T%d] 2026-12-09 10:40:00 FATAL", fatal.id))
		if n := strings.Count("\n"+out, "\n #"); n != 3 {
			t.Errorf("want 2 lines before + 1 after, got %d:\n%s", n, out)
		}
	})

	t.Run("timeline shows the burst", func(t *testing.T) {
		out := ix.tool(t, "timeline", fmt.Sprintf(`{"ids":[%d],"buckets":6}`, timeout.id))
		contains(t, out, fmt.Sprintf("T%d: 2026-12-09 10:30:00=%d", timeout.id, plainTimeouts))
	})

	t.Run("co_occurring", func(t *testing.T) {
		out := ix.tool(t, "co_occurring", fmt.Sprintf(`{"id":%d,"window":600}`, fatal.id))
		contains(t, out, fmt.Sprintf("T%d support=1/1", timeout.id))
	})

	t.Run("regex, extract and grep agree", func(t *testing.T) {
		re := ix.tool(t, "template_regex", fmt.Sprintf(`{"id":%d}`, timeout.id))
		contains(t, re, "(?P<s2>", "matches 100% of sampled lines", "s2=node-2")
		ex := ix.tool(t, "extract", fmt.Sprintf(`{"id":%d,"fields":["s2"],"n":200}`, timeout.id))
		if got := strings.Count(ex, "\tnode-2\n"); got != 25 {
			t.Errorf("extract: node-2 in %d rows, want 25:\n%s", got, ex)
		}
		contains(t, ix.tool(t, "grep", `{"pattern":"timed out to node-2$","limit":1}`), "25 matching lines")
	})

	t.Run("check-regex covers every record", func(t *testing.T) {
		contains(t, mustRun(t, ix.dir, "check-regex", "-db", ix.db),
			fmt.Sprintf("%d of %d lines matched their template's regex (100.000%%)", plainRecords, plainRecords))
	})
}

// Text log whose lines carry a JSON payload (-format lines).
func TestTextLogWithJSON(t *testing.T) {
	skipShort(t)
	ix, out := index(t, "lines", "mixed.log", mixedLog())
	records := mixRecordsNoPty + mixPretty
	contains(t, out, fmt.Sprintf("%d records", records), "0 fallback")
	ts := ix.templates(t)

	t.Run("compact JSON payload is one variable token", func(t *testing.T) {
		// {"k":v,...} has no spaces, so it is one token; with a digit in it,
		// the whole payload becomes <*> and all requests share one template.
		req := one(t, ts, "INFO request completed <*>")
		if req.count != mixRequests {
			t.Errorf("request completed: %d, want %d", req.count, mixRequests)
		}
		pay := one(t, ts, "ERROR payment failed <*>")
		if pay.count != mixPayFail {
			t.Errorf("payment failed: %d, want %d", pay.count, mixPayFail)
		}
		contains(t, ix.tool(t, "grep", `{"pattern":"\"code\":\"card_declined\"","limit":1}`), "70 matching lines")
		contains(t, ix.tool(t, "grep", `{"pattern":"\"code\":\"insufficient_funds\"","limit":1}`), "30 matching lines")
		ex := ix.tool(t, "extract", fmt.Sprintf(`{"id":%d,"n":1}`, pay.id))
		contains(t, ex, `{"order_id":"o-0","code":"card_declined","amount":10.50}`)
	})

	t.Run("pretty-printed JSON stays one record", func(t *testing.T) {
		// The body is indented and the closing "}" is not: both must stay
		// with the line that opened the JSON.
		slow := one(t, ts, "WARN slow query {")
		if slow.count != mixPretty {
			t.Errorf("slow query: %d, want %d", slow.count, mixPretty)
		}
		for _, x := range ts {
			if strings.TrimSpace(x.text) == "}" {
				t.Errorf("closing brace became its own template: %+v", x)
			}
		}
		out := ix.tool(t, "get_samples", fmt.Sprintf(`{"id":%d,"n":1}`, slow.id))
		contains(t, out, "WARN slow query {\n  \"sql\": \"SELECT * FROM orders WHERE id = ?\",\n  \"ms\": 5000,\n  \"rows\": 0\n}")
	})

	t.Run("spaced JSON: key order splits templates (known limitation)", func(t *testing.T) {
		// With spaces, every key is its own token, so the same event written
		// with keys in a different order is a different template. No event
		// is lost: the counts still add up. Use -format jsonl when the whole
		// line is JSON.
		cache := find(ts, "INFO cache refreshed")
		if got := sum(cache); got != mixShuffled {
			t.Errorf("cache refreshed: %d records over %d templates, want %d", got, len(cache), mixShuffled)
		}
		if len(cache) != 6 {
			t.Logf("cache refreshed now spans %d templates (was 6, one per key order): update this test", len(cache))
		}
	})

	t.Run("every record matches its regex", func(t *testing.T) {
		contains(t, mustRun(t, ix.dir, "check-regex", "-db", ix.db),
			fmt.Sprintf("%d of %d lines matched", records, records), "0 templates have misses")
	})
}

// JSON lines (-format jsonl): shapes from kind fields + field paths.
func TestJSONLines(t *testing.T) {
	skipShort(t)
	ix, out := index(t, "jsonl", "events.jsonl", jsonLines())
	total := jsonValid + jsonMalformed
	contains(t, out, fmt.Sprintf("%d JSON records -> 6 shapes", total))
	contains(t, ix.tool(t, "overview", "{}"), "time: 2026-12-09 10:00:00 .. 2026-12-09 10:46:40 UTC")

	ts := ix.templates(t)
	if c := one(t, ts, "type=PushEvent {11 fields}").count; c != jsonPush {
		t.Errorf("PushEvent shape: %d, want %d", c, jsonPush)
	}
	if c := one(t, ts, "type=WatchEvent payload.action=started").count; c != jsonWatch {
		t.Errorf("WatchEvent: %d, want %d", c, jsonWatch)
	}
	if c := sum(find(ts, "type=IssuesEvent")); c != jsonIssues {
		t.Errorf("IssuesEvent: %d, want %d", c, jsonIssues)
	}

	t.Run("odd shape is flagged against its main shape", func(t *testing.T) {
		odd := one(t, ts, "-repo.id -repo.name")
		if odd.count != jsonNoRepo || !strings.Contains(odd.text, "type=PushEvent") {
			t.Errorf("odd PushEvent shape: %+v", odd)
		}
	})

	t.Run("malformed lines are kept, not dropped", func(t *testing.T) {
		bad := one(t, ts, "(unparseable)")
		if bad.count != jsonMalformed {
			t.Errorf("unparseable: %d, want %d", bad.count, jsonMalformed)
		}
		contains(t, ix.tool(t, "get_samples", fmt.Sprintf(`{"id":%d,"n":1}`, bad.id)), `{"id":"bad","type":"PushEvent"`)
	})

	t.Run("field_values counts exactly", func(t *testing.T) {
		all := ix.tool(t, "field_values", `{"path":"type"}`)
		for v, n := range map[string]int{"PushEvent": jsonPush + jsonNoRepo, "IssuesEvent": jsonIssues, "WatchEvent": jsonWatch} {
			if got := valueCount(t, all, v); got != n {
				t.Errorf("type=%s: %d, want %d", v, got, n)
			}
		}
		act := ix.tool(t, "field_values", `{"path":"payload.action","where":["type=IssuesEvent"]}`)
		if valueCount(t, act, "opened") != 150 || valueCount(t, act, "closed") != 50 {
			t.Errorf("issue actions:\n%s", act)
		}
		repo := ix.tool(t, "field_values", `{"path":"repo.name","where":["type=PushEvent"],"top":10}`)
		contains(t, repo, "(401 matched)", "field missing in 1", "10 distinct values")
	})

	t.Run("schema shows nested and array paths", func(t *testing.T) {
		push := one(t, ts, "type=PushEvent {11 fields}")
		out := ix.tool(t, "schema", fmt.Sprintf(`{"id":%d,"prefix":"payload"}`, push.id))
		contains(t, out, "payload.commits[].sha | str | 100", "payload.size | int | 100")
	})

	t.Run("extract by field path", func(t *testing.T) {
		push := one(t, ts, "type=PushEvent {11 fields}")
		out := ix.tool(t, "extract", fmt.Sprintf(`{"id":%d,"fields":["actor.login","payload.size"],"n":3}`, push.id))
		contains(t, out, "rec\tactor.login\tpayload.size", "\tuser0\t1", "\tuser1\t2", "\tuser2\t3")
	})

	t.Run("check-regex is refused", func(t *testing.T) {
		out, err := run(ix.dir, "check-regex", "-db", ix.db)
		if err == nil {
			t.Fatal("check-regex should fail on a jsonl index")
		}
		contains(t, out, `is a "jsonl" index`)
	})
}

// SWIFT FIN MT (-format swift-mt): one record per {1:...} message.
func TestSwiftMT(t *testing.T) {
	skipShort(t)
	ix, out := index(t, "swift-mt", "swift.txt", swiftMT())
	contains(t, out, fmt.Sprintf("%d swift-mt messages -> 2 shapes", swMessages))
	contains(t, ix.tool(t, "overview", "{}"), "time: 2026-11-09 06:00:00 .. 2026-11-09 07:10:00 UTC")

	ts := ix.templates(t)
	if c := one(t, ts, "msgtype=MT103").count; c != swMT103 {
		t.Errorf("MT103: %d, want %d", c, swMT103)
	}
	if c := one(t, ts, "msgtype=MT940").count; c != swMT940 {
		t.Errorf("MT940: %d, want %d", c, swMT940)
	}

	t.Run("amount field is split into date, currency, amount", func(t *testing.T) {
		ccy := ix.tool(t, "field_values", `{"path":":32A:ccy","where":["msgtype=MT103"]}`)
		if valueCount(t, ccy, "EUR") != swMT103EUR+swNoBenef || valueCount(t, ccy, "USD") != swMT103USD {
			t.Errorf("currencies:\n%s", ccy)
		}
		mt := one(t, ts, "msgtype=MT103")
		contains(t, ix.tool(t, "schema", fmt.Sprintf(`{"id":%d}`, mt.id)), ":32A:date | str | 100 | "+swBaseYYMMD, ":32A:amount | str | 100")
	})

	t.Run("missing beneficiary is found", func(t *testing.T) {
		out := ix.tool(t, "field_values", `{"path":":59:","where":["msgtype=MT103"],"top":1}`)
		contains(t, out, fmt.Sprintf("(%d matched)", swMT103), fmt.Sprintf("field missing in %d", swNoBenef))
		miss := ix.tool(t, "field_values", `{"path":":20:","where":["msgtype=MT103","!:59:"]}`)
		contains(t, miss, "(1 matched)", "REF00000037") // after 31 MT103s and 6 MT940s
	})

	t.Run("multi-line tag values are kept", func(t *testing.T) {
		mt := one(t, ts, "msgtype=MT103")
		out := ix.tool(t, "get_samples", fmt.Sprintf(`{"id":%d,"n":1,"fields":[":50K:"]}`, mt.id))
		contains(t, out, "ACME TRADING LTD")
	})

	t.Run("grep sees raw text", func(t *testing.T) {
		contains(t, ix.tool(t, "grep", `{"pattern":"^:23B:CRED$","limit":1}`), fmt.Sprintf("%d matching lines", swMT103))
	})
}

// IATA Type B (-format typeb): MVT, LDM, DIV messages.
func TestTypeB(t *testing.T) {
	skipShort(t)
	ix, out := index(t, "typeb", "typeb.txt", typeB(), "-base-month", "2026-11")
	contains(t, out, fmt.Sprintf("%d typeb messages -> 4 shapes", tbMessages))
	contains(t, ix.tool(t, "overview", "{}"), "time: 2026-11-09 10:00:00 .. 2026-11-09 11:23:00 UTC")

	ts := ix.templates(t)
	if c := one(t, ts, "msgtype=LDM").count; c != tbLDM {
		t.Errorf("LDM: %d, want %d", c, tbLDM)
	}
	if c := one(t, ts, "msgtype=DIV").count; c != tbDIV {
		t.Errorf("DIV: %d, want %d", c, tbDIV)
	}

	t.Run("truncated message is its own odd shape", func(t *testing.T) {
		mvt := find(ts, "msgtype=MVT")
		if sum(mvt) != tbMVT+tbTruncated || len(mvt) != 2 {
			t.Fatalf("MVT shapes: %+v", mvt)
		}
		odd := one(t, ts, "msgtype=MVT {4 fields} vs main")
		if odd.count != tbTruncated {
			t.Errorf("truncated MVT: %d, want %d", odd.count, tbTruncated)
		}
	})

	t.Run("field_values", func(t *testing.T) {
		si := ix.tool(t, "field_values", `{"path":"SI","where":["msgtype=DIV"]}`)
		if valueCount(t, si, "DIVERTED DUE WEATHER") != 3 || valueCount(t, si, "DIVERTED DUE TECHNICAL") != 2 {
			t.Errorf("diversion reasons:\n%s", si)
		}
		al := ix.tool(t, "field_values", `{"path":"flight.airline","where":["msgtype=MVT"]}`)
		for _, a := range tbAirlines {
			if valueCount(t, al, a) != tbMVT/len(tbAirlines) {
				t.Errorf("airline %s:\n%s", a, al)
			}
		}
		contains(t, al, "field missing in 1")
	})
}

// regex-set: an agent's verified regex is saved with source "agent" and kept
// by the next index run; an unknown source is refused.
func TestRegexSetByAgent(t *testing.T) {
	skipShort(t)
	ix, _ := index(t, "lines", "plain.log", plainLog())
	timeout := one(t, ix.templates(t), "Connection timed out to <*>")
	cur := regexp.MustCompile(`(?m)^regex: (.*)$`).FindStringSubmatch(ix.tool(t, "template_regex", fmt.Sprintf(`{"id":%d}`, timeout.id)))
	if cur == nil {
		t.Fatal("no regex line in template_regex output")
	}
	tighter := strings.Replace(cur[1], `(?P<s2>[A-Za-z_]+-\d+)`, `(?P<s2>node-\d+)`, 1)
	if tighter == cur[1] {
		t.Fatalf("slot s2 pattern changed; update the test: %s", cur[1])
	}
	cfg := filepath.Join(ix.dir, "regex.json")
	id := fmt.Sprint(timeout.id)

	out, err := run(ix.dir, "regex-set", "-db", ix.db, "-regex-config", cfg, "-id", id, "-source", "robot", "-regex", tighter)
	if err == nil || !strings.Contains(out, `-source "robot"`) {
		t.Errorf("unknown source should be refused, got err=%v:\n%s", err, out)
	}
	contains(t, mustRun(t, ix.dir, "regex-set", "-db", ix.db, "-regex-config", cfg, "-id", id, "-regex", tighter),
		"ACCEPTED", "matched all 40 lines", "source=agent")

	// Re-index: the agent's regex is reused, not regenerated.
	contains(t, mustRun(t, ix.dir, "index", "-log", ix.log, "-db", ix.db, "-regex-config", cfg), "1 from config")
	contains(t, ix.tool(t, "template_regex", fmt.Sprintf(`{"id":%d}`, timeout.id)), `(?P<s2>node-\d+)`)
	b, _ := os.ReadFile(cfg)
	contains(t, string(b), `"source": "agent"`)
}

func TestVersionCommand(t *testing.T) {
	skipShort(t)
	if out := mustRun(t, t.TempDir(), "version"); !strings.HasPrefix(out, "datamap ") {
		t.Errorf("version: %q", out)
	}
}
