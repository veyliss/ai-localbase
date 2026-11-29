package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"ai-localbase/internal/model"
	"ai-localbase/internal/util"
)

const (
	evalRunMissMessage        = "未命中"
	evalRunRuntimeErrorReason = "评测存在检索运行错误，不能验证可比性。"
)

// ListEvalRuns returns persisted run summaries without exposing the full case
// payload. Keeping run history operations together makes dataset generation
// and evaluation execution easier to evolve independently.
func (s *AppService) ListEvalRuns(knowledgeBaseID, datasetID string) []model.EvalRunSummary {
	if s == nil || s.state == nil {
		return nil
	}

	knowledgeBaseID = strings.TrimSpace(knowledgeBaseID)
	datasetID = strings.TrimSpace(datasetID)
	s.state.Mu.RLock()
	items := make([]model.EvalRunSummary, 0, len(s.state.EvalRuns))
	for _, run := range s.state.EvalRuns {
		if knowledgeBaseID != "" && run.KnowledgeBaseID != knowledgeBaseID {
			continue
		}
		if datasetID != "" && run.DatasetID != datasetID {
			continue
		}
		items = append(items, evalRunSummary(run))
	}
	s.state.Mu.RUnlock()

	sort.Slice(items, func(i, j int) bool {
		return items[i].StartedAt > items[j].StartedAt
	})
	return items
}

// RunEvalDataset executes one stored dataset against the current retrieval
// boundary. It intentionally keeps the public AppService method unchanged.
func (s *AppService) RunEvalDataset(datasetID string, req model.RunEvalDatasetRequest) (model.RunEvalDatasetResponse, error) {
	return s.RunEvalDatasetWithContext(context.Background(), datasetID, req)
}

