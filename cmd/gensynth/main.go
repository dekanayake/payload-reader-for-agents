// Command gensynth writes SYNTHETIC test files in two text message formats,
// with known problems mixed in, plus an answer key:
//
//	gensynth -format swift-mt -out data/synth/swift_25mb.txt -truth data/synth/swift_truth.json
//	gensynth -format typeb    -out data/synth/typeb_25mb.txt -truth data/synth/typeb_truth.json
//
// All bank codes (ZY....), airline codes, registrations, accounts and names are
// made up. The files follow the published layouts (SWIFT FIN MT blocks 1-5;
// IATA Type B MVT/LDM/CPM/DIV) closely enough to test parsing, not to be valid
// production traffic.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
	"time"
)

type msg struct {
	t    time.Time
	text string
	typ  string
	// facts used for the answer key
	sender, ccy, station, airline, delay string
	delayed, departure                   bool
}

// Check is one graded item: a line of the answer must match Re and, when
// Value is set, contain that number.
type Check struct {
	Name  string `json:"name"`
	Re    string `json:"re"`
	Value *int   `json:"value,omitempty"`
}

type Truth struct {
	Format string         `json:"format"`
	Facts  map[string]any `json:"facts"`
	Checks []Check        `json:"checks"`
}

func num(n int) *int { return &n }

func main() {
	format := flag.String("format", "swift-mt", "swift-mt or typeb")
	out := flag.String("out", "", "output file")
	truthPath := flag.String("truth", "", "answer key (JSON)")
	mb := flag.Float64("mb", 25, "target size in MiB")
	seed := flag.Int64("seed", 42, "random seed")
	flag.Parse()
	if *out == "" || *truthPath == "" {
		flag.Usage()
		os.Exit(2)
	}
	target := int(*mb * 1024 * 1024)
	var msgs []msg
	var truth Truth
	gen := map[string]func(int, int64) []msg{"swift-mt": genSwift, "typeb": genTypeB}[*format]
	if gen == nil {
		fmt.Fprintln(os.Stderr, "unknown -format")
		os.Exit(2)
	}
	// size the base volume from a small trial run
	trial := gen(2000, *seed)
	sz := 0
	for _, m := range trial {
		sz += len(m.text)
	}
	n := int(float64(target) / (float64(sz) / float64(len(trial))) * 0.985)
	msgs = gen(n, *seed)
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].t.Before(msgs[j].t) })
	if *format == "swift-mt" {
		truth = swiftTruth(msgs)
	} else {
		truth = typeBTruth(msgs)
	}
	f, err := os.Create(*out)
	if err != nil {
		panic(err)
	}
	w := bufio.NewWriterSize(f, 1<<20)
	total := 0
	for _, m := range msgs {
		w.WriteString(m.text)
		total += len(m.text)
	}
	w.Flush()
	f.Close()
	truth.Format = *format
	truth.Facts["messages"] = len(msgs)
	truth.Facts["bytes"] = total
	b, _ := json.MarshalIndent(truth, "", " ")
	os.WriteFile(*truthPath, b, 0o644)
	fmt.Printf("wrote %s: %d messages, %d bytes; answer key %s\n", *out, len(msgs), total, *truthPath)
}

// pick returns an index drawn with the given weights.
func pick(r *rand.Rand, w []float64) int {
	t := 0.0
	for _, x := range w {
		t += x
	}
	x := r.Float64() * t
	for i, v := range w {
		if x < v {
			return i
		}
		x -= v
	}
	return len(w) - 1
}

func alnum(r *rand.Rand, n int, chars string) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = chars[r.Intn(len(chars))]
	}
	return string(b)
}

const upper = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
const digits = "0123456789"
const upnum = upper + digits

// ------------------------------------------------------------------- SWIFT

var banks = func() []string {
	cc := []string{"GB", "DE", "FR", "US", "CH", "NL", "JP", "SG", "SE", "IT"}
	var out []string
	for i := 0; i < 30; i++ {
		out = append(out, fmt.Sprintf("ZY%c%c%s2%c", 'A'+i%26, 'A'+(i*7)%26, cc[i%len(cc)], 'L'+i%5))
	}
	return out
}()

const burstBank = "ZYQQCH2Z" // sends the MT199 burst

