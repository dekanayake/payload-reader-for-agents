// Package regexgen turns a Drain template into a regular expression.
// Fixed words stay literal; each <*> becomes a named capture group whose
// pattern is inferred from real values seen in that slot (int, ip, datetime,
// hex, a character "shape" such as R\d+-M\d+, a small enum, or \S+).
package regexgen

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/dekanayake/payload-reader-for-agents/internal/drain"
)

// Slot describes one variable position.
type Slot struct {
	Name    string // capture group name: s0, s1, ...
	Token   int    // token position in the template
	Type    string // int, float, ipv4, ip:port, datetime, hex, enum, shape, any
	Pattern string
	After   string // the fixed word before it, for humans
}

var types = []struct{ name, pat string }{ // order matters: most specific first
	{"int", `-?\d+`},
	{"float", `-?\d+\.\d+`},
	{"ipv4", `\d{1,3}(?:\.\d{1,3}){3}`},
	{"ip:port", `\d{1,3}(?:\.\d{1,3}){3}:\d+:?`},
	{"datetime", `\d{4}[-./]\d{2}[-./]\d{2}(?:[-T ][\d:.]+)?`},
	{"hex", `(?:0x)?[0-9a-fA-F]+`},
}

var compiled = func() []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, t := range types {
		out = append(out, regexp.MustCompile(`^(?:`+t.pat+`)$`))
	}
	return out
}()

func allMatch(re *regexp.Regexp, vals []string) bool {
	for _, v := range vals {
		if !re.MatchString(v) {
			return false
		}
	}
	return true
}

// shape generalises a value: runs of digits -> \d+, runs of letters -> [A-Za-z]+
// (strict), or runs of letters/digits -> [A-Za-z0-9]+ (loose); punctuation stays literal.
func shape(v string, loose bool) string {
	var b strings.Builder
	cls := func(r rune) int {
		switch {
		case r >= '0' && r <= '9':
			if loose {
				return 1
			}
			return 2
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_':
			return 1
		}
		return 0
	}
	rs := []rune(v)
	for i := 0; i < len(rs); {
		c := cls(rs[i])
		if c == 0 {
			b.WriteString(regexp.QuoteMeta(string(rs[i])))
			i++
			continue
		}
		j := i
		for j < len(rs) && cls(rs[j]) == c {
			j++
		}
		switch {
		case loose:
			b.WriteString(`[A-Za-z0-9_]+`)
		case c == 2:
			b.WriteString(`\d+`)
		default:
			b.WriteString(`[A-Za-z_]+`)
		}
		i = j
	}
	return b.String()
}

func sameShape(vals []string, loose bool) (string, bool) {
	if len(vals) == 0 {
		return "", false
	}
	s := shape(vals[0], loose)
	for _, v := range vals[1:] {
		if shape(v, loose) != s {
			return "", false
		}
	}
	return s, true
}

// Infer picks a pattern for one slot from its observed values.
func Infer(vals []string) (typ, pat string) {
	if len(vals) == 0 {
		return "any", `\S+`
	}
	for i, re := range compiled {
		if allMatch(re, vals) {
			return types[i].name, types[i].pat
		}
	}
	distinct := map[string]bool{}
	for _, v := range vals {
		distinct[v] = true
	}
	// few distinct digit-free words seen many times: an enum (e.g. KERNEL|MMCS)
	if len(distinct) <= 6 && len(vals) >= 3*len(distinct) && !anyDigit(distinct) {
		var ks []string
		for k := range distinct {
			ks = append(ks, regexp.QuoteMeta(k))
		}
		sort.Strings(ks)
		return "enum", `(?:` + strings.Join(ks, "|") + `)`
	}
	if s, ok := sameShape(vals, false); ok {
		return "shape", s
	}
	if s, ok := sameShape(vals, true); ok {
		return "shape", s
	}
	return "any", `\S+`
}

func anyDigit(m map[string]bool) bool {
	for k := range m {
		if drain.HasDigit(k) {
			return true
		}
	}
	return false
}

// Build makes the regex for a template from sample lines (already tokenized).
// Samples with a different token count are ignored for inference.
func Build(tmpl []string, samples [][]string) (string, []Slot) {
	var slots []Slot
	for i, t := range tmpl {
		if t != drain.Wild {
			continue
		}
		var vals []string
		for _, s := range samples {
			if len(s) == len(tmpl) {
				vals = append(vals, s[i])
			}
		}
		typ, pat := Infer(vals)
		after := "^"
		if i > 0 {
			after = tmpl[i-1]
		}
		slots = append(slots, Slot{Name: fmt.Sprintf("s%d", len(slots)), Token: i, Type: typ, Pattern: pat, After: after})
	}
	return Assemble(tmpl, slots), slots
}

// Assemble builds the regex string from a template and its slots.
func Assemble(tmpl []string, slots []Slot) string {
	byTok := map[int]Slot{}
	for _, s := range slots {
		byTok[s.Token] = s
	}
	var parts []string
	for i, t := range tmpl {
		switch {
		case t == "<...>": // line was capped at MaxTokens
			parts = append(parts, `.*`)
		case t == drain.Wild:
			s := byTok[i]
			parts = append(parts, `(?P<`+s.Name+`>`+s.Pattern+`)`)
		default:
			parts = append(parts, regexp.QuoteMeta(t))
		}
	}
	return `^\s*` + strings.Join(parts, `\s+`) + `\s*$`
}

// Widen replaces the pattern of every slot that rejects a value seen in the
// missed lines with \S+ (the regex form of <*>). It returns the new slots and
// how many were widened.
func Widen(slots []Slot, nTokens int, missed [][]string) ([]Slot, int) {
	out := append([]Slot(nil), slots...)
	widened := 0
	for k, s := range out {
		re := regexp.MustCompile(`^(?:` + s.Pattern + `)$`)
		for _, toks := range missed {
			if len(toks) == nTokens && !re.MatchString(toks[s.Token]) {
				out[k].Type, out[k].Pattern = "any(fallback)", `\S+`
				widened++
				break
			}
		}
	}
	return out, widened
}

// Describe renders slots compactly: "s0=int s3=ip:port(after 'to')".
func Describe(slots []Slot) string {
	var b []string
	for _, s := range slots {
		b = append(b, fmt.Sprintf("%s=%s(after %q)", s.Name, s.Type, s.After))
	}
	return strings.Join(b, " ")
}
