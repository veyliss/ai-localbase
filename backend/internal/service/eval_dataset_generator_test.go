package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"ai-localbase/internal/model"
)

func TestSelectEvalChunkCandidatesPrefersUsefulChunks(t *testing.T) {
	chunks := []DocumentChunk{
		{ID: "doc-1-chunk-0", Text: "目录", Index: 0},
		{ID: "doc-1-chunk-1", Text: "AI LocalBase 支持知识库管理、文档上传、检索增强问答和聊天记录持久化。", Index: 1},
		{ID: "doc-1-chunk-2", Text: "这是一个普通说明段落，描述项目的背景信息和使用场景。", Index: 2},
	}

	selected := selectEvalChunkCandidates(chunks, 1)
	if len(selected) != 1 {
		t.Fatalf("expected 1 selected chunk, got %d", len(selected))
	}
	if selected[0].ID != "doc-1-chunk-1" {
		t.Fatalf("expected useful capability chunk, got %s", selected[0].ID)
	}
}

func TestSelectEvalChunkCandidatesKeepsStructuredSummaryPriority(t *testing.T) {
	chunks := []DocumentChunk{
		{ID: "doc-1-chunk-0", Text: "第2行：姓名：成员甲。薪资：300。第3行：姓名：成员乙。薪资：200。", Index: 0, Kind: "structured_row"},
		{ID: "doc-1-summary-0", Text: "统计摘要：文件《structured-records.csv》共有2条数据记录。\n统计摘要：字段“薪资”为数值列，非空值2个，最小值200.00，最大值300.00，平均值250.00。", Index: 1, Kind: "structured_summary"},
	}

	selected := selectEvalChunkCandidates(chunks, len(chunks))
	if len(selected) != 2 {
		t.Fatalf("expected 2 selected chunks, got %d", len(selected))
	}
	if selected[0].Kind != "structured_summary" {
		t.Fatalf("expected structured summary first, got %s", selected[0].Kind)
	}
}

func TestBuildStructuredSummaryEvalCasesAreGrounded(t *testing.T) {
	document := model.Document{
		ID:              "doc-1",
		KnowledgeBaseID: "kb-1",
		Name:            "structured-records.csv",
	}
	chunk := DocumentChunk{
		ID:              "doc-1-summary-0",
		KnowledgeBaseID: "kb-1",
		DocumentID:      "doc-1",
		DocumentName:    "structured-records.csv",
		Text: strings.Join([]string{
			"统计摘要：文件《structured-records.csv》共有4条数据记录。",
			"统计摘要：字段“薪资”为数值列，非空值4个，最小值100.00，最大值400.00，平均值250.00。",
			"统计摘要：字段“性别”为类别列，共4个非空值，主要分布为：女(2)、男(2)。",
		}, "\n"),
		Index: 0,
		Kind:  "structured_summary",
	}

	cases := buildEvalCasesFromChunk(document, chunk, 10)
	if len(cases) < 5 {
		t.Fatalf("expected structured summary cases, got %d", len(cases))
	}
	for _, item := range cases {
		if !validateEvalCase(item, document.Name, chunk.Text) {
			t.Fatalf("expected grounded eval case, got %#v", item)
		}
		if strings.Contains(item.Question, "主要讲了什么") || strings.Contains(item.Question, "包括哪些要点") {
			t.Fatalf("expected specific question, got %q", item.Question)
		}
	}

	var foundMax bool
	for _, item := range cases {
		if strings.Contains(item.Question, "最大值") && strings.Contains(item.Answer, "400.00") {
			foundMax = true
			break
		}
	}
	if !foundMax {
		t.Fatalf("expected max value eval case, got %#v", cases)
	}
}

func TestBuildStructuredRowEvalCasesAnswerExactField(t *testing.T) {
	document := model.Document{
		ID:              "doc-1",
		KnowledgeBaseID: "kb-1",
		Name:            "structured-records.csv",
	}
	chunk := DocumentChunk{
		ID:              "doc-1-chunk-0",
		KnowledgeBaseID: "kb-1",
		DocumentID:      "doc-1",
		DocumentName:    "structured-records.csv",
		Text:            "第2行：姓名：成员甲。性别：甲。职称：级别甲。教师编号：编号甲。年龄：41。手机号：联系方式甲。薪资：300。教龄：20。",
		Index:           0,
		Kind:            "structured_row",
	}

	cases := buildEvalCasesFromChunk(document, chunk, 5)
	if len(cases) == 0 {
		t.Fatal("expected structured row eval cases")
	}
	for _, item := range cases {
		if !validateEvalCase(item, document.Name, chunk.Text) {
			t.Fatalf("expected grounded row eval case, got %#v", item)
		}
	}
	foundRowQuestion := false
	for _, item := range cases {
		if item.Question == "《structured-records.csv》第2行的“姓名”是什么？" && item.Answer == "成员甲" {
			foundRowQuestion = true
			break
		}
	}
	if !foundRowQuestion {
		t.Fatalf("expected exact row field case, got %#v", cases)
	}
}

func TestBuildStructuredRowEvalCasesIncludeFactQueries(t *testing.T) {
	document := model.Document{
		ID:              "doc-1",
		KnowledgeBaseID: "kb-1",
		Name:            "structured-records.csv",
	}
	chunk := DocumentChunk{
		ID:              "doc-1-chunk-0",
		KnowledgeBaseID: "kb-1",
		DocumentID:      "doc-1",
		DocumentName:    "structured-records.csv",
		Text:            "第2行：姓名：成员甲。性别：甲。职称：级别甲。教师编号：编号甲。年龄：41。手机号：联系方式甲。薪资：300。教龄：20。",
		Index:           0,
		Kind:            "structured_row",
	}

	cases := buildEvalCasesFromChunk(document, chunk, 6)
	joinedQuestions := make([]string, 0, len(cases))
	for _, item := range cases {
		joinedQuestions = append(joinedQuestions, item.Question)
	}
	joined := strings.Join(joinedQuestions, "\n")
	for _, expected := range []string{
		"成员甲的手机号是什么？",
		"成员甲的薪资是多少？",
	} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("expected fact query %q in generated cases: %#v", expected, cases)
		}
	}
}

