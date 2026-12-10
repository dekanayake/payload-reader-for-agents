// Package jsonshape groups JSON records by shape instead of by words.
//
// A record's shape is:
//   - its discriminators: short string fields with few distinct values that say
//     what KIND of record it is (e.g. type=PushEvent, payload.action=opened),
//     detected automatically from a sample of records;
//   - its set of field paths (arrays collapsed to path[]), with value types.
//
// Records with the same discriminators join an existing shape when their path
// sets overlap enough (Jaccard >= SimTh); otherwise they start a new shape.
// Optional fields therefore stay inside one shape, while real structural
// differences (schema drift) become separate shapes.
package jsonshape

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// MaxDepth limits how deep objects are flattened.
const MaxDepth = 6

// Field is one flattened leaf.
type Field struct {
	Path  string // e.g. payload.commits[].author.name
	Type  string // str, int, float, bool, null, arr, obj
	Value string // scalar value as text ("" for arr/obj)
}

// Flatten parses one JSON object and returns its leaves. For arrays only the
// first element is descended into; the array itself is a field of type arr
// whose Value is its length.
func Flatten(line []byte) ([]Field, error) {
	var v any
	dec := json.NewDecoder(strings.NewReader(string(line)))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var out []Field
	walk(v, "", 0, &out)
	return out, nil
}

func walk(v any, path string, depth int, out *[]Field) {
	switch x := v.(type) {
	case map[string]any:
		if depth >= MaxDepth {
			*out = append(*out, Field{Path: path, Type: "obj"})
			return
		}
		if len(x) == 0 && path != "" {
			*out = append(*out, Field{Path: path, Type: "obj"})
			return
		}
		for k, c := range x {
			p := k
			if path != "" {
				p = path + "." + k
			}
			walk(c, p, depth+1, out)
		}
	case []any:
		*out = append(*out, Field{Path: path + "[]", Type: "arr", Value: strconv.Itoa(len(x))})
		if len(x) > 0 && depth < MaxDepth {
			if _, isObj := x[0].(map[string]any); isObj {
				walk(x[0], path+"[]", depth+1, out)
			}
		}
	case string:
		*out = append(*out, Field{Path: path, Type: "str", Value: x})
	case json.Number:
		t := "int"
		if strings.ContainsAny(string(x), ".eE") {
			t = "float"
		}
		*out = append(*out, Field{Path: path, Type: t, Value: string(x)})
	case bool:
		*out = append(*out, Field{Path: path, Type: "bool", Value: strconv.FormatBool(x)})
	case nil:
		*out = append(*out, Field{Path: path, Type: "null"})
	}
}

// ---------------------------------------------------------- discriminators

// Profiler collects per-path value statistics from a sample of records.
type Profiler struct {
	records int
	seen    map[string]int             // path -> records containing it as a string
	values  map[string]map[string]bool // path -> distinct values (capped)
	bad     map[string]bool            // path has a value that can't be a discriminator
}

// NewProfiler starts an empty profile.
func NewProfiler() *Profiler {
	return &Profiler{seen: map[string]int{}, values: map[string]map[string]bool{}, bad: map[string]bool{}}
}

// MaxKinds: a discriminator has at most this many distinct values.
const MaxKinds = 20

// Add records one flattened record.
func (p *Profiler) Add(fields []Field) {
	p.records++
	for _, f := range fields {
		if f.Type != "str" || p.bad[f.Path] {
			continue
		}
		v := f.Value
		if len(v) == 0 || len(v) > 40 || strings.ContainsAny(v, " \t/:") || hasDigit(v) {
			p.bad[f.Path] = true
			continue
		}
		p.seen[f.Path]++
		m := p.values[f.Path]
		if m == nil {
			m = map[string]bool{}
			p.values[f.Path] = m
		}
		if len(m) <= MaxKinds {
			m[v] = true
		}
	}
}

// Discriminators returns paths that look like "kind" fields: string, short,
// no digits/spaces, 2..MaxKinds distinct values, at most 3 levels deep, and
// present in at least 1% of the sample.
func (p *Profiler) Discriminators() []string {
	var out []string
	for path, n := range p.seen {
		if p.bad[path] || strings.Count(path, ".") > 2 || strings.Contains(path, "[]") {
			continue
		}
		d := len(p.values[path])
		if d >= 2 && d <= MaxKinds && n*100 >= p.records {
			out = append(out, path)
		}
	}
	sort.Slice(out, func(i, j int) bool { // shallow first, then by name
		di, dj := strings.Count(out[i], "."), strings.Count(out[j], ".")
		if di != dj {
			return di < dj
		}
		return out[i] < out[j]
	})
	return out
}

func hasDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- shapes

