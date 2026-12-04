# remember

A knowledge base the model fills and queries, stored in SQLite. No authentication, meant to run locally for one person.

- `remember`: stores a fact (text plus optional tags).
- `recall`: finds the facts closest to a question, best first, with a score. `min_score` drops weak hits.
- `forget`: deletes a fact by id.

## Two ways to search

| | Configured | How `recall` ranks | Finds `vehicle` for "my car is red" |
| --- | --- | --- | --- |
| semantic | `REMEMBER_EMBED_URL` set | cosine similarity of embedding vectors | yes |
| lexical | nothing set | BM25 over stemmed words, prefixes and typos (trigrams) | no |

The embedding endpoint is anything OpenAI compatible (`POST {url}/embeddings`): OpenAI, Ollama, LM Studio, vLLM, LiteLLM.
Each fact's vector is stored next to it in SQLite (a `float32` BLOB) together with the model that made it.
Vectors of different models are not comparable, so at start every fact with a missing or foreign vector is embedded
again. That makes two things automatic: turning embeddings on for an existing database, and changing the model.
An unreachable endpoint stops the start, and `remember` fails instead of storing a fact it cannot find later.

## Configuration

| Variable | Meaning |
| --- | --- |
| `REMEMBER_DB` | SQLite file, default `./remember.db` |
| `REMEMBER_EMBED_URL` | base URL, e.g. `http://localhost:11434/v1` for Ollama. Empty: lexical search |
| `REMEMBER_EMBED_MODEL` | embedding model, required with the URL, e.g. `nomic-embed-text` |
| `REMEMBER_EMBED_KEY` | API key, if the endpoint needs one |

Note the text of a fact leaves the machine when the endpoint is a hosted one. Use a local Ollama for private notes.

### Try it with Ollama

Ollama serves the OpenAI API under `http://localhost:11434/v1`. Pull an embedding model first; chat models also answer
`/embeddings`, but slowly and with poor results.

```sh
ollama pull nomic-embed-text    # about 270 MB

REMEMBER_DB=$HOME/remember.db \
REMEMBER_EMBED_URL=http://localhost:11434/v1 REMEMBER_EMBED_MODEL=nomic-embed-text \
gomcp serve ./examples/remember
```

Without the two `REMEMBER_EMBED_*` variables the server uses lexical search and needs no setup: `gomcp serve ./examples/remember`.
A model that is not pulled stops the start with the endpoint's error.

Client config for stdio (build once, `gomcp stdio` compiles on every start; the first build of the SQLite driver takes a while):

```sh
gomcp build ./examples/remember ./bin/remember
```

```json
{
  "mcpServers": {
    "remember": {
      "command": "/absolute/path/to/bin/remember",
      "args": ["--stdio"],
      "env": { "REMEMBER_DB": "/Users/steven/remember.db", "REMEMBER_EMBED_URL": "http://localhost:11434/v1", "REMEMBER_EMBED_MODEL": "nomic-embed-text" }
    }
  }
}
```

Every `recall` reads all rows and compares against every vector: fine for thousands of facts. Beyond tens of thousands, use
an index (sqlite-vec, an ANN library).
