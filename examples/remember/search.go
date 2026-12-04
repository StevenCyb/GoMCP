package api

import (
	"math"
	"slices"
	"strings"
	"unicode"
)

// Lexical search, the fallback when no embedding endpoint is configured: BM25 over
// stemmed terms where a query term also matches prefixes and typos.

// terms splits text into lowercase words with a crude stem (plural, -ing, -ed).
func terms(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		for _, suf := range []string{"ing", "ed", "es", "s"} {
			if len(w) > len(suf)+3 && strings.HasSuffix(w, suf) {
				w = strings.TrimSuffix(w, suf)
				break
			}
		}
		out = append(out, w)
	}
	return out
}

// trigrams of a word padded with spaces, as a set.
func trigrams(w string) map[string]bool {
	r := []rune("  " + w + " ")
	out := map[string]bool{}
	for i := 0; i+3 <= len(r); i++ {
		out[string(r[i:i+3])] = true
	}
	return out
}

// similarity of two terms in [0,1]: 1 equal, 0.8 prefix (4+ letters), else trigram Dice
// when it is high enough to be a typo.
func similarity(q, d string) float64 {
	switch {
	case q == d:
		return 1
	case len(q) >= 4 && len(d) >= 4 && (strings.HasPrefix(d, q) || strings.HasPrefix(q, d)):
		return 0.8
	case len(q) < 4 || len(d) < 4:
		return 0
	}
	a, b := trigrams(q), trigrams(d)
	common := 0
	for g := range a {
		if b[g] {
			common++
		}
	}
	if dice := 2 * float64(common) / float64(len(a)+len(b)); dice >= 0.6 {
		return dice * 0.7
	}
	return 0
}

type Hit struct {
	Fact
	Score float64 `json:"score"`
}

// rank sorts best first (newer first on ties) and cuts to limit.
func rank(hits []Hit, limit int) []Hit {
	slices.SortStableFunc(hits, func(a, b Hit) int {
		switch {
		case a.Score > b.Score:
			return -1
		case a.Score < b.Score:
			return 1
		}
		return b.ID - a.ID
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

// lexical ranks facts for the query with BM25; tags count as text. Facts that match no
// query term are left out.
func lexical(facts []Fact, query string, limit int) []Hit {
	q := terms(query)
	docs := make([][]string, len(facts))
	total := 0
	for i, f := range facts {
		docs[i] = terms(f.Text + " " + strings.Join(f.Tags, " "))
		total += len(docs[i])
	}
	if len(q) == 0 || total == 0 {
		return nil
	}
	avg := float64(total) / float64(len(facts))

	// tf[i][j]: how strongly doc i contains query term j
	tf := make([][]float64, len(facts))
	df := make([]int, len(q))
	for i, d := range docs {
		tf[i] = make([]float64, len(q))
		for j, qt := range q {
			for _, dt := range d {
				tf[i][j] += similarity(qt, dt)
			}
			if tf[i][j] > 0 {
				df[j]++
			}
		}
	}

	const k1, b = 1.2, 0.75
	var hits []Hit
	for i, f := range facts {
		var score float64
		for j := range q {
			if tf[i][j] == 0 {
				continue
			}
			idf := math.Log(1 + (float64(len(facts))-float64(df[j])+0.5)/(float64(df[j])+0.5))
			norm := tf[i][j] + k1*(1-b+b*float64(len(docs[i]))/avg)
			score += idf * tf[i][j] * (k1 + 1) / norm
		}
		if score > 0 {
			hits = append(hits, Hit{Fact: f, Score: round(score)})
		}
	}
	return rank(hits, limit)
}

func round(f float64) float64 { return math.Round(f*1000) / 1000 }
