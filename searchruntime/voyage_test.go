package searchruntime

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestVoyageEmbeddingModelPolicies(t *testing.T) {
	pricing := map[string]float64{
		"voyage-4-lite":  0.02,
		"voyage-4":       0.06,
		"voyage-4-large": 0.12,
	}
	for model, want := range pricing {
		if !IsKnownEmbeddingModel(model) {
			t.Fatalf("IsKnownEmbeddingModel(%q) = false, want true", model)
		}
		if !IsVoyageEmbeddingModel(model) {
			t.Fatalf("IsVoyageEmbeddingModel(%q) = false, want true", model)
		}
		if got := EmbeddingUsagePricing(model); got != want {
			t.Fatalf("EmbeddingUsagePricing(%q) = %v, want %v", model, got, want)
		}
		if got := EmbeddingAPIKeyEnvForModel(model); got != DefaultVoyageEmbeddingAPIKeyEnv {
			t.Fatalf("EmbeddingAPIKeyEnvForModel(%q) = %q, want %q", model, got, DefaultVoyageEmbeddingAPIKeyEnv)
		}
		if got := EmbeddingEndpointForModel(model); got != DefaultVoyageEmbeddingEndpoint {
			t.Fatalf("EmbeddingEndpointForModel(%q) = %q, want %q", model, got, DefaultVoyageEmbeddingEndpoint)
		}
		if got := EmbeddingProviderNameForModel(model); got != "voyage" {
			t.Fatalf("EmbeddingProviderNameForModel(%q) = %q, want voyage", model, got)
		}
		if got := EmbeddingInputMaxCharsForModel(model); got != DefaultVoyageEmbeddingInputMaxChars {
			t.Fatalf("EmbeddingInputMaxCharsForModel(%q) = %d, want %d", model, got, DefaultVoyageEmbeddingInputMaxChars)
		}
	}

	if IsVoyageEmbeddingModel("text-embedding-3-small") {
		t.Fatal("OpenAI model should not match IsVoyageEmbeddingModel")
	}
	if got := EmbeddingAPIKeyEnvForModel("text-embedding-3-small"); got != DefaultEmbeddingAPIKeyEnv {
		t.Fatalf("OpenAI API key env = %q, want %q", got, DefaultEmbeddingAPIKeyEnv)
	}
	if got := EmbeddingQueryModelForIndexModel("voyage-4-large"); got != "voyage-4-lite" {
		t.Fatalf("EmbeddingQueryModelForIndexModel(voyage-4-large) = %q, want voyage-4-lite", got)
	}
	if got := EmbeddingQueryModelForIndexModel("voyage-4"); got != "voyage-4-lite" {
		t.Fatalf("EmbeddingQueryModelForIndexModel(voyage-4) = %q, want voyage-4-lite", got)
	}
	if got := EmbeddingQueryModelForIndexModel("voyage-4-lite"); got != "voyage-4-lite" {
		t.Fatalf("EmbeddingQueryModelForIndexModel(voyage-4-lite) = %q, want voyage-4-lite", got)
	}
	if got := EmbeddingQueryModelForIndexModel("text-embedding-3-large"); got != "text-embedding-3-large" {
		t.Fatalf("EmbeddingQueryModelForIndexModel(text-embedding-3-large) = %q, want text-embedding-3-large", got)
	}
}