func TestBuildEvalCasesSkipsUnstructuredPlainText(t *testing.T) {
	document := model.Document{
		ID:              "doc-1",
		KnowledgeBaseID: "kb-1",
		Name:            "随笔.md",
	}
	chunk := DocumentChunk{
		ID:              "doc-1-chunk-0",
		KnowledgeBaseID: "kb-1",
		DocumentID:      "doc-1",
		DocumentName:    "随笔.md",
		Text:            "这是一段没有标题和明确字段的普通说明文字，只提供零散背景，不适合作为自动评估集的可靠来源。",
		Index:           0,
		Kind:            "text",
	}

	cases := buildEvalCasesFromChunk(document, chunk, 5)
	if len(cases) != 0 {
		t.Fatalf("expected no low-confidence cases, got %#v", cases)
	}
}

func TestBuildKeywordTextEvalCasesAreGrounded(t *testing.T) {
	document := model.Document{
		ID:              "doc-1",
		KnowledgeBaseID: "kb-1",
		Name:            "检索说明.md",
	}
	chunk := DocumentChunk{
		ID:              "doc-1-chunk-0",
		KnowledgeBaseID: "kb-1",
		DocumentID:      "doc-1",
		DocumentName:    "检索说明.md",
		Text:            "AI LocalBase 支持知识库管理、文档上传、检索调试、低置信样本沉淀和评估报告展示。混合检索会结合向量检索与关键词信号，用于提升召回质量。",
		Index:           0,
		Kind:            "text",
	}

	cases := buildEvalCasesFromChunk(document, chunk, 5)
	if len(cases) == 0 {
		t.Fatal("expected keyword eval cases")
	}
	for _, item := range cases {
		if !validateEvalCase(item, document.Name, chunk.Text) {
			t.Fatalf("expected grounded keyword eval case, got %#v", item)
		}
		if strings.Contains(item.Question, "主要讲了什么") {
			t.Fatalf("expected specific question, got %q", item.Question)
		}
	}
}

func TestBuildKeywordTextEvalCasesIncludeFuzzyQuestions(t *testing.T) {
	document := model.Document{
		ID:              "doc-1",
		KnowledgeBaseID: "kb-1",
		Name:            "质量验证.md",
	}
	chunk := DocumentChunk{
		ID:              "doc-1-chunk-0",
		KnowledgeBaseID: "kb-1",
		DocumentID:      "doc-1",
		DocumentName:    "质量验证.md",
		Text:            "系统通过评估集、评估报告、Hit Rate、MRR 和低置信样本分析来验证知识库回答质量，并结合检索调试定位命中问题，后续还会用质量趋势持续观察优化收益。",
		Index:           0,
		Kind:            "text",
	}

	cases := buildEvalCasesFromChunk(document, chunk, 5)
	var foundFuzzy bool
	for _, item := range cases {
		if !validateEvalCase(item, document.Name, chunk.Text) {
			t.Fatalf("expected grounded fuzzy eval case, got %#v", item)
		}
		if strings.Contains(item.Question, "如何验证知识库回答质量") {
			foundFuzzy = true
			if item.Difficulty != "hard" {
				t.Fatalf("expected fuzzy question difficulty hard, got %s", item.Difficulty)
			}
		}
	}
	if !foundFuzzy {
		t.Fatalf("expected fuzzy quality question, got %#v", cases)
	}
}

func TestBuildCrossDocumentEvalCasesAreGrounded(t *testing.T) {
	leftDocument := model.Document{ID: "doc-1", KnowledgeBaseID: "kb-1", Name: "检索.md"}
	rightDocument := model.Document{ID: "doc-2", KnowledgeBaseID: "kb-1", Name: "评估.md"}
	evidence := []evalCrossDocumentEvidence{
		{
			document: leftDocument,
			chunk:    DocumentChunk{ID: "chunk-1", DocumentID: "doc-1", Text: "混合检索会结合向量检索和关键词信号，用于提升知识库召回质量。"},
			keyword:  "混合检索",
			answer:   "混合检索会结合向量检索和关键词信号，用于提升知识库召回质量。",
		},
		{
			document: rightDocument,
			chunk:    DocumentChunk{ID: "chunk-2", DocumentID: "doc-2", Text: "评估报告通过 Hit Rate、MRR 和低置信样本分析来验证知识库回答质量。"},
			keyword:  "评估报告",
			answer:   "评估报告通过 Hit Rate、MRR 和低置信样本分析来验证知识库回答质量。",
		},
	}

	cases := buildCrossDocumentEvalCases(evidence, 2)
	if len(cases) != 1 {
		t.Fatalf("expected one cross document case, got %#v", cases)
	}
	item := cases[0]
	if item.AnswerType != "cross_document" || item.Difficulty != "hard" {
		t.Fatalf("unexpected cross document metadata: %#v", item)
	}
	if len(item.SourceDocuments) != 2 {
		t.Fatalf("expected two source documents, got %#v", item.SourceDocuments)
	}
	if !validateEvalCase(item, "", crossDocumentEvalEvidenceText(item, evidence)) {
		t.Fatalf("expected grounded cross document case, got %#v", item)
	}
}

func TestGenerateEvalDatasetPersistsDataset(t *testing.T) {
	tempDir := t.TempDir()
	documentPath := filepath.Join(tempDir, "structured-records.csv")
	content := strings.Join([]string{
		"姓名,性别,薪资",
		"成员甲,甲,300",
		"成员乙,乙,200",
		"成员丙,甲,100",
	}, "\n")
	if err := os.WriteFile(documentPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write csv: %v", err)
	}

	store := NewAppStateStore(filepath.Join(tempDir, "state.json"))
	service := &AppService{
		state: &model.AppState{
			Config: model.AppConfig{},
			KnowledgeBases: map[string]model.KnowledgeBase{
				"kb-1": {
					ID:        "kb-1",
					Name:      "结构化记录",
					CreatedAt: "2026-03-12T00:00:00Z",
					Documents: []model.Document{{
						ID:              "doc-1",
						KnowledgeBaseID: "kb-1",
						Name:            "structured-records.csv",
						Path:            documentPath,
						Status:          "indexed",
					}},
				},
			},
			EvalDatasets: map[string]model.EvalDataset{},
		},
		store: store,
		rag:   NewRagService(),
	}

	response, err := service.GenerateEvalDataset(model.GenerateEvalDatasetRequest{
		KnowledgeBaseID: "kb-1",
		MaxPerDocument:  3,
	})
	if err != nil {
		t.Fatalf("generate eval dataset: %v", err)
	}
	if response.DatasetID == "" || response.Count == 0 {
		t.Fatalf("expected saved dataset metadata, got %#v", response)
	}

	summaries := service.ListEvalDatasets("kb-1")
	if len(summaries) != 1 || summaries[0].ID != response.DatasetID {
		t.Fatalf("expected one saved dataset summary, got %#v", summaries)
	}

	dataset, err := service.GetEvalDataset(response.DatasetID)
	if err != nil {
		t.Fatalf("get eval dataset: %v", err)
	}
	if dataset.Count != response.Count || len(dataset.Items) != response.Count {
		t.Fatalf("expected saved dataset items, got %#v", dataset)
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("load persisted state: %v", err)
	}
	if _, ok := loaded.EvalDatasets[response.DatasetID]; !ok {
		t.Fatalf("expected dataset persisted to state, got %#v", loaded.EvalDatasets)
	}

	if err := service.DeleteEvalDataset(response.DatasetID); err != nil {
		t.Fatalf("delete eval dataset: %v", err)
	}
	if len(service.ListEvalDatasets("kb-1")) != 0 {
		t.Fatalf("expected deleted dataset")
	}
}