var names = []string{"ACME TRADING LTD", "NORTHWIND GMBH", "BLUE RIVER SA", "KESTREL HOLDINGS", "ORCHID FOODS BV", "PINE & OAK LLC", "SILVERLINE KK", "HARBOUR PTE LTD", "MERIDIAN AB", "VOLTA SPA"}
var cities = []string{"1 HIGH ST LONDON", "KAISERSTR 5 FRANKFURT", "12 RUE DE RIVOLI PARIS", "350 5TH AVE NEW YORK", "BAHNHOFSTR 9 ZURICH", "DAMRAK 20 AMSTERDAM", "2-1 MARUNOUCHI TOKYO", "8 MARINA BLVD SINGAPORE", "DROTTNINGG 3 STOCKHOLM", "VIA ROMA 1 MILANO"}

func lt(bic string) string { return bic + "AXXX" }

func amount(r *rand.Rand, ccy string, dot bool) string {
	whole := int(10 * (1 + r.ExpFloat64()*20000))
	sep := ","
	if dot {
		sep = "."
	}
	if ccy == "JPY" {
		return fmt.Sprintf("%d%s", whole*100, sep)
	}
	return fmt.Sprintf("%d%s%02d", whole, sep, r.Intn(100))
}

func uetr(r *rand.Rand) string {
	h := alnum(r, 32, "0123456789abcdef")
	return h[:8] + "-" + h[8:12] + "-4" + h[13:16] + "-a" + h[17:20] + "-" + h[20:]
}

type swiftOpts struct {
	noBlock2, noTrailer, no121, no59, dotAmount bool
	trn                                         string
}

func genSwift(n int, seed int64) []msg {
	r := rand.New(rand.NewSource(seed))
	start := time.Date(2026, 11, 9, 6, 0, 0, 0, time.UTC)
	span := 12 * time.Hour
	types := []string{"103", "202", "202COV", "940", "950", "900", "910", "199"}
	tw := []float64{55, 12, 6, 10, 5, 5, 5, 2}
	bw := make([]float64, len(banks))
	for i := range bw {
		bw[i] = 1 / float64(i+1) // Zipf-like: a few banks send most traffic
	}
	ccys := []string{"EUR", "USD", "GBP", "CHF", "JPY", "SEK", "NOK", "AUD", "CAD", "SGD"}
	cw := []float64{40, 30, 12, 6, 4, 2, 2, 2, 1, 1}
	var out []msg
	for i := 0; i < n; i++ {
		t := start.Add(time.Duration(float64(span) * float64(i) / float64(n)))
		typ := types[pick(r, tw)]
		s := banks[pick(r, bw)]
		rcv := banks[r.Intn(len(banks))]
		for rcv == s {
			rcv = banks[r.Intn(len(banks))]
		}
		out = append(out, swiftMsg(r, t, typ, s, rcv, ccys[pick(r, cw)], swiftOpts{}))
	}
	if n < 5000 { // trial run for sizing: no injections
		return out
	}
	// injected problems, on distinct messages
	used := map[int]bool{}
	choose := func(typ string, k int) []int {
		var idx []int
		for len(idx) < k {
			i := r.Intn(len(out))
			if !used[i] && out[i].typ == typ {
				used[i] = true
				idx = append(idx, i)
			}
		}
		return idx
	}
	regen := func(i int, o swiftOpts) {
		m := out[i]
		rcv := banks[(indexOf(banks, m.sender)+1)%len(banks)]
		o.trn = firstTRN(m.text)
		out[i] = swiftMsg(rand.New(rand.NewSource(int64(i))), m.t, strings.TrimPrefix(m.typ, "MT"), m.sender, rcv, m.ccy, o)
	}
	for _, i := range choose("MT103", 17) {
		regen(i, swiftOpts{no59: true})
	}
	for _, i := range choose("MT103", 23) {
		regen(i, swiftOpts{dotAmount: true})
	}
	// duplicate references: a later MT103 reuses an earlier one's :20:
	for _, i := range choose("MT103", 12) {
		j := i + 1 + r.Intn(400)
		for j < len(out) && (used[j] || out[j].typ != "MT103") {
			j++
		}
		if j >= len(out) {
			continue
		}
		used[j] = true
		m := out[j]
		rcv := banks[(indexOf(banks, m.sender)+1)%len(banks)]
		out[j] = swiftMsg(rand.New(rand.NewSource(int64(j))), m.t, strings.TrimPrefix(m.typ, "MT"), m.sender, rcv, m.ccy, swiftOpts{trn: firstTRN(out[i].text)})
	}
	for k := 0; k < 9; k++ { // missing trailer, any type
		i := r.Intn(len(out))
		for used[i] {
			i = r.Intn(len(out))
		}
		used[i] = true
		regen(i, swiftOpts{noTrailer: true})
	}
	for _, i := range choose("MT202COV", 31) {
		regen(i, swiftOpts{no121: true})
	}
	// burst: 40 MT199 cancellation requests from one bank, 14:00-14:10
	b0 := time.Date(2026, 11, 9, 14, 0, 0, 0, time.UTC)
	for k := 0; k < 40; k++ {
		m := swiftMsg(r, b0.Add(time.Duration(k)*15*time.Second), "199", burstBank, banks[r.Intn(len(banks))], "", swiftOpts{})
		m.text = strings.Replace(m.text, "PLEASE ADVISE STATUS", "URGENT REQUEST CANCELLATION OF PAYMENT, SUSPECTED DUPLICATE SUBMISSION", 1)
		out = append(out, m)
	}
	// truncated: block 2 lost
	for k := 0; k < 5; k++ {
		m := swiftMsg(r, start.Add(time.Duration(r.Int63n(int64(span)))), "103", banks[r.Intn(len(banks))], banks[0], "EUR", swiftOpts{noBlock2: true})
		out = append(out, m)
	}
	return out
}