func (s *AppService) RunEvalDatasetWithContext(ctx context.Context, datasetID string, req model.RunEvalDatasetRequest) (model.RunEvalDatasetResponse, error) {
	if s == nil || s.state == nil {
		return model.RunEvalDatasetResponse{}, fmt.Errorf("app service is nil")
	}
	ctx = normalizeServiceContext(ctx)
	if err := ctx.Err(); err != nil {
		return model.RunEvalDatasetResponse{}, err
	}

	dataset, err := s.GetEvalDataset(datasetID)
	if err != nil {
		return model.RunEvalDatasetResponse{}, err
	}

	topK := req.TopK
	if topK <= 0 {
		topK = 12
	}
	if topK > 50 {
		topK = 50
	}
	searchMode := s.resolvedRetrievalSearchMode(model.ChatCompletionRequest{
		RetrievalMode:   req.SearchMode,
		KnowledgeBaseID: dataset.KnowledgeBaseID,
		DocumentID:      dataset.DocumentID,
	})
	rerankStrategy := normalizeRerankStrategy(req.RerankStrategy)
	if rerankStrategy == "" {
		rerankStrategy = s.rerankStrategy()
	}

	comparisonSnapshot := s.evalRunComparisonSnapshot(dataset, req.IncludeDisabled)
	comparisonFingerprint := comparisonSnapshot.fingerprint
	comparisonUnavailableReason := ""
	if comparisonFingerprint == "" {
		comparisonUnavailableReason = "无法确认评测检索范围，不能验证可比性。"
	}
	queryRewriteUsed := evalRunQueryRewriteUsed(req, s.queryRewriteEnabled())
	queryRewriteMaxVariants := s.queryRewriteMaxVariantsForRequest(model.ChatCompletionRequest{
		QueryRewriteMaxVariants: req.QueryRewriteMaxVariants,
	})
	startedAt := time.Now()
	startedAtLabel := startedAt.UTC().Format(time.RFC3339)
	results := make([]model.EvalRunCaseResult, 0, len(dataset.Items))
	skippedDisabled := 0
	runSearchMode := ""
	hasRuntimeError := false
	for _, item := range dataset.Items {
		if err := ctx.Err(); err != nil {
			return model.RunEvalDatasetResponse{}, err
		}
		if item.Disabled && !req.IncludeDisabled {
			skippedDisabled++
			continue
		}
		if strings.TrimSpace(item.Question) == "" {
			hasRuntimeError = true
			results = append(results, model.EvalRunCaseResult{
				CaseID:         item.ID,
				Question:       item.Question,
				ExpectedAnswer: item.Answer,
				HitRank:        -1,
				Error:          "question is empty",
			})
			continue
		}

		debugReq := model.RetrievalDebugRequest{
			Query:                   item.Question,
			KnowledgeBaseID:         dataset.KnowledgeBaseID,
			DocumentID:              dataset.DocumentID,
			TopK:                    topK,
			SearchMode:              searchMode,
			RerankStrategy:          rerankStrategy,
			EnableQueryRewrite:      &queryRewriteUsed,
			QueryRewriteMaxVariants: queryRewriteMaxVariants,
		}
		if debugReq.KnowledgeBaseID == "" {
			debugReq.KnowledgeBaseID = firstEvalSourceKnowledgeBaseID(item)
		}

		response, err := s.retrievalBoundary().debugWithModels(ctx, debugReq, comparisonSnapshot.chatConfig, comparisonSnapshot.embeddingConfig)
		if runSearchMode == "" && strings.TrimSpace(response.SearchMode) != "" {
			runSearchMode = response.SearchMode
		}
		caseResult := model.EvalRunCaseResult{
			CaseID:                   item.ID,
			Question:                 item.Question,
			ExpectedAnswer:           item.Answer,
			HitRank:                  -1,
			ElapsedMs:                response.ElapsedMs,
			LowConfidence:            response.LowConfidence,
			Confidence:               response.Confidence,
			EvidenceGateInputCount:   response.EvidenceGateInputCount,
			EvidenceGateOutputCount:  response.EvidenceGateOutputCount,
			EvidenceGateDroppedCount: response.EvidenceGateDroppedCount,
			Retrieved:                response.Items,
		}
		evidenceMetrics := evalCaseEvidenceMetrics(item, response.Items)
		caseResult.CitationPrecision = evidenceMetrics.citationPrecision
		caseResult.EvidenceCoverage = evidenceMetrics.coverage
		caseResult.IrrelevantEvidenceRate = evidenceMetrics.irrelevantRate
		caseResult.CitationLocationMissingRate = evidenceMetrics.locationMissingRate
		if err != nil {
			hasRuntimeError = true
			caseResult.Error = err.Error()
			results = append(results, caseResult)
			continue
		}

		hit, rank, matchedBy := evalCaseHit(item, response.Items)
		evidenceSupported, evidenceIssue := evalCaseEvidenceSupport(item, response.Items, hit)
		directEvidence := evalCaseDirectEvidence(item, response.Items)
		caseResult.Hit = hit
		caseResult.HitRank = rank
		caseResult.MatchedBy = matchedBy
		caseResult.EvidenceSupport = evidenceSupported
		caseResult.EvidenceIssue = evidenceIssue
		caseResult.DirectEvidence = directEvidence
		if hit && rank > 0 {
			caseResult.ReciprocalRank = 1 / float64(rank)
		} else {
			caseResult.Error = evalRunMissMessage
		}
		results = append(results, caseResult)
	}

	if len(results) == 0 {
		return model.RunEvalDatasetResponse{}, fmt.Errorf("no enabled eval cases to run")
	}

	if comparisonFingerprint != "" {
		if comparisonFingerprint != s.evalRunComparisonFingerprint(dataset, req.IncludeDisabled) {
			comparisonFingerprint = ""
			comparisonUnavailableReason = "评测前后索引或模型配置发生变化，不能验证可比性。"
		} else if hasRuntimeError {
			comparisonFingerprint = ""
			comparisonUnavailableReason = evalRunRuntimeErrorReason
		}
	}

	response := model.RunEvalDatasetResponse{
		RunID:                       util.NextID("eval-run"),
		DatasetID:                   dataset.ID,
		DatasetName:                 dataset.Name,
		KnowledgeBaseID:             dataset.KnowledgeBaseID,
		DocumentID:                  dataset.DocumentID,
		SearchMode:                  evalRunSearchModeLabel(runSearchMode, searchMode),
		RerankStrategy:              rerankStrategy,
		QueryRewriteUsed:            queryRewriteUsed,
		TopK:                        topK,
		QueryRewriteMaxVariants:     queryRewriteMaxVariants,
		ComparisonFingerprint:       comparisonFingerprint,
		ComparisonUnavailableReason: comparisonUnavailableReason,
		StartedAt:                   startedAtLabel,
		ElapsedMs:                   time.Since(startedAt).Milliseconds(),
		Metrics:                     buildEvalRunMetrics(results, skippedDisabled),
		Cases:                       results,
	}
	if err := s.saveEvalRun(response); err != nil {
		return model.RunEvalDatasetResponse{}, fmt.Errorf("save eval run: %w", err)
	}
	return response, nil
}

type evalRunSnapshot struct {
	fingerprint     string
	chatConfig      model.ChatModelConfig
	embeddingConfig model.EmbeddingModelConfig
}

type evalIndexSnapshot struct {
	KnowledgeBaseID      string
	DocumentID           string
	DocumentName         string
	Version              int
	Checksum             string
	IndexVersion         int
	IndexRunID           string
	IndexFence           string
	EmbeddingFingerprint string
	ChunkCount           int
	IndexedAt            string
}