func TestAddEvalDatasetCandidateCreatesReviewDataset(t *testing.T) {
	tempDir := t.TempDir()
	store := NewAppStateStore(filepath.Join(tempDir, "state.json"))
	service := &AppService{
		state: &model.AppState{
			Config: model.AppConfig{},
			KnowledgeBases: map[string]model.KnowledgeBase{
				"kb-1": {
					ID:        "kb-1",
					Name:      "结构化记录",
					CreatedAt: "2026-03-12T00:00:00Z",
					Documents: []model.Document{{
						ID:              "doc-1",
						KnowledgeBaseID: "kb-1",
						Name:            "structured-records.csv",
						Status:          "indexed",
					}},
				},
			},
			EvalDatasets: map[string]model.EvalDataset{},
		},
		store: store,
		rag:   NewRagService(),
	}

	req := model.AddEvalDatasetCandidateRequest{
		KnowledgeBaseID: "kb-1",
		DocumentID:      "doc-1",
		Item: model.EvalGroundTruthCase{
			ID:             "debug-low-confidence-kb-1-001",
			Question:       "谁的薪资最高？",
			Answer:         "成员甲的薪资最高。",
			AnswerSnippets: []string{"成员甲,甲,300", "成员甲,甲,300"},
			SourceDocuments: []model.EvalSourceDocument{{
				KnowledgeBaseID: "kb-1",
				DocumentID:      "doc-1",
				ChunkID:         "chunk-1",
			}},
			AnswerType: "retrieval-debug-candidate",
			Difficulty: "hard",
		},
	}

	response, err := service.AddEvalDatasetCandidate(req)
	if err != nil {
		t.Fatalf("add eval candidate: %v", err)
	}
	if !response.Created || response.Dataset.Kind != evalDatasetKindReview {
		t.Fatalf("expected created review dataset, got %#v", response)
	}
	if response.Item.ReviewStatus != evalReviewStatusPending || !response.Item.Disabled {
		t.Fatalf("expected pending disabled candidate, got %#v", response.Item)
	}
	if len(response.Item.AnswerSnippets) != 1 {
		t.Fatalf("expected normalized snippets, got %#v", response.Item.AnswerSnippets)
	}

	updatedReq := req
	updatedReq.Item.Answer = "更新后的答案。"
	second, err := service.AddEvalDatasetCandidate(updatedReq)
	if err != nil {
		t.Fatalf("add duplicate eval candidate: %v", err)
	}
	if second.Dataset.ID != response.Dataset.ID || second.Dataset.Count != 1 || second.Created {
		t.Fatalf("expected duplicate candidate replaced in same dataset, got %#v", second)
	}

	dataset, err := service.GetEvalDataset(response.Dataset.ID)
	if err != nil {
		t.Fatalf("get review dataset: %v", err)
	}
	if dataset.Kind != evalDatasetKindReview || dataset.Count != 1 || dataset.Items[0].Answer != "更新后的答案。" {
		t.Fatalf("unexpected review dataset: %#v", dataset)
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("load persisted state: %v", err)
	}
	if loaded.EvalDatasets[response.Dataset.ID].Items[0].ReviewStatus != evalReviewStatusPending {
		t.Fatalf("expected persisted review status, got %#v", loaded.EvalDatasets[response.Dataset.ID].Items[0])
	}
}

func TestUpdateAndDeleteEvalDatasetItem(t *testing.T) {
	tempDir := t.TempDir()
	store := NewAppStateStore(filepath.Join(tempDir, "state.json"))
	service := &AppService{
		state: &model.AppState{
			Config: model.AppConfig{},
			KnowledgeBases: map[string]model.KnowledgeBase{
				"kb-1": {
					ID:        "kb-1",
					Name:      "结构化记录",
					CreatedAt: "2026-03-12T00:00:00Z",
				},
			},
			EvalDatasets: map[string]model.EvalDataset{
				"eval-1": {
					ID:              "eval-1",
					Name:            "待审核评估样本 - 结构化记录",
					Kind:            evalDatasetKindReview,
					KnowledgeBaseID: "kb-1",
					Count:           1,
					DocumentCount:   1,
					CreatedAt:       "2026-03-12T00:00:00Z",
					Items: []model.EvalGroundTruthCase{{
						ID:             "case-1",
						Question:       "谁的薪资最高？",
						Answer:         "候选答案",
						AnswerSnippets: []string{"候选片段"},
						SourceDocuments: []model.EvalSourceDocument{{
							KnowledgeBaseID: "kb-1",
							DocumentID:      "doc-1",
							ChunkID:         "chunk-1",
						}},
						AnswerType:   "retrieval-debug-candidate",
						Difficulty:   "hard",
						ReviewStatus: evalReviewStatusPending,
						Disabled:     true,
					}},
				},
			},
		},
		store: store,
		rag:   NewRagService(),
	}

	updateResp, err := service.UpdateEvalDatasetItem("eval-1", "case-1", model.UpdateEvalDatasetItemRequest{
		Item: model.EvalGroundTruthCase{
			ID:             "ignored-id",
			Question:       "谁的薪资最高？",
			Answer:         "成员甲的薪资最高。",
			AnswerSnippets: []string{"成员甲,300"},
			AnswerType:     "numeric",
			Difficulty:     "medium",
			ReviewStatus:   evalReviewStatusApproved,
			Disabled:       false,
		},
	})
	if err != nil {
		t.Fatalf("update eval dataset item: %v", err)
	}
	if updateResp.Item.ID != "case-1" || updateResp.Item.ReviewStatus != evalReviewStatusApproved || updateResp.Item.Disabled {
		t.Fatalf("unexpected updated item: %#v", updateResp.Item)
	}
	if len(updateResp.Item.SourceDocuments) != 1 {
		t.Fatalf("expected source documents preserved, got %#v", updateResp.Item.SourceDocuments)
	}

	deleteResp, err := service.DeleteEvalDatasetItem("eval-1", "case-1")
	if err != nil {
		t.Fatalf("delete eval dataset item: %v", err)
	}
	if deleteResp.Dataset.Count != 0 {
		t.Fatalf("expected empty dataset after delete, got %#v", deleteResp.Dataset)
	}

	dataset, err := service.GetEvalDataset("eval-1")
	if err != nil {
		t.Fatalf("get eval dataset: %v", err)
	}
	if dataset.Count != 0 || len(dataset.Items) != 0 {
		t.Fatalf("expected deleted item, got %#v", dataset)
	}
}

