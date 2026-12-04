// Example: a knowledge base the model fills and queries, stored in SQLite. With an
// embedding endpoint configured, recall finds facts by meaning ("vehicle" finds a fact
// about a car); without one it ranks by words (BM25, stems, typos). No authentication:
// run it for yourself, locally.
//
// Configuration, all from the environment:
//
//	REMEMBER_DB           SQLite file, default ./remember.db
//	REMEMBER_EMBED_URL    OpenAI compatible base URL, e.g. http://localhost:11434/v1 (Ollama); empty = lexical search
//	REMEMBER_EMBED_MODEL  embedding model, required with the URL, e.g. nomic-embed-text
//	REMEMBER_EMBED_KEY    API key for the endpoint, if it needs one

// @MCP.Server("remember", version="1.0.0")
// @MCP.Instructions("A memory. Use remember to store a fact, recall to find facts by topic or question, forget to delete one.")
package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/StevenCyb/GoMCP/pkg/mcp"
	_ "modernc.org/sqlite" // pure Go driver, no cgo
)

type Fact struct {
	ID      int       `json:"id"`
	Text    string    `json:"text"`
	Tags    []string  `json:"tags,omitempty"`
	Created time.Time `json:"created"`
}

var (
	db  *sql.DB
	emb *embedder // nil: lexical search
)

// row is a fact as stored: with the model that made its vector (empty: no vector yet).
type row struct {
	Fact
	model string
	vec   []float32
}

// open creates the database and its table. AUTOINCREMENT: an id is never reused.
func open(path string) (*sql.DB, error) {
	d, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	d.SetMaxOpenConns(1) // one writer, no "database is locked"
	_, err = d.Exec(`CREATE TABLE IF NOT EXISTS facts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		text TEXT NOT NULL,
		tags TEXT NOT NULL DEFAULT '[]',
		created TEXT NOT NULL,
		model TEXT NOT NULL DEFAULT '',
		vec BLOB)`)
	if err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}

func insert(ctx context.Context, f Fact, model string, vec []float32) (Fact, error) {
	tags, _ := json.Marshal(f.Tags)
	res, err := db.ExecContext(ctx, `INSERT INTO facts (text, tags, created, model, vec) VALUES (?, ?, ?, ?, ?)`,
		f.Text, string(tags), f.Created.Format(time.RFC3339), model, encode(vec))
	if err != nil {
		return Fact{}, err
	}
	id, err := res.LastInsertId()
	f.ID = int(id)
	return f, err
}

func all(ctx context.Context) ([]row, error) {
	rs, err := db.QueryContext(ctx, `SELECT id, text, tags, created, model, vec FROM facts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rs.Close() }()
	var out []row
	for rs.Next() {
		var r row
		var tags, created string
		var vec []byte
		if err := rs.Scan(&r.ID, &r.Text, &tags, &created, &r.model, &vec); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(tags), &r.Tags)
		r.Created, _ = time.Parse(time.RFC3339, created)
		r.vec = decode(vec)
		out = append(out, r)
	}
	return out, rs.Err()
}

// backfill embeds every fact whose vector is missing or comes from another model, so
// switching the model (or turning embeddings on later) needs no manual step.
func backfill(ctx context.Context) error {
	rows, err := all(ctx)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.model == emb.model && len(r.vec) > 0 {
			continue
		}
		vec, err := emb.embed(ctx, r.Text)
		if err != nil {
			return fmt.Errorf("embedding fact %d: %w", r.ID, err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE facts SET model = ?, vec = ? WHERE id = ?`, emb.model, encode(vec), r.ID); err != nil {
			return err
		}
	}
	return nil
}

// Example: a bad configuration or an unreachable embedding endpoint stops the start,
// rather than silently searching a different way than the operator asked for.
//
// @MCP.Setup
func Setup() (err error) {
	if emb, err = newEmbedder(os.Getenv); err != nil {
		return err
	}
	path := os.Getenv("REMEMBER_DB")
	if path == "" {
		path = "remember.db"
	}
	if db, err = open(path); err != nil {
		return err
	}
	if emb != nil {
		return backfill(context.Background())
	}
	return nil
}