func indexOf(xs []string, s string) int {
	for i, x := range xs {
		if x == s {
			return i
		}
	}
	return 0
}

func firstTRN(text string) string {
	i := strings.Index(text, "\n:20:")
	if i < 0 {
		return ""
	}
	rest := text[i+5:]
	return rest[:strings.IndexByte(rest, '\n')]
}

func swiftMsg(r *rand.Rand, t time.Time, typ, sender, rcv, ccy string, o swiftOpts) msg {
	mt := strings.TrimSuffix(typ, "COV")
	trn := o.trn
	if trn == "" {
		trn = alnum(r, 4, upper) + alnum(r, 12, digits)
	}
	ymd := t.Format("060102")
	hm := t.Format("1504")
	in := t.Add(-time.Duration(r.Intn(3)) * time.Minute)
	var b strings.Builder
	fmt.Fprintf(&b, "{1:F01%s%04d%06d}", lt(rcv), r.Intn(10000), r.Intn(1000000))
	if !o.noBlock2 {
		fmt.Fprintf(&b, "{2:O%s%s%s%s%04d%06d%s%sN}", mt, in.Format("1504"), in.Format("060102"), lt(sender), r.Intn(10000), r.Intn(1000000), ymd, hm)
	}
	b.WriteString("{3:")
	if r.Intn(3) == 0 {
		fmt.Fprintf(&b, "{108:%s}", alnum(r, 10, upnum))
	}
	if typ == "202COV" {
		b.WriteString("{119:COV}")
	}
	if !o.no121 {
		fmt.Fprintf(&b, "{121:%s}", uetr(r))
	}
	b.WriteString("}{4:\n")
	party := func(tag string) {
		k := r.Intn(len(names))
		fmt.Fprintf(&b, ":%s:/%s%s\n%s\n%s\n", tag, ccyCountry(r), alnum(r, 18, digits), names[k], cities[(k+r.Intn(3))%len(cities)])
	}
	fmt.Fprintf(&b, ":20:%s\n", trn)
	switch typ {
	case "103":
		fmt.Fprintf(&b, ":23B:CRED\n:32A:%s%s%s\n", ymd, ccy, amount(r, ccy, o.dotAmount))
		party("50K")
		if r.Intn(10) < 4 {
			fmt.Fprintf(&b, ":52A:%s\n", sender)
		}
		if r.Intn(2) == 0 {
			fmt.Fprintf(&b, ":57A:%s\n", rcv)
		}
		if !o.no59 {
			k := r.Intn(len(names))
			fmt.Fprintf(&b, ":59:/%s\n%s\n", alnum(r, 20, digits), names[k])
		}
		if r.Intn(10) < 7 {
			fmt.Fprintf(&b, ":70:/INV/%s\n", alnum(r, 8, digits))
		}
		ch := []string{"SHA", "SHA", "SHA", "OUR", "BEN"}[r.Intn(5)]
		fmt.Fprintf(&b, ":71A:%s\n", ch)
		if ch == "BEN" {
			fmt.Fprintf(&b, ":71F:%s%s\n", ccy, amount(rand.New(rand.NewSource(1)), ccy, false))
		}
	case "202", "202COV":
		fmt.Fprintf(&b, ":21:%s\n:32A:%s%s%s\n", alnum(r, 16, upnum), ymd, ccy, amount(r, ccy, false))
		if r.Intn(2) == 0 {
			fmt.Fprintf(&b, ":52A:%s\n", sender)
		}
		fmt.Fprintf(&b, ":58A:%s\n", banks[r.Intn(len(banks))])
		if typ == "202COV" {
			party("50K")
			fmt.Fprintf(&b, ":59:/%s\n%s\n", alnum(r, 20, digits), names[r.Intn(len(names))])
		}
	case "940", "950":
		bal := amount(r, ccy, false)
		fmt.Fprintf(&b, ":25:%s\n:28C:%d/1\n:60F:C%s%s%s\n", alnum(r, 14, digits), r.Intn(300)+1, t.AddDate(0, 0, -1).Format("060102"), ccy, bal)
		for k := 0; k < 3+r.Intn(6); k++ {
			fmt.Fprintf(&b, ":61:%s%s%sNTRF%s//%s\n", ymd, t.Format("0102"), []string{"C", "D"}[r.Intn(2)]+amount(r, ccy, false), alnum(r, 10, upnum), alnum(r, 12, digits))
			if typ == "940" {
				fmt.Fprintf(&b, ":86:%s\n", names[r.Intn(len(names))])
			}
		}
		fmt.Fprintf(&b, ":62F:C%s%s%s\n", ymd, ccy, amount(r, ccy, false))
	case "900", "910":
		fmt.Fprintf(&b, ":21:%s\n:25:%s\n:32A:%s%s%s\n", alnum(r, 16, upnum), alnum(r, 14, digits), ymd, ccy, amount(r, ccy, false))
		if typ == "910" {
			fmt.Fprintf(&b, ":52A:%s\n", banks[r.Intn(len(banks))])
		}
	case "199":
		fmt.Fprintf(&b, ":21:%s\n:79:RE YOUR PAYMENT %s\nPLEASE ADVISE STATUS\nREGARDS\n", alnum(r, 16, upnum), alnum(r, 16, upnum))
	}
	b.WriteString("-}")
	if !o.noTrailer {
		fmt.Fprintf(&b, "{5:{CHK:%s}}", alnum(r, 12, "0123456789ABCDEF"))
	}
	b.WriteString("\n")
	m := msg{t: t, text: b.String(), typ: "MT" + mt, sender: sender, ccy: ccy}
	if typ == "202COV" {
		m.typ = "MT202COV" // reported as MT202 in block 2; kept apart for injection only
	}
	if o.noBlock2 {
		m.typ = "(no block 2)"
	}
	return m
}

