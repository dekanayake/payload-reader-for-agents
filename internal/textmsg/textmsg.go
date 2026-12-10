// Package textmsg reads multi-line text messages (SWIFT MT, airline Type B)
// and turns each message into tagged fields, so they can be grouped by shape
// like JSON records: the kind is the message type, the shape is the set of
// tags present, and each tag's value is a field.
package textmsg

import (
	"bufio"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dekanayake/payload-reader-for-agents/internal/jsonshape"
)

// Format knows how to split a stream into messages and parse one message.
type Format interface {
	Name() string
	// IsStart reports whether a line begins a new message.
	IsStart(line string) bool
	// Parse turns one message into fields and a unix time (0 if unknown).
	Parse(msg string) ([]jsonshape.Field, int64)
	// Kind returns the paths used as discriminators (the message type).
	Kind() []string
}

// Lookup returns a format by name.
func Lookup(name string, baseMonth time.Time) (Format, bool) {
	switch name {
	case "swift-mt":
		return swiftMT{}, true
	case "typeb":
		return typeB{base: baseMonth}, true
	}
	return nil, false
}

// Record is one message and where it sits in the file.
type Record struct {
	Offset, Len int64
	Text        string
	Lines       int
}

// Reader splits a stream into records using f.IsStart. Lines before the first
// start line form their own record.
type Reader struct {
	r      *bufio.Reader
	f      Format
	offset int64
	cur    strings.Builder
	curOff int64
	curLn  int
	have   bool
	done   bool
}

// NewReader wraps r.
func NewReader(r io.Reader, f Format) *Reader {
	return &Reader{r: bufio.NewReaderSize(r, 1<<20), f: f}
}

// Next returns the next record, or io.EOF.
func (rd *Reader) Next() (Record, error) {
	for !rd.done {
		b, err := rd.r.ReadBytes('\n')
		if len(b) > 0 {
			line := strings.TrimRight(string(b), "\r\n")
			if rd.have && rd.f.IsStart(line) {
				rec := Record{Offset: rd.curOff, Len: rd.offset - rd.curOff, Text: rd.cur.String(), Lines: rd.curLn}
				rd.cur.Reset()
				rd.curOff, rd.curLn = rd.offset, 0
				rd.cur.WriteString(line + "\n")
				rd.curLn++
				rd.offset += int64(len(b))
				return rec, nil
			}
			if !rd.have {
				rd.have, rd.curOff = true, rd.offset
			}
			rd.cur.WriteString(line + "\n")
			rd.curLn++
			rd.offset += int64(len(b))
		}
		if err == io.EOF {
			rd.done = true
			break
		}
		if err != nil {
			return Record{}, err
		}
	}
	if rd.have && rd.cur.Len() > 0 {
		rec := Record{Offset: rd.curOff, Len: rd.offset - rd.curOff, Text: rd.cur.String(), Lines: rd.curLn}
		rd.cur.Reset()
		rd.have = false
		return rec, nil
	}
	return Record{}, io.EOF
}

func str(path, v string) jsonshape.Field { return jsonshape.Field{Path: path, Type: "str", Value: v} }

// ------------------------------------------------------------------ SWIFT MT

// swiftMT parses FIN messages: {1:basic}{2:application}{3:user}{4:\n:tag:value\n...-}{5:trailer}
type swiftMT struct{}

func (swiftMT) Name() string             { return "swift-mt" }
func (swiftMT) Kind() []string           { return []string{"msgtype"} }
func (swiftMT) IsStart(line string) bool { return strings.HasPrefix(line, "{1:") }

var (
	swBlock1 = regexp.MustCompile(`\{1:F01([A-Z0-9]{12})`)
	// output: {2:O + MT + input HHMM + input YYMMDD + sender LT(12) + session/seq(10) + output YYMMDD HHMM + prio}
	swBlock2O = regexp.MustCompile(`\{2:O(\d{3})(\d{4})(\d{6})([A-Z0-9]{12})\d{10}(\d{6})(\d{4})([NUS])?`)
	swBlock2I = regexp.MustCompile(`\{2:I(\d{3})([A-Z0-9]{12})([NUS])?`)
	swBlock3  = regexp.MustCompile(`\{(1\d\d):([^}]*)\}`)
	swTag     = regexp.MustCompile(`^:(\d{2}[A-Z]?):(.*)$`)
	swAmount  = regexp.MustCompile(`^(\d{6})?([A-Z]{3})(.*)$`)
	swBlock5  = regexp.MustCompile(`\{5:(.*)\}?$`)
)

