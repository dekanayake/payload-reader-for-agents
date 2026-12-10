package index

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/dekanayake/payload-reader-for-agents/internal/textmsg"
)

// Formats lists the input formats BuildAny accepts ("auto" detects one).
var Formats = []string{"auto", "lines", "jsonl", "swift-mt", "typeb"}

var typeBStart = regexp.MustCompile(`^(QU|QD|QK|QN|QX|QC|QS|SS|FF|GG|KK) [A-Z0-9]{7}`)

// DetectFormat guesses a file's format from its first non-empty lines:
// "jsonl" if they are JSON objects, "swift-mt" if the first starts with
// "{1:", "typeb" if it is a Type B address line, otherwise "lines".
func DetectFormat(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	var lines []string
	for len(lines) < 5 && sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return "lines", nil
	}
	switch first := lines[0]; {
	case strings.HasPrefix(first, "{1:"):
		return "swift-mt", nil
	case typeBStart.MatchString(first):
		return "typeb", nil
	case strings.HasPrefix(first, "{"):
		valid := 0
		for _, l := range lines {
			var v map[string]any
			if json.Unmarshal([]byte(l), &v) == nil {
				valid++
			}
		}
		// Most lines parse as objects (one may be cut off by the 16 MB cap).
		if valid*2 > len(lines) {
			return "jsonl", nil
		}
	}
	return "lines", nil
}

// AnyOptions configures BuildAny.
type AnyOptions struct {
	Format      string    // one of Formats; "" means "auto"
	BaseMonth   time.Time // typeb: month for DDHHMM timestamps (zero: current month)
	RegexConfig string    // lines: regex config file
}

// BuildAny indexes logPath into dbPath in the given (or detected) format with
// default settings, and reports the format it used.
func BuildAny(logPath, dbPath string, o AnyOptions) (Stats, string, error) {
	format := o.Format
	if format == "" || format == "auto" {
		var err error
		if format, err = DetectFormat(logPath); err != nil {
			return Stats{}, "", err
		}
	}
	if tf, ok := textmsg.Lookup(format, o.BaseMonth); ok {
		st, err := BuildText(logPath, dbPath, 0.8, tf)
		return st, format, err
	}
	switch format {
	case "jsonl":
		st, err := BuildJSON(logPath, dbPath, 0.8)
		return st, format, err
	case "lines":
		st, err := Build(logPath, dbPath, Options{Depth: 4, SimTh: 0.8, MaxChildren: 100, RegexConfig: o.RegexConfig})
		return st, format, err
	}
	return Stats{}, "", fmt.Errorf("unknown format %q; use one of %s", format, strings.Join(Formats, ", "))
}