func ccyCountry(r *rand.Rand) string {
	return []string{"GB", "DE", "FR", "US", "CH"}[r.Intn(5)]
}

func swiftTruth(msgs []msg) Truth {
	types := map[string]int{}
	senders := map[string]int{}
	ccys := map[string]int{}
	for _, m := range msgs {
		typ := m.typ
		if typ == "MT202COV" {
			typ = "MT202"
		}
		types[typ]++
		if typ == "MT103" {
			senders[m.sender]++
			ccys[m.ccy]++
		}
	}
	var checks []Check
	for _, k := range sortedKeys(types) {
		if k == "(no block 2)" {
			continue
		}
		checks = append(checks, Check{"count " + k, `\b` + k + `\b`, num(types[k])})
	}
	for _, kv := range top(senders, 3) {
		checks = append(checks, Check{"top MT103 sender " + kv.k, kv.k, num(kv.v)})
	}
	for _, kv := range top(ccys, 5) {
		checks = append(checks, Check{"MT103 currency " + kv.k, `\b` + kv.k + `\b`, num(kv.v)})
	}
	checks = append(checks,
		Check{"MT103 missing :59: (17)", `(?i)(:?59:?|beneficiary)`, num(17)},
		Check{"amount with '.' decimal (23)", `(?i)(decimal|period|dot|point|"\."|\d\.\d)`, num(23)},
		Check{"duplicate :20: references (12)", `(?i)(duplicat|reuse|same (reference|:20:|trn))`, num(12)},
		Check{"MT199 burst from " + burstBank + " (40)", burstBank, num(40)},
		Check{"missing {5:} trailer (9)", `(?i)(trailer|\{5|block 5|chk)`, num(9)},
		Check{"MT202 COV missing UETR {121:} (31)", `(?i)(121|uetr)`, num(31)},
		Check{"messages with no block 2 (5)", `(?i)(block 2|\{2|truncat|unparse|header)`, num(5)},
	)
	return Truth{Facts: map[string]any{"types": types, "mt103_senders_top": top(senders, 5), "mt103_ccy_top": top(ccys, 6)}, Checks: checks}
}

