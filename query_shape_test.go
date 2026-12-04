package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nstranquist/docs-puller/searchruntime"
)

func TestClassifyQueryShape(t *testing.T) {
	cases := []struct {
		query string
		want  queryShape
	}{
		// Identifier queries
		{"applyHybridRetrieval", queryShapeIdentifier},
		{"supabase_rls_policy", queryShapeIdentifier},
		{"page.click", queryShapeIdentifier},
		{"fmt.Errorf", queryShapeIdentifier},
		{"std::vector", queryShapeIdentifier},
		{"--rerank-hybrid", queryShapeIdentifier},
		{"sqlite", queryShapeIdentifier},
		{"fts5", queryShapeIdentifier},
		{"postgres/sql-copy.md", queryShapeIdentifier},
		{"where is `applyHybridRetrieval` defined", queryShapeIdentifier},

		// Natural-language queries (vocabulary mismatch / conversational, including brand CamelCase names)
		{"How do I bulk-insert rows in Postgres?", queryShapeNatural},
		{"how do I count tokens with Anthropic", queryShapeNatural},
		{"How does TypeScript narrow a union type?", queryShapeNatural},
		{"How do I speed up small inserts in ClickHouse?", queryShapeNatural},
		{"combine keyword and semantic retrieval for Supabase hybrid search", queryShapeNatural},
		{"automatically generate and update vector embeddings in Supabase Postgres", queryShapeNatural},
		{"what happens when dead rows accumulate in Postgres", queryShapeNatural},

		// Mixed / short conceptual phrases
		{"Postgres COPY", queryShapeMixed},
		{"row level security", queryShapeMixed},
		{"Supabase RLS policy", queryShapeMixed},
		{"SQLite WAL checkpoint", queryShapeMixed},
	}

	for _, tc := range cases {
		if got := classifyQueryShape(tc.query); got != tc.want {
			t.Errorf("classifyQueryShape(%q) = %q, want %q", tc.query, got, tc.want)
		}
	}
}