func (swiftMT) Parse(msg string) ([]jsonshape.Field, int64) {
	var out []jsonshape.Field
	var ts int64
	lines := strings.Split(strings.TrimRight(msg, "\n"), "\n")
	head := lines[0]
	if m := swBlock1.FindStringSubmatch(head); m != nil {
		out = append(out, str("receiver", m[1][:8])) // for output messages block 1 is the receiving LT
	}
	if m := swBlock2O.FindStringSubmatch(head); m != nil {
		out = append(out, str("msgtype", "MT"+m[1]), str("sender", m[4][:8]))
		if m[7] != "" {
			out = append(out, str("priority", m[7]))
		}
		if t, err := time.Parse("060102 1504", m[5]+" "+m[6]); err == nil {
			ts = t.Unix()
		}
	} else if m := swBlock2I.FindStringSubmatch(head); m != nil {
		out = append(out, str("msgtype", "MT"+m[1]), str("receiver", m[2][:8]))
	} else {
		out = append(out, str("msgtype", "(no block 2)"))
	}
	for _, m := range swBlock3.FindAllStringSubmatch(head, -1) {
		out = append(out, str("{3}"+m[1], m[2]))
	}
	// block 4 tags; values can continue on following lines
	var tag, val string
	flush := func() {
		if tag == "" {
			return
		}
		out = append(out, str(":"+tag+":", val))
		if tag == "32A" || tag == "32B" || tag == "33B" || tag == "60F" || tag == "62F" || tag == "34F" {
			v := val
			if strings.HasPrefix(tag, "6") && len(v) > 0 { // 60F/62F start with D/C mark
				out = append(out, str(":"+tag+":mark", v[:1]))
				v = v[1:]
			}
			if m := swAmount.FindStringSubmatch(v); m != nil {
				if m[1] != "" {
					out = append(out, str(":"+tag+":date", m[1]))
				}
				out = append(out, str(":"+tag+":ccy", m[2]), str(":"+tag+":amount", m[3]))
			}
		}
		tag, val = "", ""
	}
	for _, l := range lines[1:] {
		switch {
		case strings.HasPrefix(l, "-}"):
			flush()
			if m := swBlock5.FindStringSubmatch(l); m != nil {
				out = append(out, str("{5}", strings.TrimSuffix(m[1], "}")))
			}
		case swTag.MatchString(l):
			flush()
			m := swTag.FindStringSubmatch(l)
			tag, val = m[1], m[2]
		case tag != "":
			val += "⏎" + l
		}
	}
	flush()
	return out, ts
}

// ------------------------------------------------------------- airline Type B

// typeB parses IATA Type B teletype messages (MVT, LDM, DIV, ...):
//
//	QU HDQOOBA LHRKOBA        priority + addresses
//	.LHRKOBA 091215           originator + DDHHMM
//	MVT                       message identifier
//	BA0123/09.GBNWA.LHR       flight / day . registration . station
//	AD1205/1215 EA1530 JFK    elements, keyed by their leading letters
//	DL93/0010
//	SI FREE TEXT
type typeB struct{ base time.Time }

func (typeB) Name() string   { return "typeb" }
func (typeB) Kind() []string { return []string{"msgtype"} }

var (
	tbStart  = regexp.MustCompile(`^(QU|QD|QK|QN|QX|QC|QS|SS|FF|GG|KK) [A-Z0-9]{7}`)
	tbOrigin = regexp.MustCompile(`^\.([A-Z0-9]{7})\s+(\d{2})(\d{2})(\d{2})`)
	tbFlight = regexp.MustCompile(`^([A-Z0-9]{2})(\d{1,4}[A-Z]?)/(\d{2})\.([A-Z0-9-]*)\.?([A-Z0-9./]*)`)
	tbElem   = regexp.MustCompile(`^([A-Z]{2,3})(.*)$`)
)