// ------------------------------------------------------------------ Type B

var airlines = []string{"XQ", "ZT", "QV", "KX", "WJ"}
var stations = []string{"LHR", "JFK", "FRA", "CDG", "DXB", "SIN", "AMS", "MAD", "IST", "ORD", "ATL", "HKG", "NRT", "SYD", "YYZ", "BOM"}

type tbOpts struct {
	malformed, noEA, garbled bool
	delay                    string
}

func genTypeB(n int, seed int64) []msg {
	r := rand.New(rand.NewSource(seed))
	start := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	span := 48 * time.Hour
	aw := []float64{40, 25, 15, 10, 10}
	codes := []string{"93", "81", "15", "63", "41", "11", "32", "71", "89", "19"}
	cw := []float64{30, 20, 10, 8, 7, 6, 6, 5, 5, 3}
	var out []msg
	// each loop makes one flight leg: departure MVT, LDM, sometimes CPM, arrival MVT
	for len(out) < n {
		t := start.Add(time.Duration(r.Int63n(int64(span))))
		al := airlines[pick(r, aw)]
		fn := fmt.Sprintf("%04d", r.Intn(9000)+1)
		reg := "G" + alnum(r, 4, upper)
		from := stations[r.Intn(len(stations))]
		to := stations[r.Intn(len(stations))]
		for to == from {
			to = stations[r.Intn(len(stations))]
		}
		o := tbOpts{}
		if r.Intn(100) < 22 {
			o.delay = codes[pick(r, cw)]
		}
		out = append(out, mvtDep(r, t, al, fn, reg, from, to, o))
		out = append(out, ldm(r, t.Add(5*time.Minute), al, fn, reg, from, to))
		if r.Intn(5) == 0 {
			out = append(out, cpm(r, t.Add(9*time.Minute), al, fn, reg, from, to))
		}
		out = append(out, mvtArr(r, t.Add(time.Duration(90+r.Intn(500))*time.Minute), al, fn, reg, to))
	}
	if n < 5000 {
		return out
	}
	used := map[int]bool{}
	choose := func(k int, ok func(m msg) bool) []int {
		var idx []int
		for len(idx) < k {
			i := r.Intn(len(out))
			if !used[i] && ok(out[i]) {
				used[i] = true
				idx = append(idx, i)
			}
		}
		return idx
	}
	isDep := func(m msg) bool { return m.departure }
	isArr := func(m msg) bool { return m.typ == "MVT" && !m.departure }
	for _, i := range choose(14, isArr) {
		out[i].text = malform(out[i].text)
		out[i].typ, out[i].departure, out[i].delayed = "MVT", false, false
		out[i].station = "(malformed)"
	}
	for _, i := range choose(21, isDep) {
		m := out[i]
		out[i] = mvtDep(rand.New(rand.NewSource(int64(i))), m.t, m.airline, "0"+fmt.Sprint(100+i%900), "G"+alnum(r, 4, upper), m.station, "LHR", tbOpts{noEA: true, delay: m.delay})
	}
	for _, i := range choose(6, isArr) {
		out[i].text = strings.Replace(out[i].text, "\nMVT\n", "\nMV7\n", 1)
		out[i].typ, out[i].departure, out[i].delayed = "MV7", false, false
	}
	// 37 diversions
	for k := 0; k < 37; k++ {
		t := start.Add(time.Duration(r.Int63n(int64(span))))
		al := airlines[pick(r, aw)]
		var b strings.Builder
		alt := stations[r.Intn(len(stations))]
		fmt.Fprintf(&b, "QU HDQOO%s %sKO%s\n.%sKO%s %s\nDIV\n%s%04d/%s.G%s.%s\nEA%s %s\nSI DIVERTED DUE %s\n",
			al, alt, al, alt, al, t.Format("021504"), al, r.Intn(9000)+1, t.Format("02"), alnum(r, 4, upper), stations[r.Intn(len(stations))],
			t.Add(40*time.Minute).Format("1504"), alt, []string{"WEATHER", "MEDICAL EMERGENCY", "TECHNICAL"}[r.Intn(3)])
		out = append(out, msg{t: t, text: b.String(), typ: "DIV", airline: al})
	}
	// burst: 60 departures from FRA delayed with code 75 (de-icing), 10 Nov 06:00-09:00
	b0 := time.Date(2026, 11, 10, 6, 0, 0, 0, time.UTC)
	for k := 0; k < 60; k++ {
		t := b0.Add(time.Duration(k) * 3 * time.Minute)
		al := airlines[pick(r, aw)]
		out = append(out, mvtDep(r, t, al, fmt.Sprintf("%04d", r.Intn(9000)+1), "G"+alnum(r, 4, upper), "FRA", stations[r.Intn(len(stations))], tbOpts{delay: "75"}))
	}
	return out
}

