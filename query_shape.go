package main

import (
	"os"
	"strings"
	"unicode"

	"github.com/nstranquist/docs-puller/searchruntime"
)

type queryShape string

const (
	queryShapeIdentifier queryShape = "identifier"
	queryShapeNatural    queryShape = "natural"
	queryShapeMixed      queryShape = "mixed"

	queryShapeLargeEmbeddingModel = "text-embedding-3-large"
	queryShapeVoyageLargeModel    = "voyage-4-large"
	queryShapeVoyageStandardModel = "voyage-4"
	queryShapeVoyageLiteModel     = "voyage-4-lite"
)

var queryShapePreferredNaturalModels = []string{
	queryShapeVoyageLargeModel,
	queryShapeLargeEmbeddingModel,
	queryShapeVoyageStandardModel,
	queryShapeVoyageLiteModel,
}

var queryShapeStopwords = map[string]struct{}{
	"a": {}, "an": {}, "are": {}, "between": {}, "can": {}, "do": {}, "does": {},
	"for": {}, "from": {}, "how": {}, "in": {}, "into": {}, "is": {}, "of": {},
	"on": {}, "should": {}, "the": {}, "to": {}, "use": {}, "using": {},
	"what": {}, "when": {}, "where": {}, "why": {}, "with": {}, "without": {},
}

// hasIndexedEmbeddingModelFn is a test hook that reports whether a given
// embedding model has a built flat sidecar or SQLite rows under outDir.
var hasIndexedEmbeddingModelFn = hasIndexedEmbeddingModel

// classifyQueryShape implements the zero-cost heuristic classifier from
// docs/docs-puller/04-quality-roadmap.md:
//
//   - identifier: CamelCase, underscore, parens, dot-member access, double-colon,
//     CLI flags, slashes, backticks, or a single all-lowercase word.
//   - natural: >= 4 tokens, no identifier markers, and >= 1 stopword.
//   - mixed: everything else.
func classifyQueryShape(q string) queryShape {
	trimmed := strings.TrimSpace(q)
	if trimmed == "" {
		return queryShapeMixed
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return queryShapeMixed
	}
	if hasIdentifierMarkers(trimmed, fields) || (len(fields) == 1 && fields[0] == strings.ToLower(fields[0])) {
		return queryShapeIdentifier
	}
	if len(fields) >= 4 && hasQueryShapeStopword(fields) {
		return queryShapeNatural
	}
	return queryShapeMixed
}

func hasIdentifierMarkers(raw string, fields []string) bool {
	if strings.ContainsAny(raw, "_()`/") || strings.Contains(raw, "::") || strings.Contains(raw, "--") {
		return true
	}
	for _, f := range fields {
		clean := strings.Trim(f, "?,!;:\"'")
		if clean == "" {
			continue
		}
		// Dot-member access such as page.click or fmt.Errorf (ignore trailing punctuation).
		if idx := strings.IndexByte(clean, '.'); idx > 0 && idx < len(clean)-1 {
			return true
		}
		if hasCamelCase(clean) {
			return true
		}
	}
	return false
}

var knownBrandTokens = map[string]struct{}{
	"clickhouse": {}, "cloudflare": {}, "dynamodb": {}, "fastapi": {}, "github": {},
	"gitlab": {}, "graphql": {}, "javascript": {}, "libsql": {}, "macos": {},
	"mongodb": {}, "mysql": {}, "nextjs": {}, "nodejs": {}, "openai": {},
	"opentelemetry": {}, "postgresql": {}, "sqlite": {}, "swiftui": {},
	"tanstack": {}, "typescript": {}, "webgl": {}, "webrtc": {}, "websocket": {},
}

func hasCamelCase(token string) bool {
	if _, isBrand := knownBrandTokens[strings.ToLower(token)]; isBrand {
		return false
	}
	prevLower := false
	for _, r := range token {
		if unicode.IsUpper(r) && prevLower {
			return true
		}
		prevLower = unicode.IsLower(r)
	}
	return false
}

func hasQueryShapeStopword(fields []string) bool {
	for _, f := range fields {
		clean := strings.Trim(strings.ToLower(f), "?,!.:;\"'")
		if _, ok := queryShapeStopwords[clean]; ok {
			return true
		}
	}
	return false
}

// applyQueryShapeRouting selects the optimal embedding model for rerank/hybrid
// queries based on heuristic query shape while preserving pure-lexical paths,
// honoring explicit --rerank-model overrides, and degrading cleanly when
// text-embedding-3-large has not been indexed locally.
func applyQueryShapeRouting(query string, o searchOpts) (searchOpts, queryShape) {
	shape := classifyQueryShape(query)
	o.resolvedQueryShape = shape

	if o.disableQueryShapeRouting || o.rerankModelExplicit || (!o.rerank && !o.rerankLLM) {
		return o, shape
	}

	switch shape {
	case queryShapeIdentifier:
		if o.rerankModel == "" {
			o.rerankModel = searchruntime.DefaultEmbeddingModel
		}
	case queryShapeNatural, queryShapeMixed:
		upgraded := false
		for _, candidate := range queryShapePreferredNaturalModels {
			if hasIndexedEmbeddingModelFn(o.out, candidate) {
				o.rerankModel = candidate
				upgraded = true
				break
			}
		}
		if !upgraded && o.rerankModel == "" {
			o.rerankModel = searchruntime.DefaultEmbeddingModel
		}
	}
	return o, shape
}

func hasIndexedEmbeddingModel(outDir, model string) bool {
	if strings.TrimSpace(outDir) == "" || strings.TrimSpace(model) == "" {
		return false
	}
	metaPath, vecPath := flatEmbeddingPaths(outDir, model)
	if st1, err1 := os.Stat(metaPath); err1 == nil && st1.Size() > 0 {
		if st2, err2 := os.Stat(vecPath); err2 == nil && st2.Size() > 0 {
			return true
		}
	}
	dbPath := embeddingsDBPath(outDir)
	st, err := os.Stat(dbPath)
	if err != nil || st.IsDir() || st.Size() == 0 {
		return false
	}
	db, err := openEmbeddingsDB(outDir, true)
	if err != nil {
		return false
	}
	defer db.Close()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM embeddings WHERE model = ? LIMIT 1`, model).Scan(&count); err != nil {
		return false
	}
	return count > 0
}
