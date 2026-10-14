package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"ai-localbase/internal/model"
)

const (
	embeddingIndexStatusNotApplicable = "not_applicable"
	embeddingIndexStatusCompatible    = "compatible"
	embeddingIndexStatusUnverified    = "unverified"
	embeddingIndexStatusMismatch      = "mismatch"
)

type embeddingFingerprintInput struct {
	Provider   string `json:"provider"`
	BaseURL    string `json:"baseUrl"`
	Model      string `json:"model"`
	VectorSize int    `json:"vectorSize"`
}

func embeddingConfigFingerprint(config model.EmbeddingModelConfig, vectorSize int) string {
	provider := strings.ToLower(strings.TrimSpace(config.Provider))
	modelName := strings.TrimSpace(config.Model)
	baseURL := normalizeEmbeddingBaseURL(config.BaseURL)
	if provider == "" || modelName == "" || baseURL == "" || vectorSize <= 0 {
		return ""
	}

	encoded, err := json.Marshal(embeddingFingerprintInput{
		Provider:   provider,
		BaseURL:    baseURL,
		Model:      modelName,
		VectorSize: vectorSize,
	})
	if err != nil {
		return ""
	}
	hash := sha256.Sum256(encoded)
	return hex.EncodeToString(hash[:])
}

func normalizeEmbeddingBaseURL(raw string) string {
	value := strings.TrimRight(strings.TrimSpace(raw), "/")
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return value
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return strings.TrimRight(parsed.String(), "/")
}

func embeddingIndexCompatibilityStatus(document model.Document, expectedFingerprint string) string {
	if document.ChunkCount <= 0 {
		return embeddingIndexStatusNotApplicable
	}
	storedFingerprint := strings.TrimSpace(document.EmbeddingFingerprint)
	if storedFingerprint == "" || expectedFingerprint == "" {
		return embeddingIndexStatusUnverified
	}
	if storedFingerprint != expectedFingerprint {
		return embeddingIndexStatusMismatch
	}
	return embeddingIndexStatusCompatible
}

func (s *AppService) validateEmbeddingCompatibility(req model.ChatCompletionRequest, knowledgeBaseIDs []string) error {
	if len(knowledgeBaseIDs) == 0 {
		return nil
	}
	if s == nil || s.state == nil {
		return fmt.Errorf("app service is unavailable")
	}

	expectedFingerprint := embeddingConfigFingerprint(s.resolveEmbeddingConfig(req), s.qdrantVectorSize())
	documentID := strings.TrimSpace(req.DocumentID)
	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()
	for _, knowledgeBaseID := range knowledgeBaseIDs {
		knowledgeBase, ok := s.state.KnowledgeBases[knowledgeBaseID]
		if !ok {
			return fmt.Errorf("knowledge base not found")
		}
		for _, document := range knowledgeBase.Documents {
			if documentID != "" && document.ID != documentID {
				continue
			}
			switch embeddingIndexCompatibilityStatus(document, expectedFingerprint) {
			case embeddingIndexStatusUnverified:
				return fmt.Errorf("Embedding 索引来源未记录，无法验证当前模型兼容性；请重建索引后再进行语义检索（文档：%q）", document.Name)
			case embeddingIndexStatusMismatch:
				return fmt.Errorf("当前 Embedding 配置与索引不兼容；请重建索引后再进行语义检索（文档：%q）", document.Name)
			}
		}
	}
	return nil
}