func header(t time.Time, al, st string) string {
	return fmt.Sprintf("QU HDQOO%s %sKO%s\n.%sKO%s %s\n", al, st, al, st, al, t.Format("021504"))
}

func mvtDep(r *rand.Rand, t time.Time, al, fn, reg, from, to string, o tbOpts) msg {
	var b strings.Builder
	b.WriteString(header(t, al, from))
	sched := t.Add(-time.Duration(r.Intn(10)) * time.Minute)
	if o.delay != "" {
		sched = t.Add(-time.Duration(15+r.Intn(120)) * time.Minute)
	}
	fmt.Fprintf(&b, "MVT\n%s%s/%s.%s.%s\n", al, fn, t.Format("02"), reg, from)
	if o.noEA {
		fmt.Fprintf(&b, "AD%s/%s\n", t.Add(-8*time.Minute).Format("1504"), t.Format("1504"))
	} else {
		fmt.Fprintf(&b, "AD%s/%s EA%s %s\n", t.Add(-8*time.Minute).Format("1504"), t.Format("1504"), t.Add(time.Duration(80+r.Intn(500))*time.Minute).Format("1504"), to)
	}
	if o.delay != "" {
		d := t.Sub(sched)
		fmt.Fprintf(&b, "DL%s/%02d%02d\n", o.delay, int(d.Hours()), int(d.Minutes())%60)
	}
	if r.Intn(4) == 0 {
		fmt.Fprintf(&b, "PX%d\n", 80+r.Intn(220))
	}
	if r.Intn(6) == 0 {
		b.WriteString("SI " + []string{"NIL", "ALL DOORS CLOSED", "CREW CHANGE COMPLETE", "FUEL 12400"}[r.Intn(4)] + "\n")
	}
	return msg{t: t, text: b.String(), typ: "MVT", airline: al, station: from, delay: o.delay, delayed: o.delay != "", departure: true}
}

func mvtArr(r *rand.Rand, t time.Time, al, fn, reg, at string) msg {
	var b strings.Builder
	b.WriteString(header(t, al, at))
	fmt.Fprintf(&b, "MVT\n%s%s/%s.%s.%s\nAA%s/%s\n", al, fn, t.Format("02"), reg, at, t.Add(-6*time.Minute).Format("1504"), t.Format("1504"))
	return msg{t: t, text: b.String(), typ: "MVT", airline: al, station: at}
}