func TestEvalCaseHitPrefersChunkDocumentThenSnippet(t *testing.T) {
	item := model.EvalGroundTruthCase{
		ID:             "case-1",
		Question:       "谁的薪资最高？",
		Answer:         "成员甲",
		AnswerSnippets: []string{"成员甲"},
		SourceDocuments: []model.EvalSourceDocument{{
			KnowledgeBaseID: "kb-1",
			DocumentID:      "doc-1",
			ChunkID:         "doc-1-chunk-2",
		}},
	}
	chunks := []model.RetrievalDebugChunk{
		{ID: "doc-1-chunk-1", DocumentID: "doc-1", Text: "成员乙的薪资是 200。"},
		{ID: "doc-1-chunk-2", DocumentID: "doc-1", Text: "成员甲的薪资是 300。"},
	}

	hit, rank, matchedBy := evalCaseHit(item, chunks)
	if !hit || rank != 2 || matchedBy != "chunk" {
		t.Fatalf("expected chunk hit at rank 2, got hit=%v rank=%d matchedBy=%s", hit, rank, matchedBy)
	}

	item.SourceDocuments[0].ChunkID = "missing"
	hit, rank, matchedBy = evalCaseHit(item, chunks)
	if !hit || rank != 1 || matchedBy != "document" {
		t.Fatalf("expected document hit at rank 1, got hit=%v rank=%d matchedBy=%s", hit, rank, matchedBy)
	}

	item.SourceDocuments = nil
	hit, rank, matchedBy = evalCaseHit(item, chunks)
	if !hit || rank != 2 || matchedBy != "snippet" {
		t.Fatalf("expected snippet hit at rank 2, got hit=%v rank=%d matchedBy=%s", hit, rank, matchedBy)
	}
}

func TestEvalCaseHitRequiresAllCrossDocumentSources(t *testing.T) {
	item := model.EvalGroundTruthCase{
		ID:         "case-cross",
		Question:   "两个文档分别提到了什么？",
		Answer:     "检索文档和评估文档的答案。",
		AnswerType: "cross_document",
		SourceDocuments: []model.EvalSourceDocument{
			{KnowledgeBaseID: "kb-1", DocumentID: "doc-1", ChunkID: "chunk-1"},
			{KnowledgeBaseID: "kb-1", DocumentID: "doc-2", ChunkID: "chunk-2"},
		},
	}

	partialChunks := []model.RetrievalDebugChunk{
		{ID: "chunk-1", DocumentID: "doc-1", Text: "混合检索说明。"},
	}
	hit, rank, matchedBy := evalCaseHit(item, partialChunks)
	if hit || rank != -1 || matchedBy != "" {
		t.Fatalf("expected partial cross document hit to fail, got hit=%v rank=%d matchedBy=%s", hit, rank, matchedBy)
	}

	fullChunks := []model.RetrievalDebugChunk{
		{ID: "chunk-1", DocumentID: "doc-1", Text: "混合检索说明。"},
		{ID: "chunk-2", DocumentID: "doc-2", Text: "评估报告说明。"},
	}
	hit, rank, matchedBy = evalCaseHit(item, fullChunks)
	if !hit || rank != 2 || matchedBy != "cross_document" {
		t.Fatalf("expected full cross document hit, got hit=%v rank=%d matchedBy=%s", hit, rank, matchedBy)
	}
}

func TestBuildEvalRunMetrics(t *testing.T) {
	metrics := buildEvalRunMetrics([]model.EvalRunCaseResult{
		{Hit: true, HitRank: 1, ReciprocalRank: 1, ElapsedMs: 10, EvidenceSupport: true, DirectEvidence: true, EvidenceGateInputCount: 2, EvidenceGateOutputCount: 1, EvidenceGateDroppedCount: 1},
		{Hit: true, HitRank: 2, ReciprocalRank: 0.5, ElapsedMs: 20, LowConfidence: true, EvidenceSupport: false, EvidenceIssue: "命中来源但未覆盖答案证据片段"},
		{Hit: false, HitRank: -1, ElapsedMs: 30, Error: "未命中", EvidenceSupport: false, EvidenceGateInputCount: 2, EvidenceGateOutputCount: 0, EvidenceGateDroppedCount: 2},
	}, 2)

	if metrics.TotalCases != 3 || metrics.HitCount != 2 || metrics.MissCount != 1 {
		t.Fatalf("unexpected counts: %#v", metrics)
	}
	if metrics.HitRate < 0.66 || metrics.HitRate > 0.67 {
		t.Fatalf("unexpected hit rate: %#v", metrics)
	}
	if metrics.MRR != 0.5 {
		t.Fatalf("unexpected mrr: %#v", metrics)
	}
	if metrics.LowConfidence != 1 || metrics.ErrorCount != 1 || metrics.SkippedDisabled != 2 {
		t.Fatalf("unexpected diagnostic counts: %#v", metrics)
	}
	if metrics.EvidenceSupportedCount != 1 || metrics.CitationMismatchCount != 1 || metrics.DirectEvidenceHitCount != 1 {
		t.Fatalf("unexpected evidence counts: %#v", metrics)
	}
	if metrics.EvidenceSupportRate < 0.33 || metrics.EvidenceSupportRate > 0.34 {
		t.Fatalf("unexpected evidence support rate: %#v", metrics)
	}
	if metrics.EvidenceGateDroppedCount != 3 || metrics.EvidenceGateAffectedCases != 2 || metrics.EvidenceGateEmptyResults != 1 {
		t.Fatalf("unexpected evidence gate metrics: %#v", metrics)
	}
	if metrics.LatencyP50Ms != 20 || metrics.LatencyP95Ms != 20 {
		t.Fatalf("unexpected latency percentiles: %#v", metrics)
	}
}

