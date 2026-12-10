package integration

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Fixtures are generated in code with fixed counts (no randomness), so every
// number a test checks can be read off the generator next to it.

var t0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

func ts(sec int) string {
	return t0.Add(time.Duration(sec) * time.Second).Format("2006-01-02 15:04:05")
}

// Plain text log ------------------------------------------------------------

const (
	plainReceive   = 600 // one every 6 s over 10:00..10:59:54
	plainResponder = 300
	plainTimeouts  = 40 // burst at 10:30..10:30:39; node-2 has 25 of them
	plainFatal     = 1
	plainNPE       = 2 // each followed by 3 indented stack-trace lines
	plainRecords   = plainReceive + plainResponder + plainTimeouts + plainFatal + plainNPE
	plainLines     = plainRecords + plainNPE*3
)

func plainLog() string {
	type rec struct {
		sec  int
		text string
	}
	var rs []rec
	for i := 0; i < plainReceive; i++ {
		rs = append(rs, rec{i * 6, fmt.Sprintf("INFO dfs.DataNode: Receiving block blk_%d src: /10.0.0.%d:50010 dest: /10.0.1.%d:50010", 1000+i, i%20, i%7)})
	}
	for i := 0; i < plainResponder; i++ {
		rs = append(rs, rec{i*12 + 1, fmt.Sprintf("INFO dfs.DataNode: PacketResponder %d for block blk_%d terminating", i%3, 1000+i)})
	}
	for i := 0; i < plainTimeouts; i++ {
		node := "node-2"
		if i >= 25 {
			node = fmt.Sprintf("node-%d", 3+i%3)
		}
		rs = append(rs, rec{1800 + i, "ERROR dfs.DataNode: Connection timed out to " + node})
	}
	rs = append(rs, rec{2400, "FATAL dfs.FSDataset: Disk failure on /dev/sdb1"})
	for i := 0; i < plainNPE; i++ {
		rs = append(rs, rec{600 + i*1200, "WARN dfs.DataNode: Exception in thread main java.lang.NullPointerException\n" +
			"\tat com.example.Store.put(Store.java:42)\n\tat com.example.Server.handle(Server.java:117)\n\tat java.lang.Thread.run(Thread.java:833)"})
	}
	sortBySec(rs, func(r rec) int { return r.sec })
	var b strings.Builder
	for _, r := range rs {
		fmt.Fprintf(&b, "%s %s\n", ts(r.sec), r.text)
	}
	return b.String()
}

// Text log with a JSON payload on each line ---------------------------------

const (
	mixRequests     = 480 // "request completed {...}": 4 paths x 2 methods, 60 each
	mixPayFail      = 100 // "payment failed {...}": 70 card_declined, 30 insufficient_funds
	mixShuffled     = 60  // "cache refreshed {...}": spaced JSON, same keys in 6 orders
	mixPretty       = 3   // "slow query {" with the JSON pretty-printed over 4 more lines
	mixRecordsNoPty = mixRequests + mixPayFail + mixShuffled
)

var mixPaths = []string{"/api/orders", "/api/users", "/api/cart", "/health"}

func mixedLog() string {
	var b strings.Builder
	sec := 0
	line := func(level, msg string, payload string) {
		fmt.Fprintf(&b, "%sZ %s %s %s\n", strings.Replace(ts(sec), " ", "T", 1), level, msg, payload)
		sec += 5
	}
	for i := 0; i < mixRequests; i++ {
		method := "GET"
		if i%2 == 1 {
			method = "POST"
		}
		p, _ := json.Marshal(map[string]any{"method": method, "path": mixPaths[(i/2)%4], "status": 200 + (i%3)*100, "ms": i % 900})
		line("INFO", "request completed", string(p))
		if i%8 == 0 && i/8 < mixPayFail {
			code := "card_declined"
			if (i/8)%10 >= 7 {
				code = "insufficient_funds"
			}
			line("ERROR", "payment failed", fmt.Sprintf(`{"order_id":"o-%d","code":"%s","amount":%d.50}`, i, code, 10+i%90))
		}
	}
	// 480/8 = 60 payment failures above; 40 more here.
	for i := 0; i < mixPayFail-mixRequests/8; i++ {
		code := "card_declined"
		if i%10 >= 7 {
			code = "insufficient_funds"
		}
		line("ERROR", "payment failed", fmt.Sprintf(`{"order_id":"x-%d","code":"%s","amount":%d.50}`, i, code, 10+i))
	}
	orders := [][3]string{{"a", "b", "c"}, {"a", "c", "b"}, {"b", "a", "c"}, {"b", "c", "a"}, {"c", "a", "b"}, {"c", "b", "a"}}
	vals := map[string]string{"a": `"region": "eu"`, "b": `"keys": %d`, "c": `"ok": true`} // spaced, as Python json.dumps writes it
	for i := 0; i < mixShuffled; i++ {
		o := orders[i%6]
		parts := []string{vals[o[0]], vals[o[1]], vals[o[2]]}
		for j := range parts {
			if strings.Contains(parts[j], "%d") {
				parts[j] = fmt.Sprintf(parts[j], i)
			}
		}
		line("INFO", "cache refreshed", "{"+strings.Join(parts, ", ")+"}")
	}
	for i := 0; i < mixPretty; i++ {
		line("WARN", "slow query", fmt.Sprintf("{\n  \"sql\": \"SELECT * FROM orders WHERE id = ?\",\n  \"ms\": %d,\n  \"rows\": %d\n}", 5000+i, i))
	}
	return b.String()
}