func (s *AppService) evalRunComparisonFingerprint(dataset model.EvalDataset, includeDisabled bool) string {
	return s.evalRunComparisonSnapshot(dataset, includeDisabled).fingerprint
}

func (s *AppService) evalRunComparisonSnapshot(dataset model.EvalDataset, includeDisabled bool) evalRunSnapshot {
	items := make([]model.EvalGroundTruthCase, 0, len(dataset.Items))
	scopes := make(map[string]bool)
	scopeValid := true
	for _, item := range dataset.Items {
		if item.Disabled && !includeDisabled {
			continue
		}
		item.Disabled = false
		item.ReviewStatus = ""
		item.Notes = ""
		item.Difficulty = ""
		items = append(items, item)
		knowledgeBaseID := dataset.KnowledgeBaseID
		if knowledgeBaseID == "" {
			knowledgeBaseID = firstEvalSourceKnowledgeBaseID(item)
		}
		ids, err := s.resolveRetrievalKnowledgeBaseIDs(model.ChatCompletionRequest{
			KnowledgeBaseID: knowledgeBaseID,
			DocumentID:      dataset.DocumentID,
		})
		if err != nil {
			scopeValid = false
			break
		}
		for _, id := range ids {
			scopes[id] = true
		}
	}
	knowledgeBaseIDs := make([]string, 0, len(scopes))
	for id := range scopes {
		knowledgeBaseIDs = append(knowledgeBaseIDs, id)
	}
	sort.Strings(knowledgeBaseIDs)

	s.state.Mu.RLock()
	chat := s.state.Config.Chat
	embedding := s.state.Config.Embedding
	retrieval := normalizeRetrievalConfig(s.state.Config.Retrieval, s.serverConfig)
	corpus := make([]evalIndexSnapshot, 0)
	for _, knowledgeBaseID := range knowledgeBaseIDs {
		for _, document := range s.state.KnowledgeBases[knowledgeBaseID].Documents {
			if !isRetrievableDocument(document) || (dataset.DocumentID != "" && document.ID != dataset.DocumentID) {
				continue
			}
			corpus = append(corpus, evalIndexSnapshot{
				KnowledgeBaseID:      knowledgeBaseID,
				DocumentID:           document.ID,
				DocumentName:         document.Name,
				Version:              document.Version,
				Checksum:             document.Checksum,
				IndexVersion:         document.IndexVersion,
				IndexRunID:           document.IndexRunID,
				IndexFence:           document.IndexFence,
				EmbeddingFingerprint: document.EmbeddingFingerprint,
				ChunkCount:           document.ChunkCount,
				IndexedAt:            document.IndexedAt,
			})
		}
	}
	s.state.Mu.RUnlock()
	contextMessageLimit := chat.ContextMessageLimit
	if contextMessageLimit <= 0 {
		contextMessageLimit = 12
	}
	snapshot := evalRunSnapshot{
		chatConfig: model.ChatModelConfig{
			Provider: strings.TrimSpace(chat.Provider), BaseURL: strings.TrimSpace(chat.BaseURL),
			Model: strings.TrimSpace(chat.Model), APIKey: strings.TrimSpace(chat.APIKey),
			Temperature: chat.Temperature, ContextMessageLimit: contextMessageLimit,
		},
		embeddingConfig: model.EmbeddingModelConfig{
			Provider: strings.TrimSpace(embedding.Provider), BaseURL: strings.TrimSpace(embedding.BaseURL),
			Model: strings.TrimSpace(embedding.Model), APIKey: strings.TrimSpace(embedding.APIKey),
		},
	}
	if !scopeValid {
		return snapshot
	}
	sort.Slice(corpus, func(i, j int) bool {
		if corpus[i].KnowledgeBaseID != corpus[j].KnowledgeBaseID {
			return corpus[i].KnowledgeBaseID < corpus[j].KnowledgeBaseID
		}
		return corpus[i].DocumentID < corpus[j].DocumentID
	})
	chat.APIKey, chat.APIKeyConfigured, chat.ClearAPIKey = "", false, false
	chat.BaseURL = normalizeEmbeddingBaseURL(chat.BaseURL)
	embedding.APIKey, embedding.APIKeyConfigured, embedding.ClearAPIKey = "", false, false
	embedding.BaseURL = normalizeEmbeddingBaseURL(embedding.BaseURL)
	// Request-level strategy variables may differ while the baseline resources stay fixed.
	retrieval.DefaultSearchMode, retrieval.RerankStrategy = "", ""
	retrieval.EnableQueryRewrite, retrieval.QueryRewriteMaxVariants = false, 0
	qdrantEndpoint, collectionPrefix, distance := "", "", ""
	if s.qdrant != nil {
		qdrantEndpoint = normalizeEmbeddingBaseURL(s.qdrant.baseURL)
		collectionPrefix, distance = s.qdrant.collectionPrefix, s.qdrant.distance
	}
	encoded, err := json.Marshal(struct {
		DatasetID            string
		KnowledgeBaseID      string
		DocumentID           string
		Items                []model.EvalGroundTruthCase
		Scopes               []string
		Corpus               []evalIndexSnapshot
		Chat                 model.ChatConfig
		Embedding            model.EmbeddingConfig
		Retrieval            model.RetrievalConfig
		QdrantEndpoint       string
		CollectionPrefix     string
		Distance             string
		VectorSize           int
		DefaultModelEndpoint string
	}{dataset.ID, dataset.KnowledgeBaseID, dataset.DocumentID, items, knowledgeBaseIDs, corpus, chat, embedding, retrieval,
		qdrantEndpoint, collectionPrefix, distance, s.qdrantVectorSize(), normalizeEmbeddingBaseURL(s.serverConfig.OllamaBaseURL)})
	if err != nil {
		return snapshot
	}
	digest := sha256.Sum256(encoded)
	snapshot.fingerprint = "web-retrieval-v2:" + hex.EncodeToString(digest[:])
	return snapshot
}

