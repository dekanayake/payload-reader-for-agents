// Package drain implements the Drain online log-template miner
// (He et al., "Drain: An Online Log Parsing Approach with Fixed Depth Tree", ICWS 2017).
//
// Lines are routed through a shallow tree (token count, then the first few
// tokens) to a small list of candidate clusters. The line joins the most
// similar cluster if similarity >= SimTh; positions that differ become "<*>".
package drain

import (
	"strconv"
	"strings"
)

// Wild is the placeholder for a variable token.
const Wild = "<*>"

// Cluster is one log template and how many lines it absorbed.
type Cluster struct {
	ID     int
	Tokens []string
	Size   int
}

// Template returns the template as a single string.
func (c *Cluster) Template() string { return strings.Join(c.Tokens, " ") }

type node struct {
	children map[string]*node
	clusters []*Cluster
}

func newNode() *node { return &node{children: map[string]*node{}} }

// Drain is the miner state.
type Drain struct {
	Depth       int     // tree depth incl. root and length layer; prefix tokens used = Depth-2
	SimTh       float64 // minimum similarity to join a cluster
	MaxChildren int     // max children per internal node before routing to "<*>"
	Clusters    []*Cluster
	root        *node
}

// New returns a miner. Typical values: depth 4, simTh 0.8, maxChildren 100.
func New(depth int, simTh float64, maxChildren int) *Drain {
	if depth < 3 {
		depth = 3
	}
	return &Drain{Depth: depth, SimTh: simTh, MaxChildren: maxChildren, root: newNode()}
}

// HasDigit reports whether s contains an ASCII digit.
func HasDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

func (d *Drain) route(n *node, tok string) *node {
	if c, ok := n.children[tok]; ok {
		return c
	}
	if tok != Wild && len(n.children) >= d.MaxChildren-1 {
		tok = Wild
		if c, ok := n.children[tok]; ok {
			return c
		}
	}
	c := newNode()
	n.children[tok] = c
	return c
}

func (d *Drain) leaf(tokens []string) *node {
	n := d.route(d.root, "L"+strconv.Itoa(len(tokens)))
	for i := 0; i < d.Depth-2 && i < len(tokens); i++ {
		t := tokens[i]
		if HasDigit(t) {
			t = Wild
		}
		n = d.route(n, t)
	}
	return n
}

// similarity = template tokens equal to the line's real words / the line's real words.
// Positions the masker already turned into <*> (timestamps, ids, numbers) are
// ignored, so a long masked header can't make two different messages look alike.
// A template wildcard facing a real word counts as a mismatch, which stops an
// over-general template from absorbing unrelated messages.
func similarity(tmpl, toks []string) float64 {
	words, eq := 0, 0
	for i, t := range toks {
		if t == Wild {
			continue
		}
		words++
		if tmpl[i] == t {
			eq++
		}
	}
	if words == 0 {
		return 1
	}
	return float64(eq) / float64(words)
}

// Add assigns tokens (already masked) to a cluster, creating one if needed.
func (d *Drain) Add(tokens []string) *Cluster {
	n := d.leaf(tokens)
	var best *Cluster
	bestSim := -1.0
	for _, c := range n.clusters {
		if s := similarity(c.Tokens, tokens); s > bestSim {
			best, bestSim = c, s
		}
	}
	if best != nil && bestSim >= d.SimTh {
		for i, t := range best.Tokens {
			if t != Wild && t != tokens[i] {
				best.Tokens[i] = Wild
			}
		}
		best.Size++
		return best
	}
	c := &Cluster{ID: len(d.Clusters) + 1, Tokens: append([]string(nil), tokens...), Size: 1}
	d.Clusters = append(d.Clusters, c)
	n.clusters = append(n.clusters, c)
	return c
}