func TestEvalCaseEvidenceMetricsSeparateRelevantAndIrrelevantChunks(t *testing.T) {
	item := model.EvalGroundTruthCase{
		Question:       "示例机构的成立时间是什么？",
		AnswerSnippets: []string{"成立于 1893 年"},
		SourceDocuments: []model.EvalSourceDocument{{
			DocumentID: "doc-1",
			ChunkID:    "chunk-1",
		}},
	}
	metrics := evalCaseEvidenceMetrics(item, []model.RetrievalDebugChunk{
		{ID: "chunk-1", DocumentID: "doc-1", Text: "示例机构成立于 1893 年。", EvidenceID: "ev-1", LineStart: 3, LineEnd: 3},
		{ID: "chunk-2", DocumentID: "doc-2", Text: "这是无关的部署说明。"},
	})
	if metrics.citationPrecision != 0.5 || metrics.coverage != 1 || metrics.irrelevantRate != 0.5 {
		t.Fatalf("unexpected evidence precision metrics: %+v", metrics)
	}
	if metrics.locationMissingRate != 0 {
		t.Fatalf("expected located citation evidence, got %+v", metrics)
	}
}

func TestEvalCaseEvidenceSupportDetectsCitationMismatch(t *testing.T) {
	item := model.EvalGroundTruthCase{
		Question:       "成员甲的手机号是多少？",
		Answer:         "联系方式甲",
		AnswerSnippets: []string{"联系方式甲"},
		SourceDocuments: []model.EvalSourceDocument{{
			DocumentID: "doc-1",
			ChunkID:    "chunk-1",
		}},
	}
	chunks := []model.RetrievalDebugChunk{
		{ID: "chunk-1", DocumentID: "doc-1", Text: "成员甲的地址是城市甲。"},
	}

	supported, issue := evalCaseEvidenceSupport(item, chunks, true)
	if supported || !strings.Contains(issue, "未覆盖答案证据片段") {
		t.Fatalf("expected citation mismatch, got supported=%v issue=%q", supported, issue)
	}

	chunks[0].Text = "成员甲的手机号是联系方式甲。"
	supported, issue = evalCaseEvidenceSupport(item, chunks, true)
	if !supported || issue != "" {
		t.Fatalf("expected supported evidence, got supported=%v issue=%q", supported, issue)
	}
	if !evalCaseDirectEvidence(item, chunks) {
		t.Fatal("expected direct fact evidence")
	}
}

func TestEvalRunSearchModeLabel(t *testing.T) {
	if actual := evalRunSearchModeLabel("hybrid", "dense"); actual != "hybrid" {
		t.Fatalf("expected actual mode to win, got %s", actual)
	}
	if actual := evalRunSearchModeLabel("", "hybrid"); actual != "hybrid" {
		t.Fatalf("expected requested hybrid fallback, got %s", actual)
	}
	if actual := evalRunSearchModeLabel("", "auto"); actual != "dense" {
		t.Fatalf("expected unresolved auto to fall back to dense, got %s", actual)
	}
}

func TestEvalRunQueryRewriteUsed(t *testing.T) {
	if !evalRunQueryRewriteUsed(model.RunEvalDatasetRequest{}, true) {
		t.Fatal("expected default query rewrite setting to be used")
	}

	disabled := false
	if evalRunQueryRewriteUsed(model.RunEvalDatasetRequest{EnableQueryRewrite: &disabled}, true) {
		t.Fatal("expected explicit query rewrite override to win")
	}
}

func TestListEvalRunsAndDeleteDatasetCleanup(t *testing.T) {
	tempDir := t.TempDir()
	store := NewAppStateStore(filepath.Join(tempDir, "state.json"))
	service := &AppService{
		state: &model.AppState{
			Config:         model.AppConfig{},
			KnowledgeBases: map[string]model.KnowledgeBase{},
			EvalDatasets: map[string]model.EvalDataset{
				"eval-1": {
					ID:              "eval-1",
					Name:            "评估集 - 结构化记录",
					KnowledgeBaseID: "kb-1",
					Count:           1,
					CreatedAt:       "2026-03-12T00:00:00Z",
				},
			},
			EvalRuns: map[string]model.RunEvalDatasetResponse{
				"run-1": {
					RunID:           "run-1",
					DatasetID:       "eval-1",
					DatasetName:     "评估集 - 结构化记录",
					KnowledgeBaseID: "kb-1",
					StartedAt:       "2026-03-12T00:00:01Z",
					Metrics:         model.EvalRunMetrics{TotalCases: 1, HitRate: 1, MRR: 1},
				},
				"run-2": {
					RunID:           "run-2",
					DatasetID:       "eval-other",
					DatasetName:     "其他评估集",
					KnowledgeBaseID: "kb-2",
					StartedAt:       "2026-03-12T00:00:02Z",
					Metrics:         model.EvalRunMetrics{TotalCases: 1},
				},
			},
		},
		store: store,
		rag:   NewRagService(),
	}

	runs := service.ListEvalRuns("kb-1", "")
	if len(runs) != 1 || runs[0].RunID != "run-1" {
		t.Fatalf("expected kb-1 run, got %#v", runs)
	}
	if err := service.DeleteEvalDataset("eval-1"); err != nil {
		t.Fatalf("delete eval dataset: %v", err)
	}
	if len(service.ListEvalRuns("kb-1", "")) != 0 {
		t.Fatalf("expected eval-1 runs removed")
	}
	if len(service.ListEvalRuns("kb-2", "")) != 1 {
		t.Fatalf("expected unrelated runs preserved")
	}
}