// @MCP.Teardown
func Teardown() {
	if db != nil {
		_ = db.Close()
	}
}

type RememberIn struct {
	Text string   `json:"text" desc:"The fact, one self-contained statement" min:"1" max:"2000"`
	Tags []string `json:"tags,omitempty" desc:"Optional topics, they are searchable too" max:"10"`
}

type ForgetIn struct {
	ID int `json:"id" desc:"Id of the fact, as returned by remember or recall"`
}

type RecallIn struct {
	Query    string  `json:"query" desc:"What you look for, in your own words" min:"1" max:"500"`
	Limit    int     `json:"limit,omitempty" desc:"Most results, default 5" min:"0" max:"50"`
	MinScore float64 `json:"min_score,omitempty" desc:"Drop weaker hits. Cosine similarity (0 to 1) with embeddings, BM25 without. Around 0.5 is a loose match for most embedding models" min:"0"`
}

type Hits struct {
	Hits []Hit `json:"hits"`
}

// @MCP.Tool("remember", description="Stores a fact in the knowledge base")
func Remember(ctx mcp.Context, in RememberIn) (Fact, error) {
	f := Fact{Text: strings.TrimSpace(in.Text), Tags: in.Tags, Created: time.Now().UTC().Truncate(time.Second)}
	var model string
	var vec []float32
	if emb != nil {
		var err error
		// tags are part of what the fact is about, so they go into the vector too
		if vec, err = emb.embed(ctx, strings.TrimSpace(f.Text+" "+strings.Join(f.Tags, " "))); err != nil {
			return Fact{}, mcp.ToolError("cannot embed: " + err.Error())
		}
		model = emb.model
	}
	f, err := insert(ctx, f, model, vec)
	if err != nil {
		return Fact{}, mcp.ToolError("cannot save: " + err.Error())
	}
	return f, nil
}

// @MCP.Tool("forget", description="Deletes a fact by id")
func Forget(ctx mcp.Context, in ForgetIn) (Fact, error) {
	rows, err := all(ctx)
	if err != nil {
		return Fact{}, mcp.ToolError("cannot read: " + err.Error())
	}
	for _, r := range rows {
		if r.ID == in.ID {
			if _, err := db.ExecContext(ctx, `DELETE FROM facts WHERE id = ?`, in.ID); err != nil {
				return Fact{}, mcp.ToolError("cannot delete: " + err.Error())
			}
			return r.Fact, nil
		}
	}
	return Fact{}, mcp.ToolError("no such fact")
}

// @MCP.Tool("recall", description="Finds the facts closest to a question or topic, best first")
// @MCP.Hint(readOnly)
func Recall(ctx mcp.Context, in RecallIn) (Hits, error) {
	rows, err := all(ctx)
	if err != nil {
		return Hits{}, mcp.ToolError("cannot read: " + err.Error())
	}
	limit := in.Limit
	if limit == 0 {
		limit = 5
	}
	hits, err := find(ctx, rows, in.Query, limit)
	if err != nil {
		return Hits{}, mcp.ToolError("cannot embed: " + err.Error())
	}
	kept := []Hit{}
	for _, h := range hits {
		if h.Score >= in.MinScore {
			kept = append(kept, h)
		}
	}
	return Hits{Hits: kept}, nil
}

// find ranks by cosine similarity when an embedder is configured, else by words.
// ponytail: compares against every stored vector, move to sqlite-vec or an ANN index
// when the memory grows past tens of thousands of facts.
func find(ctx context.Context, rows []row, query string, limit int) ([]Hit, error) {
	if emb == nil {
		facts := make([]Fact, len(rows))
		for i, r := range rows {
			facts[i] = r.Fact
		}
		return lexical(facts, query, limit), nil
	}
	q, err := emb.embed(ctx, query)
	if err != nil {
		return nil, err
	}
	var hits []Hit
	for _, r := range rows {
		if r.model == emb.model && len(r.vec) == len(q) {
			hits = append(hits, Hit{Fact: r.Fact, Score: round(cosine(q, r.vec))})
		}
	}
	return rank(hits, limit), nil
}
