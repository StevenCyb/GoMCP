package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

// An embedder talks to any OpenAI compatible POST {url}/embeddings: OpenAI, Ollama
// (http://localhost:11434/v1), LM Studio, vLLM, LiteLLM. The text becomes a vector;
// texts about the same thing end up close together, whatever their words.
type embedder struct {
	url, model, key string
	client          *http.Client
}

// embed returns the vector for text.
func (e *embedder) embed(ctx context.Context, text string) ([]float32, error) {
	body, _ := json.Marshal(map[string]any{"model": e.model, "input": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(e.url, "/")+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.key != "" {
		req.Header.Set("Authorization", "Bearer "+e.key)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("embedding endpoint answered %s", resp.Status)
	}
	var out struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &out); err != nil || len(out.Data) != 1 || len(out.Data[0].Embedding) == 0 {
		return nil, errors.New("embedding endpoint sent no vector")
	}
	return out.Data[0].Embedding, nil
}

// newEmbedder reads REMEMBER_EMBED_URL, REMEMBER_EMBED_MODEL and REMEMBER_EMBED_KEY
// (optional). Without a URL it returns nil and the memory falls back to lexical search.
func newEmbedder(getenv func(string) string) (*embedder, error) {
	url := getenv("REMEMBER_EMBED_URL")
	if url == "" {
		return nil, nil
	}
	model := getenv("REMEMBER_EMBED_MODEL")
	if model == "" {
		return nil, errors.New("REMEMBER_EMBED_URL is set, so REMEMBER_EMBED_MODEL must be set too")
	}
	return &embedder{url: url, model: model, key: getenv("REMEMBER_EMBED_KEY"), client: &http.Client{Timeout: 30 * time.Second}}, nil
}

// cosine similarity in [-1,1]; 0 for vectors of different size or length zero.
func cosine(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// encode and decode store a vector as little endian float32 in a BLOB.
func encode(v []float32) []byte {
	out := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(out[4*i:], math.Float32bits(f))
	}
	return out
}

func decode(b []byte) []float32 {
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return out
}