func evalRunSummary(run model.RunEvalDatasetResponse) model.EvalRunSummary {
	// A saved run may predate runtime-error validation. Its individual cases
	// distinguish a normal miss from an incomplete run.
	if run.ComparisonFingerprint != "" && slices.ContainsFunc(run.Cases, func(item model.EvalRunCaseResult) bool {
		message := strings.TrimSpace(item.Error)
		return message != "" && message != evalRunMissMessage
	}) {
		run.ComparisonFingerprint = ""
		run.ComparisonUnavailableReason = evalRunRuntimeErrorReason
	}
	return model.EvalRunSummary{
		RunID:                       run.RunID,
		DatasetID:                   run.DatasetID,
		DatasetName:                 run.DatasetName,
		KnowledgeBaseID:             run.KnowledgeBaseID,
		DocumentID:                  run.DocumentID,
		SearchMode:                  run.SearchMode,
		RerankStrategy:              run.RerankStrategy,
		QueryRewriteUsed:            run.QueryRewriteUsed,
		TopK:                        run.TopK,
		QueryRewriteMaxVariants:     run.QueryRewriteMaxVariants,
		ComparisonFingerprint:       run.ComparisonFingerprint,
		ComparisonUnavailableReason: run.ComparisonUnavailableReason,
		StartedAt:                   run.StartedAt,
		ElapsedMs:                   run.ElapsedMs,
		Metrics:                     run.Metrics,
	}
}

func evalRunQueryRewriteUsed(req model.RunEvalDatasetRequest, defaultEnabled bool) bool {
	if req.EnableQueryRewrite != nil {
		return *req.EnableQueryRewrite
	}
	return defaultEnabled
}

func evalRunSearchModeLabel(actualMode, requestedMode string) string {
	actualMode = strings.TrimSpace(actualMode)
	if actualMode != "" {
		return actualMode
	}
	requestedMode = normalizeRetrievalMode(requestedMode)
	if requestedMode == "hybrid" {
		return "hybrid"
	}
	return "dense"
}

func (s *AppService) saveEvalRun(run model.RunEvalDatasetResponse) error {
	if s == nil || s.state == nil {
		return fmt.Errorf("app service is nil")
	}
	if strings.TrimSpace(run.RunID) == "" {
		run.RunID = util.NextID("eval-run")
	}
	if strings.TrimSpace(run.StartedAt) == "" {
		run.StartedAt = time.Now().UTC().Format(time.RFC3339)
	}
	run.Cases = cloneEvalRunCaseResults(run.Cases)

	s.state.Mu.Lock()
	if s.state.EvalRuns == nil {
		s.state.EvalRuns = map[string]model.RunEvalDatasetResponse{}
	}
	s.state.EvalRuns[run.RunID] = run
	pruneEvalRunHistoryLocked(s.state.EvalRuns, run.KnowledgeBaseID, maxEvalRunHistoryPerKB)
	s.state.Mu.Unlock()

	return s.saveState()
}

func pruneEvalRunHistoryLocked(runs map[string]model.RunEvalDatasetResponse, knowledgeBaseID string, limit int) {
	if limit <= 0 || knowledgeBaseID == "" {
		return
	}
	items := make([]model.RunEvalDatasetResponse, 0, len(runs))
	for _, run := range runs {
		if run.KnowledgeBaseID == knowledgeBaseID {
			items = append(items, run)
		}
	}
	if len(items) <= limit {
		return
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].StartedAt > items[j].StartedAt
	})
	for _, run := range items[limit:] {
		delete(runs, run.RunID)
	}
}