func TestVoyageEmbeddingRequestAndAsymmetricQueryCall(t *testing.T) {
	req, body, err := PrepareEmbeddingRequest("voyage-4-large", []string{"doc one"}, "document", "vk-test", "docs-puller-test")
	if err != nil {
		t.Fatalf("PrepareEmbeddingRequest: %v", err)
	}
	if got := req.URL.String(); got != DefaultVoyageEmbeddingEndpoint {
		t.Fatalf("URL = %q, want %q", got, DefaultVoyageEmbeddingEndpoint)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer vk-test" {
		t.Fatalf("Authorization = %q, want Bearer vk-test", got)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload["model"] != "voyage-4-large" || payload["input_type"] != "document" || payload["output_dimension"] != float64(DefaultVoyageEmbeddingDim) {
		t.Fatalf("unexpected Voyage document payload: %#v", payload)
	}

	var seenURL, seenModel, seenInputType, recordedProvider, recordedModel string
	var seenDim int
	embedQuery := NewOpenAIEmbeddingQueryCall(OpenAIEmbeddingQueryCallInput{
		UserAgent: "docs-puller-test",
		CallSite:  DefaultHybridRetrievalCallSite,
		Do: func(r *http.Request) (*http.Response, error) {
			seenURL = r.URL.String()
			raw, _ := io.ReadAll(r.Body)
			var reqBody struct {
				Model           string   `json:"model"`
				Input           []string `json:"input"`
				InputType       string   `json:"input_type"`
				OutputDimension int      `json:"output_dimension"`
			}
			if err := json.Unmarshal(raw, &reqBody); err != nil {
				t.Fatalf("decode query body: %v", err)
			}
			seenModel = reqBody.Model
			seenInputType = reqBody.InputType
			seenDim = reqBody.OutputDimension
			respBody := `{"object":"list","data":[{"object":"embedding","embedding":[0.25,0.75],"index":0}],"model":"voyage-4-lite","usage":{"total_tokens":12}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(respBody)),
				Header:     make(http.Header),
			}, nil
		},
		Record: func(providerName, model, callSite string, inputTokens, outputTokens int, cents float64) {
			recordedProvider = providerName
			recordedModel = model
		},
	})

	vecs, err := embedQuery("voyage-4-large", "vk-query", "how do I checkpoint SQLite WAL")
	if err != nil {
		t.Fatalf("embedQuery: %v", err)
	}
	if len(vecs) != 1 || len(vecs[0]) != 2 {
		t.Fatalf("unexpected vectors: %#v", vecs)
	}
	if seenURL != DefaultVoyageEmbeddingEndpoint {
		t.Fatalf("query URL = %q, want %q", seenURL, DefaultVoyageEmbeddingEndpoint)
	}
	if seenModel != "voyage-4-lite" {
		t.Fatalf("asymmetric query model = %q, want voyage-4-lite", seenModel)
	}
	if seenInputType != "query" {
		t.Fatalf("query input_type = %q, want query", seenInputType)
	}
	if seenDim != DefaultVoyageEmbeddingDim {
		t.Fatalf("query output_dimension = %d, want %d", seenDim, DefaultVoyageEmbeddingDim)
	}
	if recordedProvider != "voyage" || recordedModel != "voyage-4-lite" {
		t.Fatalf("usage recorded provider=%q model=%q, want voyage/voyage-4-lite", recordedProvider, recordedModel)
	}
}

func TestVoyageBatchLimitsAndDetailErrorParsing(t *testing.T) {
	items := make([]int, DefaultVoyageEmbeddingBatchMaxInputs+5)
	for i := range items {
		items[i] = 30
	}
	var sizes []int
	for batch := range ChunkEmbeddingBatchItemsForModel("voyage-4-large", items, func(n int) int { return n }) {
		sizes = append(sizes, len(batch))
	}
	if len(sizes) != 2 || sizes[0] != DefaultVoyageEmbeddingBatchMaxInputs || sizes[1] != 5 {
		t.Fatalf("voyage batch sizes = %v, want [%d 5]", sizes, DefaultVoyageEmbeddingBatchMaxInputs)
	}

	parsed, err := ParseOpenAIEmbeddingResponse([]byte(`{"detail":"The max allowed tokens per submitted batch is 120000."}`))
	if err != nil {
		t.Fatalf("ParseOpenAIEmbeddingResponse: %v", err)
	}
	if parsed.ProviderError == "" {
		t.Fatalf("expected ProviderError from Voyage detail field")
	}
	if !IsEmbeddingBatchTokenLimitError(errors.New(parsed.ProviderError)) {
		t.Fatalf("expected Voyage batch token limit error to trigger split: %q", parsed.ProviderError)
	}
}