func TestEvalRunComparisonFingerprint(t *testing.T) {
	newFixture := func() (*AppService, model.EvalDataset) {
		return &AppService{state: &model.AppState{
				Config: model.AppConfig{
					Embedding: model.EmbeddingConfig{Provider: "ollama", BaseURL: "http://localhost:11434", Model: "embed", APIKey: "secret-embedding"},
					Chat:      model.ChatConfig{Provider: "ollama", BaseURL: "http://localhost:11434", Model: "chat", APIKey: "secret-chat"},
				},
				KnowledgeBases: map[string]model.KnowledgeBase{
					"kb-1": {ID: "kb-1", Documents: []model.Document{
						{ID: "doc-1", Status: "indexed", Checksum: "checksum-1", IndexFence: "fence-1", ChunkCount: 2},
						{ID: "doc-2", Status: "indexed", Checksum: "checksum-2", IndexFence: "fence-2", ChunkCount: 3},
					}},
					"kb-2": {ID: "kb-2", Documents: []model.Document{{ID: "other", Status: "indexed"}}},
				},
			}}, model.EvalDataset{ID: "eval-1", KnowledgeBaseID: "kb-1", Items: []model.EvalGroundTruthCase{
				{ID: "case-1", Question: "示例功能是什么？", Answer: "检索", AnswerSnippets: []string{"检索"}, SourceDocuments: []model.EvalSourceDocument{{DocumentID: "doc-1"}}},
				{ID: "disabled", Question: "停用问题", Disabled: true},
			}}
	}
	for _, tc := range []struct {
		name   string
		change func(*AppService, *model.EvalDataset)
		equal  bool
	}{
		{"question", func(_ *AppService, d *model.EvalDataset) { d.Items[0].Question = "另一个问题" }, false},
		{"answer", func(_ *AppService, d *model.EvalDataset) { d.Items[0].Answer = "新答案" }, false},
		{"source", func(_ *AppService, d *model.EvalDataset) { d.Items[0].SourceDocuments[0].DocumentID = "doc-2" }, false},
		{"index fence", func(s *AppService, _ *model.EvalDataset) {
			s.state.KnowledgeBases["kb-1"].Documents[1].IndexFence = "rebuilt"
		}, false},
		{"checksum", func(s *AppService, _ *model.EvalDataset) {
			s.state.KnowledgeBases["kb-1"].Documents[0].Checksum = "changed"
		}, false},
		{"document name", func(s *AppService, _ *model.EvalDataset) {
			s.state.KnowledgeBases["kb-1"].Documents[0].Name = "renamed.md"
		}, false},
		{"excluded document", func(s *AppService, _ *model.EvalDataset) {
			s.state.KnowledgeBases["kb-1"].Documents[1].DeletionPending = true
		}, false},
		{"embedding", func(s *AppService, _ *model.EvalDataset) { s.state.Config.Embedding.Model = "embed-v2" }, false},
		{"rewrite model", func(s *AppService, _ *model.EvalDataset) { s.state.Config.Chat.Model = "chat-v2" }, false},
		{"disabled case", func(_ *AppService, d *model.EvalDataset) { d.Items[1].Question = "停用问题变更" }, true},
		{"review notes", func(_ *AppService, d *model.EvalDataset) {
			d.Items[0].Notes = "复核备注"
			d.Items[0].ReviewStatus = "reviewed"
		}, true},
		{"credential rotation", func(s *AppService, _ *model.EvalDataset) {
			s.state.Config.Embedding.APIKey = "rotated"
			s.state.Config.Chat.APIKey = "rotated"
		}, true},
		{"unrelated scope", func(s *AppService, _ *model.EvalDataset) {
			s.state.KnowledgeBases["kb-2"].Documents[0].IndexFence = "rebuilt"
		}, true},
		{"document order", func(s *AppService, _ *model.EvalDataset) {
			docs := s.state.KnowledgeBases["kb-1"].Documents
			docs[0], docs[1] = docs[1], docs[0]
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, dataset := newFixture()
			before := s.evalRunComparisonFingerprint(dataset, false)
			if !strings.HasPrefix(before, "web-retrieval-v2:") || len(before) != len("web-retrieval-v2:")+64 {
				t.Fatalf("expected opaque versioned fingerprint, got %q", before)
			}
			tc.change(s, &dataset)
			after := s.evalRunComparisonFingerprint(dataset, false)
			if (before == after) != tc.equal {
				t.Fatalf("fingerprint equality = %v, want %v", before == after, tc.equal)
			}
		})
	}
	s, dataset := newFixture()
	if s.evalRunComparisonFingerprint(dataset, false) == s.evalRunComparisonFingerprint(dataset, true) {
		t.Fatal("including disabled cases must change the sample snapshot")
	}
	dataset.DocumentID = "doc-1"
	before := s.evalRunComparisonFingerprint(dataset, false)
	s.state.KnowledgeBases["kb-1"].Documents[1].IndexFence = "rebuilt"
	if before != s.evalRunComparisonFingerprint(dataset, false) {
		t.Fatal("document scope must exclude other documents")
	}
	dataset.DocumentID = "missing"
	if s.evalRunComparisonFingerprint(dataset, false) != "" {
		t.Fatal("invalid scope must not receive a comparison fingerprint")
	}
}

func TestEvalRunFilenameRoutingSnapshot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		point := map[string]any{"id": "chunk-1", "score": 0.99, "payload": map[string]any{
			"chunk_id": "chunk-1", "document_id": "doc-1", "document_name": "plan.md",
			"knowledge_base_id": "kb-1", "index_fence": "fence-1", "text": "synthetic evidence",
		}}
		switch {
		case req.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"config": map[string]any{"params": map[string]any{"vectors": map[string]any{"size": 1, "distance": "Cosine"}}}}})
		case strings.HasSuffix(req.URL.Path, "/points/query"):
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": []any{point}}})
		case strings.HasSuffix(req.URL.Path, "/points/search"):
			_ = json.NewEncoder(w).Encode(map[string]any{"result": []any{point}})
		default:
			t.Errorf("unexpected synthetic request: %s %s", req.Method, req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	defer server.Close()

	for _, excluded := range []model.Document{
		{Status: "processing"}, {Status: "failed"}, {Status: "indexed", DeletionPending: true},
	} {
		t.Run(excluded.Status+"-"+strconv.FormatBool(excluded.DeletionPending), func(t *testing.T) {
			service := &AppService{
				state: &model.AppState{KnowledgeBases: map[string]model.KnowledgeBase{
					"kb-1": {ID: "kb-1", Documents: []model.Document{{ID: "doc-1", Name: "plan.md", Status: "indexed", Checksum: "original", IndexFence: "fence-1", ChunkCount: 1}}},
				}},
				qdrant: NewQdrantService(model.ServerConfig{QdrantURL: server.URL, QdrantVectorSize: 1, QdrantCollectionPrefix: "synthetic"}),
			}
			dataset := model.EvalDataset{ID: "eval-1", KnowledgeBaseID: "kb-1", Items: []model.EvalGroundTruthCase{{ID: "case-1", Question: "plan.md"}}}
			req := model.ChatCompletionRequest{KnowledgeBaseID: "kb-1"}
			before := service.evalRunComparisonFingerprint(dataset, false)
			baseline, err := service.collectCandidates(t.Context(), []string{"kb-1"}, req, []float64{0.1}, 5, false, "plan.md")
			if err != nil || len(baseline) != 1 {
				t.Fatalf("synthetic baseline candidates=%d error=%v", len(baseline), err)
			}
			excluded.ID, excluded.Name, excluded.Checksum = "new-doc", "plan.md", "different-content"
			kb := service.state.KnowledgeBases["kb-1"]
			kb.Documents = append([]model.Document{excluded}, kb.Documents...)
			service.state.KnowledgeBases["kb-1"] = kb
			if service.evalRunComparisonFingerprint(dataset, false) != before {
				t.Fatal("unretrievable documents must not change the snapshot")
			}
			for _, query := range []string{"plan.md", "plan", "1234567890123.md"} {
				if got := service.findDocumentByFilename("kb-1", query); got != "doc-1" {
					t.Fatalf("filename route %q selected %q instead of the indexed document", query, got)
				}
			}
			after, err := service.collectCandidates(t.Context(), []string{"kb-1"}, req, []float64{0.1}, 5, false, "plan.md")
			if err != nil || len(after) != 1 || after[0].DocumentID != "doc-1" {
				t.Fatalf("unretrievable same-name document changed retrieval: candidates=%+v error=%v", after, err)
			}
		})
	}
}