// JSON lines (GitHub-events-like) -------------------------------------------

const (
	jsonPush      = 400
	jsonIssues    = 200 // 150 opened, 50 closed
	jsonWatch     = 100
	jsonNoRepo    = 1 // a PushEvent without "repo"
	jsonMalformed = 3 // truncated lines
	jsonValid     = jsonPush + jsonIssues + jsonWatch + jsonNoRepo
)

func jsonLines() string {
	var b strings.Builder
	emit := func(sec int, v map[string]any) {
		v["created_at"] = t0.Add(time.Duration(sec) * time.Second).Format(time.RFC3339)
		p, _ := json.Marshal(v)
		b.Write(p)
		b.WriteByte('\n')
	}
	actor := func(i int) map[string]any {
		return map[string]any{"id": 5000 + i%25, "login": fmt.Sprintf("user%d", i%25)}
	}
	repo := func(i int) map[string]any {
		return map[string]any{"id": 900 + i%10, "name": fmt.Sprintf("org/repo%d", i%10)}
	}
	sec := 0
	for i := 0; i < jsonPush; i++ {
		commits := []map[string]any{}
		for c := 0; c < 1+i%3; c++ {
			commits = append(commits, map[string]any{"sha": fmt.Sprintf("%040x", i*10+c), "message": "fix bug"})
		}
		emit(sec, map[string]any{"id": fmt.Sprint(i), "type": "PushEvent", "actor": actor(i), "repo": repo(i),
			"payload": map[string]any{"size": len(commits), "commits": commits}})
		sec += 4
		if i%2 == 0 {
			action := "opened"
			if (i/2)%4 == 3 {
				action = "closed"
			}
			emit(sec, map[string]any{"id": fmt.Sprint(10000 + i), "type": "IssuesEvent", "actor": actor(i), "repo": repo(i),
				"payload": map[string]any{"action": action, "issue": map[string]any{"number": i, "title": "Crash on start"}}})
			sec += 4
		}
		if i%4 == 0 {
			emit(sec, map[string]any{"id": fmt.Sprint(20000 + i), "type": "WatchEvent", "actor": actor(i), "repo": repo(i),
				"payload": map[string]any{"action": "started"}})
			sec += 4
		}
		if i == 200 {
			for k := 0; k < jsonMalformed; k++ {
				b.WriteString(`{"id":"bad","type":"PushEvent","actor":{"login":"tr` + "\n")
			}
			emit(sec, map[string]any{"id": "orphan", "type": "PushEvent", "actor": actor(i),
				"payload": map[string]any{"size": 1, "commits": []map[string]any{{"sha": "deadbeef", "message": "x"}}}})
			sec += 4
		}
	}
	return b.String()
}

// SWIFT MT ------------------------------------------------------------------

const (
	swMT103EUR  = 40
	swMT103USD  = 20
	swMT940     = 10
	swNoBenef   = 1 // an MT103 (EUR) missing :59: beneficiary
	swMT103     = swMT103EUR + swMT103USD + swNoBenef
	swMessages  = swMT103 + swMT940
	swBaseYYMMD = "261109"
)

