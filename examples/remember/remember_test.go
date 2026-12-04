package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StevenCyb/GoMCP/pkg/mcp"
)

// tctx is the smallest mcp.Context the tools need: a plain context.
type tctx struct {
	mcp.Context
	c context.Context
}

func (t tctx) Deadline() (time.Time, bool) { return t.c.Deadline() }
func (t tctx) Done() <-chan struct{}       { return t.c.Done() }
func (t tctx) Err() error                  { return t.c.Err() }
func (t tctx) Value(k any) any             { return t.c.Value(k) }

func ctx() mcp.Context { return tctx{c: context.Background()} }

// concepts is a toy "model": words of one group share a dimension, like synonyms
// land close together in a real embedding.
var concepts = [][]string{
	{"car", "vehicle", "automobile", "drive"},
	{"dog", "puppy", "canine"},
	{"password", "credential", "secret"},
	{"deploy", "release", "ship"},
}

func fakeVector(text string) []float32 {
	v := make([]float32, len(concepts)+1)
	v[len(concepts)] = 0.01 // never the zero vector
	for _, w := range strings.Fields(strings.ToLower(text)) {
		for i, group := range concepts {
			for _, g := range group {
				if w == g {
					v[i]++
				}
			}
		}
	}
	return v
}

// useFake points the package at a temp database and, if model is not empty, a fake endpoint.
func useFake(t *testing.T, model string) (calls *int, url string) {
	t.Helper()
	calls = new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		var req struct{ Input string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"embedding": fakeVector(req.Input)}}})
	}))
	t.Cleanup(srv.Close)
	var err error
	if db, err = open(filepath.Join(t.TempDir(), "kb.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	emb = nil
	if model != "" {
		emb = &embedder{url: srv.URL, model: model, client: srv.Client()}
	}
	return calls, srv.URL
}

func TestLexical(t *testing.T) {
	kb := []Fact{
		{ID: 1, Text: "Deployment to production runs through the GitLab pipeline", Tags: []string{"ci"}},
		{ID: 2, Text: "The database password rotates every 90 days"},
		{ID: 3, Text: "Kubernetes pods restart when the liveness probe fails"},
		{ID: 4, Text: "Lunch is at noon"},
	}
	cases := map[string]struct {
		query string
		want  int // id of the best hit, 0 = no hit
	}{
		"exact":       {"database password", 2},
		"word form":   {"how do we deploy", 1},
		"plural":      {"pod restarts", 3},
		"typo":        {"kubernets liveness", 3},
		"tag":         {"ci", 1},
		"unrelated":   {"quantum physics", 0},
		"empty query": {"  ", 0},
	}
	for name, c := range cases {
		hits := lexical(kb, c.query, 5)
		switch {
		case c.want == 0 && len(hits) != 0:
			t.Errorf("%s: want no hit, got %v", name, hits)
		case c.want != 0 && (len(hits) == 0 || hits[0].ID != c.want):
			t.Errorf("%s: want %d first, got %v", name, c.want, hits)
		}
	}
	if got := lexical(kb, "the", 1); len(got) > 1 {
		t.Errorf("limit ignored: %v", got)
	}
}

func TestSemanticRecall(t *testing.T) {
	useFake(t, "toy-1")
	for _, text := range []string{"My car is red", "The puppy sleeps all day", "Release on Friday"} {
		if _, err := Remember(ctx(), RememberIn{Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	// none of the query words occur in the facts: only the "meaning" matches
	for query, want := range map[string]string{"vehicle": "My car is red", "canine": "The puppy sleeps all day", "ship it": "Release on Friday"} {
		h, err := Recall(ctx(), RecallIn{Query: query, MinScore: 0.5})
		if err != nil || len(h.Hits) != 1 || h.Hits[0].Text != want {
			t.Errorf("%q: got %v, %v, want %q", query, h, err, want)
		}
	}
	if h, _ := Recall(ctx(), RecallIn{Query: "quantum", MinScore: 0.5}); len(h.Hits) != 0 {
		t.Errorf("unrelated query must not match: %v", h)
	}
}

func TestLexicalFallbackAndBackfill(t *testing.T) {
	calls, url := useFake(t, "")
	if _, err := Remember(ctx(), RememberIn{Text: "My car is red"}); err != nil {
		t.Fatal(err)
	}
	if h, _ := Recall(ctx(), RecallIn{Query: "vehicle"}); len(h.Hits) != 0 || *calls != 0 {
		t.Fatalf("without embedder only words match and nothing is called: %v, %d calls", h, *calls)
	}

	// turn embeddings on: the existing fact gets its vector at start
	emb = &embedder{url: url, model: "toy-1", client: http.DefaultClient}
	if err := backfill(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h, _ := Recall(ctx(), RecallIn{Query: "vehicle", MinScore: 0.5}); len(h.Hits) != 1 {
		t.Errorf("backfilled fact not found: %v", h)
	}

	// a new model invalidates old vectors: they are embedded again, not compared
	before := *calls
	emb.model = "toy-2"
	if err := backfill(context.Background()); err != nil || *calls != before+1 {
		t.Fatalf("model change must re-embed once: %v, %d calls", err, *calls-before)
	}
	if err := backfill(context.Background()); err != nil || *calls != before+1 {
		t.Fatalf("nothing left to embed: %v, %d calls", err, *calls-before)
	}
}

func TestForgetAndIDs(t *testing.T) {
	useFake(t, "")
	a, err := Remember(ctx(), RememberIn{Text: " the sky is blue ", Tags: []string{"nature"}})
	if err != nil || a.ID != 1 || a.Text != "the sky is blue" {
		t.Fatalf("remember: %v, %v", a, err)
	}
	if _, err := Forget(ctx(), ForgetIn{ID: a.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := Forget(ctx(), ForgetIn{ID: a.ID}); err == nil {
		t.Error("forgetting twice must fail")
	}
	if b, _ := Remember(ctx(), RememberIn{Text: "grass is green"}); b.ID == a.ID {
		t.Errorf("id reused: %d", b.ID)
	}
}

func TestRememberFailsWhenEndpointIsDown(t *testing.T) {
	useFake(t, "toy-1")
	emb.url = "http://127.0.0.1:1"
	if _, err := Remember(ctx(), RememberIn{Text: "x"}); err == nil {
		t.Error("a fact without vector must not be stored silently")
	}
	rows, _ := all(context.Background())
	if len(rows) != 0 {
		t.Errorf("stored anyway: %v", rows)
	}
}

func TestNewEmbedder(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if e, err := newEmbedder(env(nil)); e != nil || err != nil {
		t.Errorf("no URL means lexical: %v, %v", e, err)
	}
	if _, err := newEmbedder(env(map[string]string{"REMEMBER_EMBED_URL": "http://x"})); err == nil {
		t.Error("URL without model must fail")
	}
	if e, err := newEmbedder(env(map[string]string{"REMEMBER_EMBED_URL": "http://x", "REMEMBER_EMBED_MODEL": "m"})); e == nil || err != nil {
		t.Errorf("got %v, %v", e, err)
	}
}

func TestVectorHelpers(t *testing.T) {
	v := []float32{1, -2.5, 0}
	if got := decode(encode(v)); len(got) != 3 || got[0] != 1 || got[1] != -2.5 || got[2] != 0 {
		t.Errorf("round trip: %v", got)
	}
	if c := cosine([]float32{1, 0}, []float32{2, 0}); c < 0.999 {
		t.Errorf("same direction: %v", c)
	}
	if cosine([]float32{1, 0}, []float32{0, 1}) != 0 || cosine([]float32{1}, []float32{1, 2}) != 0 || cosine([]float32{0}, []float32{0}) != 0 {
		t.Error("orthogonal, different size and zero vectors must be 0")
	}
}