// Shape is one cluster of records.
type Shape struct {
	ID      int
	Kind    string         // discriminators, e.g. "type=PushEvent payload.ref_type=branch"
	Paths   map[string]int // path -> records of this shape containing it
	Types   map[string]string
	Example map[string]string // first non-empty value seen per path
	Size    int
}

// Grouper assigns records to shapes.
type Grouper struct {
	Disc   []string
	SimTh  float64
	Shapes []*Shape
	byKind map[string][]*Shape
}

// NewGrouper uses the given discriminator paths and Jaccard threshold.
func NewGrouper(disc []string, simTh float64) *Grouper {
	return &Grouper{Disc: disc, SimTh: simTh, byKind: map[string][]*Shape{}}
}

// Add assigns a flattened record to a shape.
func (g *Grouper) Add(fields []Field) *Shape {
	vals := map[string]string{}
	paths := make(map[string]string, len(fields))
	for _, f := range fields {
		paths[f.Path] = f.Type
		if f.Type == "str" {
			vals[f.Path] = f.Value
		}
	}
	var kind []string
	for _, d := range g.Disc {
		if v, ok := vals[d]; ok {
			kind = append(kind, d+"="+v)
		}
	}
	k := strings.Join(kind, " ")
	var best *Shape
	bestSim := -1.0
	for _, s := range g.byKind[k] {
		if lacksRequired(s, paths) {
			continue
		}
		if sim := jaccard(s.Paths, paths); sim > bestSim {
			best, bestSim = s, sim
		}
	}
	if best == nil || bestSim < g.SimTh {
		best = &Shape{ID: len(g.Shapes) + 1, Kind: k, Paths: map[string]int{}, Types: map[string]string{}, Example: map[string]string{}}
		g.Shapes = append(g.Shapes, best)
		g.byKind[k] = append(g.byKind[k], best)
	}
	best.Size++
	for _, f := range fields {
		best.Paths[f.Path]++
		if t, ok := best.Types[f.Path]; !ok {
			best.Types[f.Path] = f.Type
		} else if t != f.Type && !strings.Contains(t, f.Type) {
			best.Types[f.Path] = t + "|" + f.Type
		}
		if best.Example[f.Path] == "" && f.Value != "" {
			v := f.Value
			if len(v) > 60 {
				v = v[:60] + "…"
			}
			best.Example[f.Path] = v
		}
	}
	return best
}

func jaccard(a map[string]int, b map[string]string) float64 {
	inter := 0
	for p := range b {
		if _, ok := a[p]; ok {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 1
	}
	return float64(inter) / float64(union)
}

// Describe renders a shape compactly for the template list: its kind, field
// count, and how it differs from the largest shape of the same kind
// (+path = only here, -path = missing here), which is where schema drift shows.
func (g *Grouper) Describe(s *Shape) string {
	kind := s.Kind
	if kind == "" {
		kind = "(no kind fields)"
	}
	var always, optional int
	for _, n := range s.Paths {
		if n == s.Size {
			always++
		} else {
			optional++
		}
	}
	d := fmt.Sprintf("%s {%d fields", kind, always)
	if optional > 0 {
		d += fmt.Sprintf(", %d optional", optional)
	}
	d += "}"
	sibs := g.byKind[s.Kind]
	if len(sibs) > 1 {
		main := sibs[0]
		for _, x := range sibs {
			if x.Size > main.Size {
				main = x
			}
		}
		if main != s {
			var plus, minus []string
			for p := range s.Paths {
				if _, ok := main.Paths[p]; !ok {
					plus = append(plus, "+"+p)
				}
			}
			for p, n := range main.Paths {
				if _, ok := s.Paths[p]; !ok && n*2 > main.Size {
					minus = append(minus, "-"+p)
				}
			}
			sort.Strings(plus)
			sort.Strings(minus)
			diff := append(plus, minus...)
			if len(diff) > 6 {
				diff = append(diff[:6], fmt.Sprintf("…(%d more)", len(diff)-6))
			}
			d += fmt.Sprintf(" vs main T%d: %s", main.ID, strings.Join(diff, " "))
		}
	}
	return d
}

// TimeFields are path names checked, in order, for a record timestamp.
var TimeFields = []string{"created_at", "timestamp", "@timestamp", "time", "ts", "date", "datetime", "event_time"}

// RequiredShare and RequiredMin: once a shape has RequiredMin records, a path
// present in at least RequiredShare of them is "required", and a record
// missing it starts or joins another shape. Without this, one missing field
// among many barely moves the overlap score, so the outliers hide.
const (
	RequiredShare = 0.99
	RequiredMin   = 50
)

func lacksRequired(s *Shape, paths map[string]string) bool {
	if s.Size < RequiredMin {
		return false
	}
	need := int(RequiredShare * float64(s.Size))
	for p, n := range s.Paths {
		if n >= need {
			if _, ok := paths[p]; !ok {
				return true
			}
		}
	}
	return false
}