func TestApplyQueryShapeRouting(t *testing.T) {
	oldCheck := hasIndexedEmbeddingModelFn
	t.Cleanup(func() { hasIndexedEmbeddingModelFn = oldCheck })

	t.Run("natural_prefers_voyage_4_large_when_indexed", func(t *testing.T) {
		hasIndexedEmbeddingModelFn = func(_, model string) bool {
			return model == queryShapeVoyageLargeModel || model == queryShapeLargeEmbeddingModel
		}
		o := searchOpts{
			out:         "/tmp/docs",
			rerankLLM:   true,
			rerankModel: searchruntime.DefaultEmbeddingModel,
		}
		routed, shape := applyQueryShapeRouting("How do I bulk-insert rows in Postgres?", o)
		if shape != queryShapeNatural {
			t.Fatalf("shape=%q want natural", shape)
		}
		if routed.rerankModel != queryShapeVoyageLargeModel {
			t.Fatalf("rerankModel=%q want %q", routed.rerankModel, queryShapeVoyageLargeModel)
		}
	})

	t.Run("natural_upgrades_to_large_when_indexed", func(t *testing.T) {
		hasIndexedEmbeddingModelFn = func(_, model string) bool {
			return model == queryShapeLargeEmbeddingModel
		}
		o := searchOpts{
			out:         "/tmp/docs",
			rerankLLM:   true,
			rerankModel: searchruntime.DefaultEmbeddingModel,
		}
		routed, shape := applyQueryShapeRouting("How do I bulk-insert rows in Postgres?", o)
		if shape != queryShapeNatural {
			t.Fatalf("shape=%q want natural", shape)
		}
		if routed.rerankModel != queryShapeLargeEmbeddingModel {
			t.Fatalf("rerankModel=%q want %q", routed.rerankModel, queryShapeLargeEmbeddingModel)
		}
	})

	t.Run("natural_falls_back_to_small_when_large_absent", func(t *testing.T) {
		hasIndexedEmbeddingModelFn = func(string, string) bool { return false }
		o := searchOpts{
			out:         "/tmp/docs",
			rerankLLM:   true,
			rerankModel: searchruntime.DefaultEmbeddingModel,
		}
		routed, shape := applyQueryShapeRouting("How do I bulk-insert rows in Postgres?", o)
		if shape != queryShapeNatural {
			t.Fatalf("shape=%q want natural", shape)
		}
		if routed.rerankModel != searchruntime.DefaultEmbeddingModel {
			t.Fatalf("rerankModel=%q want %q", routed.rerankModel, searchruntime.DefaultEmbeddingModel)
		}
	})

	t.Run("identifier_keeps_small_even_when_large_indexed", func(t *testing.T) {
		hasIndexedEmbeddingModelFn = func(string, string) bool { return true }
		o := searchOpts{
			out:         "/tmp/docs",
			rerankLLM:   true,
			rerankModel: searchruntime.DefaultEmbeddingModel,
		}
		routed, shape := applyQueryShapeRouting("page.click", o)
		if shape != queryShapeIdentifier {
			t.Fatalf("shape=%q want identifier", shape)
		}
		if routed.rerankModel != searchruntime.DefaultEmbeddingModel {
			t.Fatalf("rerankModel=%q want %q", routed.rerankModel, searchruntime.DefaultEmbeddingModel)
		}
	})

	t.Run("explicit_model_override_never_clobbered", func(t *testing.T) {
		hasIndexedEmbeddingModelFn = func(string, string) bool { return true }
		o := searchOpts{
			out:                 "/tmp/docs",
			rerankLLM:           true,
			rerankModel:         "custom-embed-v1",
			rerankModelExplicit: true,
		}
		routed, shape := applyQueryShapeRouting("How do I bulk-insert rows in Postgres?", o)
		if shape != queryShapeNatural {
			t.Fatalf("shape=%q want natural", shape)
		}
		if routed.rerankModel != "custom-embed-v1" {
			t.Fatalf("explicit rerankModel clobbered: got %q", routed.rerankModel)
		}
	})

	t.Run("disabled_flag_skips_routing", func(t *testing.T) {
		hasIndexedEmbeddingModelFn = func(string, string) bool { return true }
		o := searchOpts{
			out:                      "/tmp/docs",
			rerankLLM:                true,
			rerankModel:              searchruntime.DefaultEmbeddingModel,
			disableQueryShapeRouting: true,
		}
		routed, _ := applyQueryShapeRouting("How do I bulk-insert rows in Postgres?", o)
		if routed.rerankModel != searchruntime.DefaultEmbeddingModel {
			t.Fatalf("expected routing disabled, got %q", routed.rerankModel)
		}
	})

	t.Run("lexical_only_path_untouched", func(t *testing.T) {
		hasIndexedEmbeddingModelFn = func(string, string) bool {
			t.Fatal("lexical-only search must not probe embedding index")
			return false
		}
		o := searchOpts{
			out:         "/tmp/docs",
			rerankModel: searchruntime.DefaultEmbeddingModel,
		}
		routed, shape := applyQueryShapeRouting("How do I bulk-insert rows in Postgres?", o)
		if shape != queryShapeNatural || routed.rerankModel != searchruntime.DefaultEmbeddingModel {
			t.Fatalf("unexpected lexical mutation: shape=%q model=%q", shape, routed.rerankModel)
		}
	})
}

func TestHasIndexedEmbeddingModelDetectsFlatSidecar(t *testing.T) {
	dir := t.TempDir()
	if hasIndexedEmbeddingModel(dir, queryShapeLargeEmbeddingModel) {
		t.Fatalf("expected false on empty dir")
	}
	metaPath, vecPath := flatEmbeddingPaths(dir, queryShapeLargeEmbeddingModel)
	if err := os.MkdirAll(filepath.Dir(metaPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, []byte(`{"model":"text-embedding-3-large"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vecPath, []byte("vecdata"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !hasIndexedEmbeddingModel(dir, queryShapeLargeEmbeddingModel) {
		t.Fatalf("expected true when non-empty flat sidecar exists")
	}
}
