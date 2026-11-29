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

func embeddingIndexConfig(config model.EmbeddingModelConfig, indexBaseURL string) model.EmbeddingModelConfig {
	if !strings.EqualFold(strings.TrimSpace(config.Provider), "ollama") || strings.TrimSpace(indexBaseURL) == "" {
		return config
	}
	indexURL, indexErr := url.Parse(strings.TrimSpace(indexBaseURL))
	connectionURL, connectionErr := url.Parse(strings.TrimSpace(config.BaseURL))
	if indexErr != nil || connectionErr != nil {
		return config
	}
	if (indexURL.Scheme != "http" && indexURL.Scheme != "https") || indexURL.Scheme != connectionURL.Scheme ||
		!strings.EqualFold(indexURL.Hostname(), "host.docker.internal") || indexURL.Port() != connectionURL.Port() ||
		strings.TrimRight(indexURL.EscapedPath(), "/") != strings.TrimRight(connectionURL.EscapedPath(), "/") ||
		indexURL.User != nil || connectionURL.User != nil || indexURL.RawQuery != "" || connectionURL.RawQuery != "" ||
		indexURL.ForceQuery || connectionURL.ForceQuery || indexURL.Fragment != "" || connectionURL.Fragment != "" {
		return config
	}
	switch strings.ToLower(connectionURL.Hostname()) {
	case "localhost", "127.0.0.1":
		config.BaseURL = indexBaseURL
	}
	return config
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
	_, err := s.validatedRetrievalIndex(req, knowledgeBaseIDs)
	return err
}

func (s *AppService) validatedRetrievalIndex(req model.ChatCompletionRequest, knowledgeBaseIDs []string) (retrievalIndexSnapshot, error) {
	if len(knowledgeBaseIDs) == 0 {
		return retrievalIndexSnapshot{}, nil
	}
	if s == nil || s.state == nil {
		return retrievalIndexSnapshot{}, fmt.Errorf("app service is unavailable")
	}

	config := embeddingIndexConfig(s.resolveEmbeddingConfig(req), req.EmbeddingIndexBaseURL)
	expectedFingerprint := embeddingConfigFingerprint(config, s.qdrantVectorSize())
	index := s.readRetrievalIndex(knowledgeBaseIDs, req.DocumentID)
	for _, knowledgeBaseID := range knowledgeBaseIDs {
		documents, ok := index.documents[knowledgeBaseID]
		if !ok {
			return retrievalIndexSnapshot{}, fmt.Errorf("knowledge base not found")
		}
		for _, document := range documents {
			switch embeddingIndexCompatibilityStatus(document, expectedFingerprint) {
			case embeddingIndexStatusUnverified:
				return retrievalIndexSnapshot{}, fmt.Errorf("Embedding 索引来源未记录，无法验证当前模型兼容性；请重建索引后再进行语义检索（文档：%q）", document.Name)
			case embeddingIndexStatusMismatch:
				return retrievalIndexSnapshot{}, fmt.Errorf("当前 Embedding 配置与索引不兼容；请重建索引后再进行语义检索（文档：%q）", document.Name)
			}
		}
	}
	return index, nil
}