func TestEvalRunPinsAutomaticSearchMode(t *testing.T) {
	for _, changeIndex := range []bool{false, true} {
		name := "default mode changes"
		if changeIndex {
			name = "index changes"
		}
		t.Run(name, func(t *testing.T) {
			var service *AppService
			var changeMode sync.Once
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case req.URL.Path == "/api/embed":
					_ = json.NewEncoder(w).Encode(map[string]any{"embeddings": [][]float64{{0.1}}})
				case strings.HasSuffix(req.URL.Path, "/points/query"), strings.HasSuffix(req.URL.Path, "/points/search"):
					changeMode.Do(func() {
						service.state.Mu.Lock()
						service.state.Config.Retrieval.DefaultSearchMode = "hybrid"
						if changeIndex {
							service.state.KnowledgeBases["kb-1"].Documents[0].IndexFence = "changed-during-run"
						}
						service.state.Mu.Unlock()
					})
					if strings.HasSuffix(req.URL.Path, "/points/query") {
						_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": []any{}}})
					} else {
						_ = json.NewEncoder(w).Encode(map[string]any{"result": []any{}})
					}
				case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/collections/"):
					_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"config": map[string]any{"params": map[string]any{"vectors": map[string]any{"size": 1, "distance": "Cosine"}}}}})
				default:
					t.Errorf("unexpected stub request: %s %s", req.Method, req.URL.Path)
					http.NotFound(w, req)
				}
			}))
			defer server.Close()
			embedding := model.EmbeddingModelConfig{Provider: "ollama", BaseURL: server.URL, Model: "synthetic-embedding"}
			service = &AppService{
				state: &model.AppState{
					Config: model.AppConfig{
						Embedding: model.EmbeddingConfig{Provider: embedding.Provider, BaseURL: embedding.BaseURL, Model: embedding.Model},
						Retrieval: model.RetrievalConfig{DefaultSearchMode: "dense", HybridSearchEnabled: true},
					},
					KnowledgeBases: map[string]model.KnowledgeBase{"kb-1": {ID: "kb-1", Documents: []model.Document{{
						ID: "doc-1", Status: "indexed", ChunkCount: 1, EmbeddingFingerprint: embeddingConfigFingerprint(embedding, 1),
					}}}},
					EvalDatasets: map[string]model.EvalDataset{"eval-1": {ID: "eval-1", KnowledgeBaseID: "kb-1", Items: []model.EvalGroundTruthCase{
						{ID: "case-1", Question: "合成检索问题甲"},
						{ID: "case-2", Question: "合成检索问题乙"},
					}}},
				},
				store:  NewAppStateStore(filepath.Join(t.TempDir(), "state.json")),
				rag:    NewRagService(),
				qdrant: NewQdrantService(model.ServerConfig{QdrantURL: server.URL, QdrantVectorSize: 1, QdrantCollectionPrefix: "synthetic"}),
			}
			run, err := service.RunEvalDataset("eval-1", model.RunEvalDatasetRequest{SearchMode: "auto"})
			if err != nil {
				t.Fatal(err)
			}
			if service.currentRetrievalConfig().DefaultSearchMode != "hybrid" {
				t.Fatal("stub did not change the default mode during retrieval")
			}
			if run.SearchMode != "dense" || len(run.Cases) != 2 {
				t.Fatalf("automatic mode was not pinned for the entire run: %+v", run)
			}
			if changeIndex {
				if run.ComparisonFingerprint != "" || !strings.Contains(run.ComparisonUnavailableReason, "发生变化") {
					t.Fatalf("mid-run index change must invalidate comparison: %+v", run)
				}
			} else if run.ComparisonFingerprint == "" {
				t.Fatal("changing only the default mode must not affect the pinned strategy")
			}
		})
	}
}

