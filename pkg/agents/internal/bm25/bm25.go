// Package bm25 ranks a small, fixed set of documents against a free-text
// query with Okapi BM25.
//
// A document is a list of weighted fields, so a match in a heavily weighted
// field (a tool's name, say) counts for more than one in a long description:
// each occurrence of a term adds its field's weight to the term frequency and
// to the document length, a simplified BM25F.
package bm25

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// Standard Okapi parameters: k1 bounds how much repeating a term helps, b how
// much a long document is penalised.
const (
	k1 = 1.2
	b  = 0.75
)

// Field is one weighted piece of a document's text.
type Field struct {
	Text   string
	Weight float64
}

// Result is a document that matched, by its position in the slice given to
// New.
type Result struct {
	Doc   int
	Score float64
}

// Index is an immutable BM25 index. It is safe for concurrent searches.
type Index struct {
	docs   []document
	df     map[string]int
	avgLen float64
}

type document struct {
	tf     map[string]float64
	length float64
}

// New indexes docs. A field with no positive weight counts once.
func New(docs [][]Field) *Index {
	ix := &Index{docs: make([]document, len(docs)), df: map[string]int{}}
	var total float64
	for i, fields := range docs {
		d := document{tf: map[string]float64{}}
		for _, f := range fields {
			w := f.Weight
			if w <= 0 {
				w = 1
			}
			for _, term := range Tokenize(f.Text) {
				d.tf[term] += w
				d.length += w
			}
		}
		for term := range d.tf {
			ix.df[term]++
		}
		total += d.length
		ix.docs[i] = d
	}
	if len(docs) > 0 {
		ix.avgLen = total / float64(len(docs))
	}
	return ix
}

// Search returns the documents that share at least one term with query, best
// first, at most limit of them (all when limit <= 0). Equal scores keep the
// order the documents were indexed in.
func (ix *Index) Search(query string, limit int) []Result {
	terms := uniq(Tokenize(query))
	if len(terms) == 0 || len(ix.docs) == 0 || ix.avgLen == 0 {
		return nil
	}
	n := float64(len(ix.docs))
	var results []Result
	for i, d := range ix.docs {
		var score float64
		for _, term := range terms {
			tf := d.tf[term]
			if tf == 0 {
				continue
			}
			df := float64(ix.df[term])
			// The "+1" form of IDF stays positive for a term in every
			// document, so a query that only uses common words still ranks.
			idf := math.Log(1 + (n-df+0.5)/(df+0.5))
			score += idf * tf * (k1 + 1) / (tf + k1*(1-b+b*d.length/ix.avgLen))
		}
		if score > 0 {
			results = append(results, Result{Doc: i, Score: score})
		}
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].Score > results[j].Score })
	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}
	return results
}

// Tokenize splits text into lowercase terms. It breaks on anything that is
// not a letter or digit, and inside identifiers on snake_case, kebab-case and
// camelCase boundaries, so "getUserByID" and "get_user_by_id" both give
// "get", "user", "id". Stop words are dropped and plurals are folded to their
// singular, so "users" finds "user".
func Tokenize(text string) []string {
	var terms []string
	for _, word := range splitWords(text) {
		term := singular(strings.ToLower(word))
		if term == "" || stopWords[term] {
			continue
		}
		terms = append(terms, term)
	}
	return terms
}

// splitWords splits on non-alphanumerics and on camelCase boundaries:
// a lower-to-upper change ("userId" -> "user", "Id") and the end of an
// acronym ("HTTPServer" -> "HTTP", "Server").
func splitWords(text string) []string {
	var words []string
	runes := []rune(text)
	start := -1
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			if start >= 0 {
				words = append(words, string(runes[start:i]))
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
			continue
		}
		prev := runes[i-1]
		boundary := unicode.IsUpper(r) && unicode.IsLower(prev) ||
			unicode.IsUpper(r) && unicode.IsUpper(prev) && i+1 < len(runes) && unicode.IsLower(runes[i+1])
		if boundary {
			words = append(words, string(runes[start:i]))
			start = i
		}
	}
	if start >= 0 {
		words = append(words, string(runes[start:]))
	}
	return words
}

// singular folds the common English plural endings. It is deliberately
// crude: tool text is short, and a miss only costs a match, never a wrong one
// of any consequence.
func singular(w string) string {
	switch {
	case len(w) > 4 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 5 && strings.HasSuffix(w, "uses"):
		// Words ending in -us: "statuses" -> "status".
		return w[:len(w)-2]
	case len(w) > 4 && (strings.HasSuffix(w, "sses") || strings.HasSuffix(w, "xes") || strings.HasSuffix(w, "ches") || strings.HasSuffix(w, "shes")):
		return w[:len(w)-2]
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is"):
		return w[:len(w)-1]
	}
	return w
}

func uniq(terms []string) []string {
	seen := make(map[string]bool, len(terms))
	out := terms[:0:0]
	for _, t := range terms {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// stopWords are words that say nothing about what a tool does. Kept short on
// purpose: words like "get", "list" or "create" are what queries are made of.
var stopWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true,
	"be": true, "by": true, "for": true, "from": true, "i": true, "in": true,
	"into": true, "is": true, "it": true, "its": true, "me": true, "my": true,
	"of": true, "on": true, "or": true, "s": true, "that": true, "the": true,
	"this": true, "to": true, "tool": true, "use": true, "was": true,
	"which": true, "will": true, "with": true, "you": true, "your": true,
}
