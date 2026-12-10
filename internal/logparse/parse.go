// Package logparse turns raw log lines into masked tokens and timestamps.
package logparse

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dekanayake/payload-reader-for-agents/internal/drain"
)

// MaxTokens caps very long lines so one giant line can't blow up the tree.
const MaxTokens = 64

var hexRe = regexp.MustCompile(`^(0x)?[0-9a-fA-F]{8,}$`)

// Tokens splits on whitespace and caps the count.
func Tokens(line string) []string {
	t := strings.Fields(line)
	if len(t) > MaxTokens {
		t = append(t[:MaxTokens-1], "<...>")
	}
	return t
}

// Mask replaces variable-looking tokens with "<*>": anything containing a digit
// (numbers, IPs, timestamps, node ids, paths with ids) and long hex strings.
func Mask(tokens []string) []string {
	out := make([]string, len(tokens))
	for i, t := range tokens {
		if drain.HasDigit(t) || hexRe.MatchString(t) {
			out[i] = drain.Wild
		} else {
			out[i] = t
		}
	}
	return out
}

var (
	isoRe    = regexp.MustCompile(`(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2}):(\d{2})`)
	dashRe   = regexp.MustCompile(`(\d{4})-(\d{2})-(\d{2})-(\d{2})\.(\d{2})\.(\d{2})`) // BGL style
	epochRe  = regexp.MustCompile(`^\D{0,20}\b(1[0-9]{9})\b`)
	syslogRe = regexp.MustCompile(`^([A-Z][a-z]{2}) +(\d{1,2}) (\d{2}):(\d{2}):(\d{2})`)
)

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func ymd(m []string) int64 {
	return time.Date(atoi(m[1]), time.Month(atoi(m[2])), atoi(m[3]),
		atoi(m[4]), atoi(m[5]), atoi(m[6]), 0, time.UTC).Unix()
}

// Timestamp extracts a unix time from the start of a line, or returns 0.
func Timestamp(line string) int64 {
	head := line
	if len(head) > 100 {
		head = head[:100]
	}
	if m := isoRe.FindStringSubmatch(head); m != nil {
		return ymd(m)
	}
	if m := dashRe.FindStringSubmatch(head); m != nil {
		return ymd(m)
	}
	if m := epochRe.FindStringSubmatch(head); m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		return n
	}
	if m := syslogRe.FindStringSubmatch(head); m != nil {
		t, err := time.Parse("Jan 2 15:04:05 2006", m[1]+" "+m[2]+" "+m[3]+":"+m[4]+":"+m[5]+" 2000")
		if err == nil {
			return t.Unix()
		}
	}
	return 0
}

// IsContinuation reports whether a line belongs to the previous record:
// indented lines (stack traces, pretty-printed JSON bodies) and lines made only
// of closing brackets, such as the unindented "}" that ends a pretty-printed
// JSON payload.
func IsContinuation(line string) bool {
	if len(line) == 0 {
		return false
	}
	if line[0] == ' ' || line[0] == '\t' {
		return true
	}
	closer := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '}', ']', ')':
			closer = true
		case ',', ';', '\r':
		default:
			return false
		}
	}
	return closer
}

// FormatTS renders a unix time compactly in UTC.
func FormatTS(ts int64) string {
	if ts == 0 {
		return "?"
	}
	return time.Unix(ts, 0).UTC().Format("2006-01-02 15:04:05")
}