func ldm(r *rand.Rand, t time.Time, al, fn, reg, from, to string) msg {
	var b strings.Builder
	b.WriteString(header(t, al, from))
	pax := 80 + r.Intn(220)
	fmt.Fprintf(&b, "LDM\n%s%s/%s.%s.J%d.2/%d\n-%s.%d/%d/%d.T%d.1/%d.2/%d.PAX/%d/%d.PAD/0/0\n",
		al, fn, t.Format("02"), reg, 8+r.Intn(30), 4+r.Intn(4), to, pax-20, 18, 2, 1500+r.Intn(4000), 400+r.Intn(1500), 300+r.Intn(1500), 20, pax-20)
	if r.Intn(3) == 0 {
		b.WriteString("SI EXB" + fmt.Sprint(r.Intn(300)) + "KG\n")
	}
	return msg{t: t, text: b.String(), typ: "LDM", airline: al}
}

func cpm(r *rand.Rand, t time.Time, al, fn, reg, from, to string) msg {
	var b strings.Builder
	b.WriteString(header(t, al, from))
	fmt.Fprintf(&b, "CPM\n%s%s/%s.%s.%s\n", al, fn, t.Format("02"), reg, from)
	for k := 0; k < 2+r.Intn(4); k++ {
		fmt.Fprintf(&b, "-%d1/AKE%05d%s/%s/%d/C\n", k+1, r.Intn(99999), al, to, 200+r.Intn(1200))
	}
	b.WriteString("SI NIL\n")
	return msg{t: t, text: b.String(), typ: "CPM", airline: al}
}

// malform drops the slash and dots from the flight line.
func malform(text string) string {
	lines := strings.Split(text, "\n")
	f := lines[3]
	f = strings.Replace(f, "/", " ", 1)
	f = strings.ReplaceAll(f, ".", " ")
	lines[3] = f
	return strings.Join(lines, "\n")
}

func typeBTruth(msgs []msg) Truth {
	types := map[string]int{}
	codes := map[string]int{}
	delayedAt := map[string]int{}
	depBy := map[string]int{}
	delayed := 0
	for _, m := range msgs {
		types[m.typ]++
		if m.departure {
			depBy[m.airline]++
			if m.delayed {
				delayed++
				codes[m.delay]++
				delayedAt[m.station]++
			}
		}
	}
	var checks []Check
	for _, k := range sortedKeys(types) {
		if k == "MV7" {
			continue
		}
		checks = append(checks, Check{"count " + k, `\b` + k + `\b`, num(types[k])})
	}
	checks = append(checks, Check{"delayed departures", `(?i)delay`, num(delayed)})
	for _, kv := range top(codes, 3) {
		checks = append(checks, Check{"delay code " + kv.k, `\b` + kv.k + `\b`, num(kv.v)})
	}
	st := top(delayedAt, 1)[0]
	checks = append(checks, Check{"most delayed station " + st.k, st.k, num(st.v)})
	a := top(depBy, 1)[0]
	checks = append(checks, Check{"airline with most departures " + a.k, `\b` + a.k + `\b`, num(a.v)})
	checks = append(checks,
		Check{"FRA code-75 burst (60)", `(?i)(\b75\b|de-?ic)`, num(60)},
		Check{"diversions (37)", `(?i)(DIV|divert)`, num(37)},
		Check{"malformed flight lines (14)", `(?i)(malform|flight line|invalid|bad)`, num(14)},
		Check{"departures missing EA (21)", `(?i)(\bEA\b|estimated arrival|without arrival|no arrival)`, num(21)},
		Check{"unknown message id MV7 (6)", `MV7`, num(6)},
	)
	return Truth{Facts: map[string]any{"types": types, "delay_codes": top(codes, 12), "delayed_departures": delayed, "delayed_by_station": top(delayedAt, 5), "departures_by_airline": top(depBy, 5)}, Checks: checks}
}

// ---------------------------------------------------------------- helpers

type kv struct {
	k string
	v int
}

func (x kv) MarshalJSON() ([]byte, error) { return json.Marshal([]any{x.k, x.v}) }

func top(m map[string]int, n int) []kv {
	var all []kv
	for k, v := range m {
		all = append(all, kv{k, v})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].v > all[j].v || (all[i].v == all[j].v && all[i].k < all[j].k) })
	if len(all) > n {
		all = all[:n]
	}
	return all
}

func sortedKeys(m map[string]int) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