func TestEvalRunPinsModelConfigurationAcrossCases(t *testing.T) {
	for _, initialAPIKey := range []string{"synthetic-key-a", ""} {
		t.Run("initial-key="+initialAPIKey, func(t *testing.T) {
			var service *AppService
			var usedModels, authHeaders, embeddingAuthHeaders []string
			var mu sync.Mutex
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(req.URL.Path, "/chat/completions"):
					var payload struct {
						Model string `json:"model"`
					}
					if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					usedModels = append(usedModels, payload.Model)
					authHeaders = append(authHeaders, req.Header.Get("Authorization"))
					requestCount := len(usedModels)
					mu.Unlock()
					service.state.Mu.Lock()
					if requestCount == 1 {
						service.state.Config.Chat.Model = "synthetic-b"
						service.state.Config.Chat.APIKey = "synthetic-key-b"
						service.state.Config.Embedding.APIKey = "synthetic-key-b"
						service.state.Config.Chat.Temperature = 0.9
					} else {
						service.state.Config.Chat.Model = "synthetic-a"
						service.state.Config.Chat.APIKey = initialAPIKey
						service.state.Config.Embedding.APIKey = initialAPIKey
						service.state.Config.Chat.Temperature = 0.3
					}
					service.state.Mu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "synthetic", "model": payload.Model, "choices": []any{map[string]any{
						"message": map[string]any{"role": "assistant", "content": "synthetic rewritten query"}, "finish_reason": "stop",
					}}})
				case strings.HasSuffix(req.URL.Path, "/embeddings"):
					var payload openAIEmbeddingRequest
					if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					embeddingAuthHeaders = append(embeddingAuthHeaders, req.Header.Get("Authorization"))
					mu.Unlock()
					data := make([]map[string]any, len(payload.Input))
					for index := range data {
						data[index] = map[string]any{"index": index, "embedding": []float64{0.1}}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
				case strings.HasSuffix(req.URL.Path, "/points/query"):
					_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": []any{}}})
				case strings.HasSuffix(req.URL.Path, "/points/search"):
					_ = json.NewEncoder(w).Encode(map[string]any{"result": []any{}})
				case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/collections/"):
					_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"config": map[string]any{"params": map[string]any{"vectors": map[string]any{"size": 1, "distance": "Cosine"}}}}})
				default:
					t.Errorf("unexpected synthetic request: %s %s", req.Method, req.URL.Path)
					http.NotFound(w, req)
				}
			}))
			defer server.Close()
			embedding := model.EmbeddingModelConfig{Provider: "openai", BaseURL: server.URL, Model: "synthetic-embedding", APIKey: initialAPIKey}
			dataset := model.EvalDataset{ID: "eval-models", KnowledgeBaseID: "kb-1", Items: []model.EvalGroundTruthCase{
				{ID: "case-a", Question: "合成检索问题甲"}, {ID: "case-b", Question: "合成检索问题乙"},
			}}
			service = &AppService{
				state: &model.AppState{
					Config: model.AppConfig{
						Chat:      model.ChatConfig{Provider: "openai", BaseURL: server.URL, Model: "synthetic-a", APIKey: initialAPIKey, Temperature: 0.3},
						Embedding: model.EmbeddingConfig{Provider: embedding.Provider, BaseURL: embedding.BaseURL, Model: embedding.Model, APIKey: initialAPIKey},
					},
					KnowledgeBases: map[string]model.KnowledgeBase{"kb-1": {ID: "kb-1", Documents: []model.Document{{ID: "doc-1", Status: "indexed", ChunkCount: 1, EmbeddingFingerprint: embeddingConfigFingerprint(embedding, 1)}}}},
					EvalDatasets:   map[string]model.EvalDataset{dataset.ID: dataset},
				},
				store:         NewAppStateStore(filepath.Join(t.TempDir(), "state.json")),
				rag:           NewRagService(),
				qdrant:        NewQdrantService(model.ServerConfig{QdrantURL: server.URL, QdrantVectorSize: 1, QdrantCollectionPrefix: "synthetic"}),
				queryRewriter: NewLLMQueryRewriter(NewLLMService()),
			}
			service.rag.SetQdrantService(service.qdrant)
			before := service.evalRunComparisonSnapshot(dataset, false)
			if before.models.Chat.ContextMessageLimit != 12 || before.models.Embedding != embedding {
				t.Fatalf("snapshot differs from runtime model defaults: %+v", before)
			}
			enabled := true
			run, err := service.RunEvalDatasetWithContext(context.Background(), dataset.ID, model.RunEvalDatasetRequest{SearchMode: "dense", EnableQueryRewrite: &enabled, QueryRewriteMaxVariants: 1})
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if strings.Join(usedModels, ",") != "synthetic-a,synthetic-a" {
				t.Fatalf("run mixed model configurations: %v", usedModels)
			}
			expectedAuth := ""
			if initialAPIKey != "" {
				expectedAuth = "Bearer " + initialAPIKey
			}
			if len(embeddingAuthHeaders) == 0 {
				t.Fatal("embedding requests did not reach the local HTTP server")
			}
			for _, headers := range [][]string{authHeaders, embeddingAuthHeaders} {
				for _, header := range headers {
					if header != expectedAuth {
						t.Fatalf("run changed captured model credentials: got %q, want %q", header, expectedAuth)
					}
				}
			}
			if run.ComparisonFingerprint == "" || run.ComparisonFingerprint != before.fingerprint || run.ComparisonUnavailableReason != "" {
				t.Fatalf("fixed-model run did not retain its resource snapshot: %+v", run)
			}
		})
	}
}

func TestEvalRunComparisonMetadataPersists(t *testing.T) {
	store := NewAppStateStore(filepath.Join(t.TempDir(), "state.json"))
	service := &AppService{
		state: &model.AppState{
			KnowledgeBases: map[string]model.KnowledgeBase{"kb-1": {ID: "kb-1"}},
			EvalDatasets: map[string]model.EvalDataset{
				"eval-1": {ID: "eval-1", KnowledgeBaseID: "kb-1", Items: []model.EvalGroundTruthCase{{ID: "case-1", Question: "示例功能是什么？"}}},
			},
		},
		store: store,
		rag:   NewRagService(),
	}
	run, err := service.RunEvalDataset("eval-1", model.RunEvalDatasetRequest{TopK: 5, QueryRewriteMaxVariants: 2})
	if err != nil {
		t.Fatal(err)
	}
	if run.ComparisonFingerprint == "" || run.TopK != 5 || run.QueryRewriteMaxVariants != 2 || run.ComparisonUnavailableReason != "" {
		t.Fatalf("unexpected run snapshot: %+v", run)
	}
	summary := service.ListEvalRuns("kb-1", "eval-1")[0]
	if summary.ComparisonFingerprint != run.ComparisonFingerprint || summary.TopK != 5 || summary.QueryRewriteMaxVariants != 2 {
		t.Fatalf("summary lost snapshot: %+v", summary)
	}
	persisted, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.EvalRuns[run.RunID].ComparisonFingerprint != run.ComparisonFingerprint {
		t.Fatal("persisted run lost comparison fingerprint")
	}
	legacy := evalRunSummary(model.RunEvalDatasetResponse{RunID: "legacy"})
	if legacy.ComparisonFingerprint != "" {
		t.Fatal("legacy run must not acquire today's snapshot")
	}
}

func TestEvalDatasetDocumentsRejectsAmbiguousDocumentID(t *testing.T) {
	service := &AppService{state: &model.AppState{
		KnowledgeBases: map[string]model.KnowledgeBase{
			"kb-1": {ID: "kb-1", Documents: []model.Document{{ID: "doc-duplicate", KnowledgeBaseID: "kb-1", Path: "/tmp/one.txt"}}},
			"kb-2": {ID: "kb-2", Documents: []model.Document{{ID: "doc-duplicate", KnowledgeBaseID: "kb-2", Path: "/tmp/two.txt"}}},
		},
		EvalDatasets: map[string]model.EvalDataset{},
		EvalRuns:     map[string]model.RunEvalDatasetResponse{},
	}}

	_, err := service.evalDatasetDocuments(model.GenerateEvalDatasetRequest{DocumentID: "doc-duplicate"})
	if err == nil || !strings.Contains(err.Error(), "document id is ambiguous") {
		t.Fatalf("expected ambiguous document rejection, got %v", err)
	}
}