func (typeB) IsStart(line string) bool { return tbStart.MatchString(line) }

func (t typeB) Parse(msg string) ([]jsonshape.Field, int64) {
	var out []jsonshape.Field
	var ts int64
	lines := strings.Split(strings.TrimRight(msg, "\n"), "\n")
	stage := 0 // 0 addr, 1 origin, 2 msgtype, 3 flight, 4 elements
	msgtype := ""
	for _, l := range lines {
		l = strings.TrimRight(l, " ")
		if l == "" {
			continue
		}
		switch {
		case stage == 0 && tbStart.MatchString(l):
			f := strings.Fields(l)
			out = append(out, str("priority", f[0]), str("to", strings.Join(f[1:], " ")))
			stage = 1
		case stage <= 1 && tbOrigin.MatchString(l):
			m := tbOrigin.FindStringSubmatch(l)
			out = append(out, str("from", m[1]))
			day, _ := strconv.Atoi(m[2])
			hh, _ := strconv.Atoi(m[3])
			mm, _ := strconv.Atoi(m[4])
			b := t.base
			if b.IsZero() {
				b = time.Now().UTC()
			}
			ts = time.Date(b.Year(), b.Month(), day, hh, mm, 0, 0, time.UTC).Unix()
			stage = 2
		case stage <= 2:
			msgtype = strings.Fields(l)[0]
			out = append(out, str("msgtype", msgtype))
			stage = 3
		case stage == 3:
			out = append(out, str("flight", l))
			if m := tbFlight.FindStringSubmatch(l); m != nil {
				out = append(out, str("flight.airline", m[1]), str("flight.number", m[2]), str("flight.day", m[3]), str("flight.reg", m[4]))
				if m[5] != "" {
					out = append(out, str("flight.rest", m[5]))
				}
			} else {
				out = append(out, str("flight.malformed", "true"))
			}
			stage = 4
		default:
			if strings.HasPrefix(l, "-") { // LDM destination / load lines
				out = append(out, str("-dest", strings.TrimPrefix(l, "-")))
				continue
			}
			if m := tbElem.FindStringSubmatch(l); m != nil {
				key, rest := m[1], strings.TrimSpace(m[2])
				// split "AD1205/1215 EA1530 JFK" into AD and EA
				if key == "SI" || key == "SUP" {
					out = append(out, str(key, rest))
					continue
				}
				parts := splitElems(l)
				for _, p := range parts {
					if em := tbElem.FindStringSubmatch(p.key + p.val); em != nil {
						out = append(out, str(p.key, strings.TrimSpace(p.val)))
						if p.key == "DL" { // delay: code(s)/duration(s)
							v := strings.TrimSpace(p.val)
							if i := strings.IndexByte(v, '/'); i > 0 {
								out = append(out, str("DL.code", v[:i]), str("DL.time", v[i+1:]))
							} else {
								out = append(out, str("DL.code", v))
							}
						}
					}
				}
				continue
			}
			out = append(out, str("text", l))
		}
	}
	if msgtype == "" {
		out = append(out, str("msgtype", "(none)"))
	}
	return out, ts
}

type elem struct{ key, val string }

var tbElemSplit = regexp.MustCompile(`(?:^|\s)(AD|AA|EA|ED|EO|NI|RR|FR|DL|EB|DV|PX|TA)`)

// splitElems splits a line holding several MVT elements ("AD1205/1215 EA1530 JFK").
func splitElems(l string) []elem {
	idx := tbElemSplit.FindAllStringSubmatchIndex(l, -1)
	if len(idx) == 0 {
		m := tbElem.FindStringSubmatch(l)
		return []elem{{m[1], m[2]}}
	}
	var out []elem
	for i, ix := range idx {
		end := len(l)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		out = append(out, elem{l[ix[2]:ix[3]], l[ix[3]:end]})
	}
	return out
}
