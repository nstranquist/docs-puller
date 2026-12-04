package main

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nstranquist/docs-puller/searchruntime"
)

func TestVoyageEmbedAndAsymmetricHybridRetrieval(t *testing.T) {
	outDir := t.TempDir()
	srcDir := filepath.Join(outDir, "sqlite")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"wal.md":    "# Write-Ahead Logging\n\nWAL mode enables concurrent readers and writers in SQLite.",
		"vacuum.md": "# VACUUM\n\nRebuilds the database file and reclaims free pages.",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(srcDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var docCalls int
	var seenDocURL, seenDocModel, seenDocInputType string
	var seenDocDim int
	docHTTP := func(req *http.Request) (*http.Response, error) {
		docCalls++
		seenDocURL = req.URL.String()
		raw, _ := io.ReadAll(req.Body)
		var payload struct {
			Model           string   `json:"model"`
			Input           []string `json:"input"`
			InputType       string   `json:"input_type"`
			OutputDimension int      `json:"output_dimension"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("unmarshal doc request: %v", err)
		}
		seenDocModel = payload.Model
		seenDocInputType = payload.InputType
		seenDocDim = payload.OutputDimension

		data := make([]map[string]any, len(payload.Input))
		for i, text := range payload.Input {
			vec := make([]float32, 4)
			if strings.Contains(text, "Write-Ahead Logging") {
				vec = []float32{1, 0, 0, 0}
			} else {
				vec = []float32{0, 1, 0, 0}
			}
			data[i] = map[string]any{"index": i, "embedding": vec}
		}
		respBytes, _ := json.Marshal(map[string]any{
			"object": "list",
			"model":  payload.Model,
			"data":   data,
			"usage":  map[string]int{"total_tokens": 64},
		})
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(string(respBytes))),
			Header:     make(http.Header),
		}, nil
	}

	if err := runEmbed(embedOpts{
		out:     outDir,
		model:   "voyage-4-large",
		maxCost: 1.0,
		apiKey:  "vk-test-key",
		httpDo:  docHTTP,
	}); err != nil {
		t.Fatalf("runEmbed(voyage-4-large): %v", err)
	}
	if docCalls != 1 {
		t.Fatalf("docCalls = %d, want 1", docCalls)
	}
	if seenDocURL != searchruntime.DefaultVoyageEmbeddingEndpoint {
		t.Fatalf("doc URL = %q, want %q", seenDocURL, searchruntime.DefaultVoyageEmbeddingEndpoint)
	}
	if seenDocModel != "voyage-4-large" || seenDocInputType != "document" || seenDocDim != searchruntime.DefaultVoyageEmbeddingDim {
		t.Fatalf("unexpected doc request model=%q input_type=%q dim=%d", seenDocModel, seenDocInputType, seenDocDim)
	}
	if !hasIndexedEmbeddingModel(outDir, "voyage-4-large") {
		t.Fatal("expected voyage-4-large flat sidecar to be detected after runEmbed")
	}

	// Verify asymmetric query call (voyage-4-lite with input_type=query) against voyage-4-large sidecar.
	var seenQueryModel, seenQueryInputType string
	queryHTTP := func(req *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(req.Body)
		var payload struct {
			Model           string   `json:"model"`
			Input           []string `json:"input"`
			InputType       string   `json:"input_type"`
			OutputDimension int      `json:"output_dimension"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("unmarshal query request: %v", err)
		}
		seenQueryModel = payload.Model
		seenQueryInputType = payload.InputType
		respBytes := `{"object":"list","model":"voyage-4-lite","data":[{"index":0,"embedding":[1,0,0,0]}],"usage":{"total_tokens":8}}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(respBytes)),
			Header:     make(http.Header),
		}, nil
	}

	hits, err := searchruntime.RunHybridRetrieval(searchruntime.HybridRetrievalRunInput[*sql.DB]{
		Query:                  "concurrent readers and writers in SQLite",
		BM25Hits:               nil,
		OutDir:                 outDir,
		Model:                  "voyage-4-large",
		DefaultModel:           searchruntime.DefaultEmbeddingModel,
		APIKey:                 "vk-test-key",
		APIKeyEnv:              searchruntime.DefaultVoyageEmbeddingAPIKeyEnv,
		K:                      2,
		DefaultK:               2,
		DepthPenaltyPerSegment: searchruntime.DefaultHybridDepthPenaltyPerSegment,
		EmbedQuery: searchruntime.NewOpenAIEmbeddingQueryCall(searchruntime.OpenAIEmbeddingQueryCallInput{
			UserAgent: userAgent,
			Do:        queryHTTP,
			CallSite:  searchruntime.DefaultHybridRetrievalCallSite,
		}),
		FlatTopK: searchruntime.NewHybridFlatTopKCall(func(outDir, model string, queryVec []float32, k int, depthPenalty float32) ([]embeddingScoredPath, bool, error) {
			return topFlatEmbeddingPathsForSource(outDir, model, queryVec, k, depthPenalty, "")
		}),
		OpenIndex:   searchruntime.NewReadOnlyEmbeddingIndexOpenCall(openEmbeddingsDB),
		ScoreVector: searchruntime.CosineSimilarity,
		Title:       searchruntime.NewHybridTitleLoader(outDir, extractTitle),
	})
	if err != nil {
		t.Fatalf("RunHybridRetrieval: %v", err)
	}
	if seenQueryModel != "voyage-4-lite" || seenQueryInputType != "query" {
		t.Fatalf("unexpected query call model=%q input_type=%q, want voyage-4-lite/query", seenQueryModel, seenQueryInputType)
	}
	if len(hits) == 0 || hits[0].Path != "sqlite/wal.md" {
		t.Fatalf("expected sqlite/wal.md as top hybrid hit, got %#v", hits)
	}
}

func TestRerankCandidatesForModelIsolatesModels(t *testing.T) {
	outDir := t.TempDir()
	db, err := openEmbeddingsDB(outDir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	docs := []docToEmbed{
		{path: "a/first.md", mtimeNs: 1},
		{path: "a/second.md", mtimeNs: 1},
	}
	// Store opposite rankings under OpenAI vs Voyage with different vector dims.
	if err := storeEmbeddings(db, docs, [][]float32{{1, 0, 0}, {0, 1, 0}}, "text-embedding-3-small"); err != nil {
		t.Fatal(err)
	}
	if err := storeEmbeddings(db, docs, [][]float32{{0, 1}, {1, 0}}, "voyage-4-large"); err != nil {
		t.Fatal(err)
	}

	hits := []searchHit{
		{Path: "a/first.md", Title: "First"},
		{Path: "a/second.md", Title: "Second"},
	}
	got, err := rerankCandidatesForModel(db, hits, []float32{1, 0}, "voyage-4-large")
	if err != nil {
		t.Fatalf("rerankCandidatesForModel: %v", err)
	}
	if len(got) != 2 || got[0].Path != "a/first.md" {
		// Note: RRF weights BM25 0.7 and cosine 0.3, so with 2 hits verify cosine scores did not zero out.
		t.Fatalf("unexpected hits: %#v", got)
	}
	// With 5 hits where target is at rank 5 in BM25 and rank 1 in Voyage cosine, verify model isolation lifts it.
	manyDocs := []docToEmbed{
		{path: "a/d1.md", mtimeNs: 1},
		{path: "a/d2.md", mtimeNs: 1},
		{path: "a/d3.md", mtimeNs: 1},
		{path: "a/d4.md", mtimeNs: 1},
		{path: "a/d5.md", mtimeNs: 1},
	}
	if err := storeEmbeddings(db, manyDocs, [][]float32{{1, 0, 0}, {1, 0, 0}, {1, 0, 0}, {1, 0, 0}, {0, 0, 1}}, "text-embedding-3-small"); err != nil {
		t.Fatal(err)
	}
	if err := storeEmbeddings(db, manyDocs, [][]float32{{0, 1}, {0, 1}, {0, 1}, {0, 1}, {1, 0}}, "voyage-4-large"); err != nil {
		t.Fatal(err)
	}
	manyHits := []searchHit{
		{Path: "a/d1.md"},
		{Path: "a/d2.md"},
		{Path: "a/d3.md"},
		{Path: "a/d4.md"},
		{Path: "a/d5.md"},
	}
	reranked, err := rerankCandidatesForModel(db, manyHits, []float32{1, 0}, "voyage-4-large")
	if err != nil {
		t.Fatalf("rerankCandidatesForModel(many): %v", err)
	}
	// Rank 5 in BM25 + Rank 1 in cosine has higher RRF than Rank 4 in BM25 + Rank 5 in cosine.
	idx4, idx5 := -1, -1
	for i, h := range reranked {
		if h.Path == "a/d4.md" {
			idx4 = i
		}
		if h.Path == "a/d5.md" {
			idx5 = i
		}
	}
	if idx5 < 0 || idx4 < 0 || idx5 > idx4 {
		t.Fatalf("expected voyage-4-large cosine to lift d5 above d4, got order=%#v", reranked)
	}
}

func TestLocalLoopbackLlamaServerEmbedAndHybridRetrieval(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("VOYAGE_API_KEY", "")

	outDir := t.TempDir()
	srcDir := filepath.Join(outDir, "postgres")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "copy.md"), []byte("# COPY\n\nBulk-load rows quickly into Postgres tables."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "vacuum.md"), []byte("# VACUUM\n\nReclaims dead tuples in Postgres."), 0o600); err != nil {
		t.Fatal(err)
	}

	var sawAuthHeader bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			sawAuthHeader = true
		}
		var reqBody struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data := make([]map[string]any, len(reqBody.Input))
		for i, txt := range reqBody.Input {
			vec := []float32{0, 1, 0, 0}
			if strings.Contains(strings.ToLower(txt), "bulk") || strings.Contains(strings.ToLower(txt), "copy") {
				vec = []float32{1, 0, 0, 0}
			}
			data[i] = map[string]any{"index": i, "embedding": vec}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"model":  reqBody.Model,
			"data":   data,
			"usage":  map[string]int{"prompt_tokens": 20, "total_tokens": 20},
		})
	}))
	defer srv.Close()

	endpoint := srv.URL + "/v1/embeddings"
	if err := runEmbed(embedOpts{
		out:      outDir,
		model:    "bge-m3",
		endpoint: endpoint,
		maxCost:  0,
	}); err != nil {
		t.Fatalf("runEmbed(bge-m3 local): %v", err)
	}
	if sawAuthHeader {
		t.Fatal("expected keyless loopback embedding calls to omit Authorization header")
	}

	hits, err := applyHybridRetrieval("bulk load rows in postgres", nil, searchOpts{
		out:           outDir,
		rerankModel:   "bge-m3",
		embedEndpoint: endpoint,
		rerankK:       2,
		rerankHyde:    false,
	})
	if err != nil {
		t.Fatalf("applyHybridRetrieval(bge-m3 local): %v", err)
	}
	if len(hits) == 0 || hits[0].Path != "postgres/copy.md" {
		t.Fatalf("expected postgres/copy.md as top local hybrid hit, got %#v", hits)
	}

	reranked, err := applyRerank("bulk load rows in postgres", []searchHit{
		{Path: "postgres/vacuum.md"},
		{Path: "postgres/copy.md"},
	}, searchOpts{
		out:           outDir,
		rerankModel:   "bge-m3",
		embedEndpoint: endpoint,
	})
	if err != nil {
		t.Fatalf("applyRerank(bge-m3 local): %v", err)
	}
	if len(reranked) != 2 {
		t.Fatalf("expected 2 reranked hits, got %d", len(reranked))
	}
}