func swiftMT() string {
	var b strings.Builder
	hdr := func(mt string, i int) string {
		hhmm := fmt.Sprintf("%02d%02d", 6+i/60, i%60)
		return fmt.Sprintf("{1:F01ZYBANKGBAXXX%010d}{2:O%s%s%sZYOTHRDEAXXX%010d%s%sN}{3:{121:uetr-%04d}}{4:\n",
			i, mt, hhmm, swBaseYYMMD, i, swBaseYYMMD, hhmm, i)
	}
	n := 0
	mt103 := func(ccy string, benef bool) {
		b.WriteString(hdr("103", n))
		fmt.Fprintf(&b, ":20:REF%08d\n:23B:CRED\n:32A:%s%s%d,50\n:50K:/GB%014d\nACME TRADING LTD\n1 HIGH ST LONDON\n:52A:ZYBANKGB2L\n", n, swBaseYYMMD, ccy, 100+n, n)
		if benef {
			fmt.Fprintf(&b, ":59:/DE%018d\nVOLTA GMBH\n", n)
		}
		b.WriteString(":71A:SHA\n-}{5:{CHK:ABCDEF012345}}\n")
		n++
	}
	for i := 0; i < swMT103EUR+swMT103USD; i++ {
		ccy := "EUR"
		if i%3 == 2 {
			ccy = "USD"
		}
		mt103(ccy, true)
		if i%6 == 0 && i/6 < swMT940 {
			b.WriteString(hdr("940", n))
			fmt.Fprintf(&b, ":20:STMT%06d\n:25:GB%014d\n:28C:%d/1\n:60F:C%sEUR1000,00\n:61:%s1109D100,00NTRFREF%d//X\n:62F:C%sEUR900,00\n-}{5:{CHK:ABCDEF012345}}\n",
				n, n, n, "261108", swBaseYYMMD, n, swBaseYYMMD)
			n++
		}
		if i == 30 {
			mt103("EUR", false)
		}
	}
	return b.String()
}

// IATA Type B ---------------------------------------------------------------

const (
	tbMVT       = 30
	tbLDM       = 30
	tbDIV       = 5 // 3 WEATHER, 2 TECHNICAL
	tbTruncated = 1 // an MVT cut off after the header
	tbMessages  = tbMVT + tbLDM + tbDIV + tbTruncated
)

var tbAirlines = []string{"QV", "WJ", "XQ"}

func typeB() string {
	var b strings.Builder
	head := func(al, st string, sec int) {
		t := t0.AddDate(0, -1, 0).Add(time.Duration(sec) * time.Second) // November: index with -base-month 2026-11
		fmt.Fprintf(&b, "QU HDQOO%s %sKO%s\n.%sKO%s %s\n", al, st, al, st, al, t.Format("021504"))
	}
	for i := 0; i < tbMVT; i++ {
		al := tbAirlines[i%3] // 10 each
		head(al, "LHR", i*120)
		fmt.Fprintf(&b, "MVT\n%s%04d/09.GABC%c.LHR\nAD%02d%02d/%02d%02d EA%02d%02d JFK\nPX%d\n", al, 100+i, 'A'+i%26, i/60, i%60, i/60, i%60+1, (i/60+7)%24, i%60, 100+i)
		head(al, "LHR", i*120+60)
		fmt.Fprintf(&b, "LDM\n%s%04d/09.GABC%c.J9.2/6\n-JFK.%d/18/2.T4240.1/1635.2/1295.PAX/20/%d.PAD/0/0\nSI NIL\n", al, 100+i, 'A'+i%26, 100+i, 100+i)
	}
	for i := 0; i < tbDIV; i++ {
		reason := "WEATHER"
		if i >= 3 {
			reason = "TECHNICAL"
		}
		head("XQ", "NRT", 4000+i*60)
		fmt.Fprintf(&b, "DIV\nXQ%04d/09.GDIV%c.MAD\nEA0109 NRT\nSI DIVERTED DUE %s\n", 700+i, 'A'+i, reason)
	}
	head("WJ", "CDG", 5000)
	b.WriteString("MVT\n")
	return b.String()
}

// sortBySec is a tiny stable insertion sort (keeps fixtures dependency-free).
func sortBySec[T any](xs []T, key func(T) int) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && key(xs[j-1]) > key(xs[j]); j-- {
			xs[j-1], xs[j] = xs[j], xs[j-1]
		}
	}
}
