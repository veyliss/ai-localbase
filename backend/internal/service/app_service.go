package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"mime/multipart"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"ai-localbase/internal/model"
	"ai-localbase/internal/util"
)

const (
	ragSearchTopKDocument          = 6
	ragSearchCandidateTopKDocument = 12
	ragSearchTopKKnowledgeBase     = 10
	ragSearchCandidateTopKAllDocs  = 32
	ragMaxChunksPerDocument        = 2

	rerankVectorWeight  = 0.72
	rerankKeywordWeight = 0.28
	mmrLambda           = 0.75

	lowConfidenceTopScoreThreshold = 0.22
	lowConfidenceAvgScoreThreshold = 0.18

	documentDetailRawContentLimit = 20000
	documentDetailChunkLimit      = 30
	documentDetailChunkTextLimit  = 1200
	retrievalDebugContextLimit    = 3000
	retrievalDebugChunkTextLimit  = 1600
	mcpImportJobContentLimit      = 256 * 1024
	maxMultiQuerySearchQueries    = 8
	mcpJobCancelWarning           = "任务取消是 best-effort；如果底层导入已进入注册或索引阶段，文档可能已经完成导入。"
	conversationScopeVersion      = 1
	defaultKnowledgeTemperature   = 0.1
	maxKnowledgeTemperature       = 0.5
	mcpJobStagingLeaseDuration    = 15 * time.Second
	mcpJobStagingLeaseWaitTimeout = 2 * mcpJobLeaseDuration
	mcpJobRecoveryConcurrency     = 4
	mcpBatchDefaultConcurrency    = 3
	mcpBatchMaxConcurrency        = 10
	mcpBatchMaxInputItems         = 256
	mcpBatchMaxInputBytes         = 512 * 1024 * 1024
)

var (
	ErrConversationScopeMismatch      = errors.New("conversation scope mismatch")
	ErrConversationScopeUpgradeNeeded = errors.New("legacy conversation scope is not trusted")
	ErrMCPJobLeaseLost                = errors.New("mcp job lease is no longer owned by this worker")
)

// ValidateBatchIndexInputs applies the same input bound to HTTP, MCP, and
// internal callers before any worker or checkpoint is created.
func ValidateBatchIndexInputs(uploadIDs []string) error {
	if len(uploadIDs) > mcpBatchMaxInputItems {
		return fmt.Errorf("uploadIds exceeds the maximum of %d items", mcpBatchMaxInputItems)
	}
	return nil
}

func ValidateMCPBatchInputBytes(total int64) error {
	if total < 0 {
		return fmt.Errorf("batch input size cannot be negative")
	}
	if total > mcpBatchMaxInputBytes {
		return fmt.Errorf("batch input exceeds the maximum of %s", util.FormatFileSize(mcpBatchMaxInputBytes))
	}
	return nil
}

func mcpBatchInputBytes(items []mcpJobItem) (int64, error) {
	var total int64
	for _, item := range items {
		if item.Size < 0 {
			return 0, fmt.Errorf("staged upload size cannot be negative")
		}
		if item.Size > mcpBatchMaxInputBytes-total {
			return 0, fmt.Errorf("batch input exceeds the maximum of %s", util.FormatFileSize(mcpBatchMaxInputBytes))
		}
		total += item.Size
	}
	if err := ValidateMCPBatchInputBytes(total); err != nil {
		return 0, err
	}
	return total, nil
}

// ValidateMCPBatchConcurrency validates the user-visible batch worker limit.
// Zero means "use the service default"; invalid values are rejected instead
// of being silently clamped, which is important when the value came from a
// durable job descriptor.
func ValidateMCPBatchConcurrency(value int) (int, error) {
	if value == 0 {
		return mcpBatchDefaultConcurrency, nil
	}
	if value < 0 || value > mcpBatchMaxConcurrency {
		return 0, fmt.Errorf("batch concurrency must be between 1 and %d, or 0 for the default", mcpBatchMaxConcurrency)
	}
	return value, nil
}

func normalizeMCPBatchConcurrency(value int) int {
	normalized, err := ValidateMCPBatchConcurrency(value)
	if err != nil {
		return mcpBatchDefaultConcurrency
	}
	return normalized
}

func normalizeServiceContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

type AppService struct {
	state                 *model.AppState
	store                 *AppStateStore
	chatHistory           ChatHistoryStore
	qdrant                *QdrantService
	rag                   *RagService
	indexedContentStore   *IndexedContentStore
	serverConfig          model.ServerConfig
	staging               *UploadStagingService
	stateSaveMu           sync.Mutex
	indexCleanupMu        sync.Mutex
	reranker              SemanticReranker
	queryRewriter         QueryRewriter
	semanticCache         *SemanticCache
	contextCompressor     ContextCompressor
	retrievalOrchestrator *RetrievalOrchestrator
	mcpDangerMu           sync.Mutex
	mcpDangerConfirms     map[string]mcpDangerConfirmationRecord
	mcpDangerRates        map[string][]time.Time
	mcpJobMu              sync.Mutex
	mcpJobs               map[string]model.MCPJob
	mcpJobCancels         map[string]context.CancelFunc
	mcpJobRetries         map[string]mcpJobRetryAction
	mcpJobRetrying        map[string]bool
	mcpJobDescriptors     map[string]mcpJobDescriptor
	mcpJobLeases          map[string]mcpJobLease
	mcpJobStagingLeases   map[string]map[string]mcpStagingLease
	mcpJobStore           *MCPJobStore
	mcpWorkerID           string
	mcpJobLifecycleMu     sync.Mutex
	mcpJobWG              sync.WaitGroup
	mcpJobRecoveryStop    chan struct{}
	mcpJobRecoveryOnce    sync.Once
	mcpJobRecoveryWG      sync.WaitGroup
	mcpJobRecoverySlots   chan struct{}
	mcpJobsShutdown       bool
	mcpJobStatsMu         sync.Mutex
	mcpJobPersistenceFail int64
	mcpJobLastFailureAt   string
	indexReservationMu    sync.Mutex
	indexReservations     map[string]chan struct{}
}

type mcpDangerConfirmationRecord struct {
	Nonce         string
	ToolName      string
	ParamHash     string
	ExpiresAt     time.Time
	OwnerUserID   string
	OwnerAPIKeyID string
}

type mcpJobRetryAction func() (model.MCPJob, error)

type mcpJobLease struct {
	Owner     string
	Attempt   int
	ExpiresAt string
}

type mcpJobLeaseContextKey struct{}

type mcpJobExecution struct {
	JobID string
	Lease mcpJobLease
}

type mcpStagingLease struct {
	Owner      string
	Attempt    int
	JobAttempt int
}

// MCPJobStoreHealth is deliberately limited to operational counters. It does
// not expose the SQLite path, job descriptors, errors containing URLs, or job
// results.
type MCPJobStoreHealth struct {
	Status                 string `json:"status"`
	Writable               bool   `json:"writable"`
	ActiveJobs             int    `json:"activeJobs"`
	RecoveringJobs         int    `json:"recoveringJobs"`
	LeasedJobs             int    `json:"leasedJobs"`
	ExpiredLeaseJobs       int    `json:"expiredLeaseJobs"`
	TerminalJobs           int    `json:"terminalJobs"`
	PersistenceFailures    int64  `json:"persistenceFailures"`
	LastPersistenceFailure string `json:"lastPersistenceFailure,omitempty"`
}

const (
	mcpDangerConfirmationDefaultTTL = 5 * time.Minute
	mcpDangerConfirmationRateWindow = time.Minute
	mcpDangerConfirmationRateLimit  = 10
	mcpJobMaxRetries                = 3
)

// ContextCompressor 上下文压缩器接口
// Compress 将多个 chunks 压缩为简洁的上下文文本
// 保留与 query 最相关的信息，去除冗余
type ContextCompressor interface {
	Compress(ctx context.Context, query string, chunks []RetrievedChunk) (string, error)
}

// LLMContextCompressor 基于 LLM 的上下文压缩器
type LLMContextCompressor struct {
	llmSvc    *LLMService
	maxTokens int
	enabled   bool
	configFn  func() model.ChatModelConfig
}

// NewLLMContextCompressor 创建 LLM 上下文压缩器
func NewLLMContextCompressor(llmSvc *LLMService, maxTokens int) *LLMContextCompressor {
	if maxTokens <= 0 {
		maxTokens = 800
	}
	return &LLMContextCompressor{llmSvc: llmSvc, maxTokens: maxTokens, enabled: true}
}

// SetChatConfigProvider 注入 Chat 配置提供函数
func (c *LLMContextCompressor) SetChatConfigProvider(provider func() model.ChatModelConfig) {
	if c == nil {
		return
	}
	c.configFn = provider
}

// Compress 使用 LLM 压缩上下文
// 只在 chunks 总字符数超过阈值（默认 2000 字符）时才压缩
// prompt："请从以下文档中提取与问题最相关的信息，简洁总结（不超过{maxTokens}个token）。\n问题：{query}\n文档：{chunks}"
func (c *LLMContextCompressor) Compress(ctx context.Context, query string, chunks []RetrievedChunk) (string, error) {
	if c == nil || !c.enabled {
		return "", nil
	}
	if c.llmSvc == nil {
		return "", fmt.Errorf("llm service is nil")
	}
	if chunksTotalChars(chunks) <= 2000 {
		return "", nil
	}
	chunkText := buildChunkText(chunks)
	prompt := fmt.Sprintf("请从以下文档中提取与问题最相关的信息，简洁总结（不超过%d个token）。\n问题：%s\n文档：%s", c.maxTokens, query, chunkText)
	request := model.ChatCompletionRequest{
		Messages: []model.ChatMessage{{Role: "user", Content: prompt}},
	}
	if c.configFn != nil {
		request.Config = c.configFn()
	}
	resp, err := c.llmSvc.Chat(request)
	if err != nil {
		return "", err
	}
	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("empty llm response")
	}
	return strings.TrimSpace(resp.Choices[0].Message.Content), nil
}

func NewAppService(qdrant *QdrantService, store *AppStateStore, chatHistory ChatHistoryStore, serverConfig model.ServerConfig) *AppService {
	return NewAppServiceWithJobStore(qdrant, store, chatHistory, serverConfig, nil)
}

func NewAppServiceWithJobStore(qdrant *QdrantService, store *AppStateStore, chatHistory ChatHistoryStore, serverConfig model.ServerConfig, jobStore *MCPJobStore) *AppService {
	stagingDir := strings.TrimSpace(serverConfig.StagingDir)
	if stagingDir == "" && strings.TrimSpace(serverConfig.UploadDir) != "" {
		stagingDir = filepath.Join(filepath.Dir(serverConfig.UploadDir), "staging")
	}
	indexedContentDir := strings.TrimSpace(serverConfig.IndexedContentDir)
	if indexedContentDir == "" && strings.TrimSpace(serverConfig.UploadDir) != "" {
		indexedContentDir = filepath.Join(filepath.Dir(serverConfig.UploadDir), "indexed-content")
	}
	if indexedContentDir == "" && strings.TrimSpace(serverConfig.StateFile) != "" {
		indexedContentDir = filepath.Join(filepath.Dir(serverConfig.StateFile), "indexed-content")
	}
	service := &AppService{
		state:               defaultAppState(serverConfig),
		store:               store,
		chatHistory:         chatHistory,
		qdrant:              qdrant,
		rag:                 NewRagService(),
		indexedContentStore: NewIndexedContentStore(indexedContentDir),
		serverConfig:        serverConfig,
		staging:             NewUploadStagingService(stagingDir, 30*time.Minute),
		mcpDangerConfirms:   map[string]mcpDangerConfirmationRecord{},
		mcpDangerRates:      map[string][]time.Time{},
		mcpJobs:             map[string]model.MCPJob{},
		mcpJobCancels:       map[string]context.CancelFunc{},
		mcpJobRetries:       map[string]mcpJobRetryAction{},
		mcpJobRetrying:      map[string]bool{},
		mcpJobDescriptors:   map[string]mcpJobDescriptor{},
		mcpJobLeases:        map[string]mcpJobLease{},
		mcpJobStagingLeases: map[string]map[string]mcpStagingLease{},
		mcpJobStore:         jobStore,
		mcpWorkerID:         util.NextID("mcp-worker"),
		mcpJobRecoveryStop:  make(chan struct{}),
		mcpJobRecoverySlots: make(chan struct{}, mcpJobRecoveryConcurrency),
		indexReservations:   map[string]chan struct{}{},
	}
	service.retrievalOrchestrator = NewRetrievalOrchestrator(service)
	service.rag.SetQdrantService(qdrant)
	if service.staging != nil {
		if err := service.staging.ManifestLoadError(); err != nil {
			log.Printf("failed to load upload staging manifest: %v", err)
		}
	}

	service.reranker = NewEmbeddingReranker(service.rag)
	if embeddingReranker, ok := service.reranker.(*EmbeddingReranker); ok {
		embeddingReranker.SetEmbeddingConfigProvider(service.currentEmbeddingConfig)
		embeddingReranker.SetVectorSizeProvider(service.qdrantVectorSize)
	}

	if serverConfig.EnableSemanticCache {
		service.semanticCache = NewSemanticCache(0, 0, 0)
	}

	llmService := NewLLMService()
	service.SetQueryRewriter(NewLLMQueryRewriter(llmService, 3))
	if serverConfig.EnableContextCompression {
		service.SetContextCompressor(NewLLMContextCompressor(llmService, 800))
	}

	if store != nil {
		if loadedState, err := store.Load(); err != nil {
			log.Printf("failed to load app state: %v", err)
		} else if loadedState != nil {
			service.state = &model.AppState{
				Config:            loadedState.Config,
				KnowledgeBases:    loadedState.KnowledgeBases,
				EvalDatasets:      loadedState.EvalDatasets,
				EvalRuns:          loadedState.EvalRuns,
				IndexCleanupTasks: cloneIndexCleanupTasks(loadedState.IndexCleanupTasks),
				Auth:              loadedState.Auth,
			}
			if service.state.KnowledgeBases == nil {
				service.state.KnowledgeBases = map[string]model.KnowledgeBase{}
			}
			if service.state.EvalDatasets == nil {
				service.state.EvalDatasets = map[string]model.EvalDataset{}
			}
			if service.state.EvalRuns == nil {
				service.state.EvalRuns = map[string]model.RunEvalDatasetResponse{}
			}
			ensureAuthState(&service.state.Auth)
		}
	}

	if len(service.state.KnowledgeBases) == 0 {
		defaultState := defaultAppState(serverConfig)
		service.state.KnowledgeBases = defaultState.KnowledgeBases
		if service.state.Config.Chat.Provider == "" {
			service.state.Config = defaultState.Config
		}
		if service.state.EvalDatasets == nil {
			service.state.EvalDatasets = map[string]model.EvalDataset{}
		}
		if service.state.EvalRuns == nil {
			service.state.EvalRuns = map[string]model.RunEvalDatasetResponse{}
		}
	}
	ensureAuthState(&service.state.Auth)
	service.state.Config.MCP.Enabled = serverConfig.EnableMCP
	service.state.Config.MCP.BasePath = defaultMCPBasePath(service.state.Config.MCP.BasePath)
	service.state.Config.MCP.LegacyTokenEnabled = serverConfig.EnableMCPLegacyToken
	if strings.TrimSpace(service.state.Config.MCP.Token) == "" {
		service.state.Config.MCP.Token = generateMCPToken()
	}
	service.state.Config.Retrieval = normalizeRetrievalConfig(service.state.Config.Retrieval, serverConfig)

	for kbID := range service.state.KnowledgeBases {
		if err := service.ensureKnowledgeBaseCollection(kbID); err != nil {
			log.Printf("failed to ensure qdrant collection for knowledge base %s: %v", kbID, err)
		}
	}
	if err := service.saveState(); err != nil {
		log.Printf("failed to persist app state during startup: %v", err)
	}
	service.restoreMCPJobs()

	return service
}

func (s *AppService) saveState() error {
	if s == nil || s.store == nil {
		return nil
	}

	s.stateSaveMu.Lock()
	defer s.stateSaveMu.Unlock()

	s.state.Mu.RLock()
	state := persistentAppState{
		Config:            s.state.Config,
		KnowledgeBases:    cloneKnowledgeBases(s.state.KnowledgeBases),
		EvalDatasets:      cloneEvalDatasets(s.state.EvalDatasets),
		EvalRuns:          cloneEvalRuns(s.state.EvalRuns),
		IndexCleanupTasks: cloneIndexCleanupTasks(s.state.IndexCleanupTasks),
		Auth:              cloneAuthState(s.state.Auth),
	}
	s.state.Mu.RUnlock()

	return s.store.Save(state)
}

func cloneKnowledgeBases(source map[string]model.KnowledgeBase) map[string]model.KnowledgeBase {
	if source == nil {
		return map[string]model.KnowledgeBase{}
	}

	cloned := make(map[string]model.KnowledgeBase, len(source))
	for id, kb := range source {
		documents := make([]model.Document, len(kb.Documents))
		copy(documents, kb.Documents)
		kb.Documents = documents
		kb.Tags = append([]string(nil), kb.Tags...)
		kb.IndexHistory = append([]model.IndexRunRecord(nil), kb.IndexHistory...)
		cloned[id] = kb
	}

	return cloned
}

func cloneEvalDatasets(source map[string]model.EvalDataset) map[string]model.EvalDataset {
	if source == nil {
		return map[string]model.EvalDataset{}
	}

	cloned := make(map[string]model.EvalDataset, len(source))
	for id, dataset := range source {
		dataset.Items = cloneEvalGroundTruthCases(dataset.Items)
		cloned[id] = dataset
	}
	return cloned
}

func cloneEvalRuns(source map[string]model.RunEvalDatasetResponse) map[string]model.RunEvalDatasetResponse {
	if source == nil {
		return map[string]model.RunEvalDatasetResponse{}
	}

	cloned := make(map[string]model.RunEvalDatasetResponse, len(source))
	for id, run := range source {
		run.Cases = cloneEvalRunCaseResults(run.Cases)
		cloned[id] = run
	}
	return cloned
}

func ensureAuthState(state *model.AuthState) {
	if state == nil {
		return
	}
	if state.Users == nil {
		state.Users = map[string]model.AuthUser{}
	}
	if state.Sessions == nil {
		state.Sessions = map[string]model.AuthSession{}
	}
	if state.APIKeys == nil {
		state.APIKeys = map[string]model.APIKey{}
	}
	if state.AppliedPasswordResetTokens == nil {
		state.AppliedPasswordResetTokens = []string{}
	}
	if state.SecurityEvents == nil {
		state.SecurityEvents = []model.SecurityEvent{}
	}
}

func hasAuthUser(state model.AuthState) bool {
	return len(state.Users) > 0
}

func cloneAuthState(source model.AuthState) model.AuthState {
	cloned := model.AuthState{
		Users:    make(map[string]model.AuthUser, len(source.Users)),
		Sessions: make(map[string]model.AuthSession, len(source.Sessions)),
		APIKeys:  make(map[string]model.APIKey, len(source.APIKeys)),
		AppliedPasswordResetTokens: append(
			[]string(nil),
			source.AppliedPasswordResetTokens...,
		),
		SecurityEvents: append([]model.SecurityEvent(nil), source.SecurityEvents...),
	}
	for id, user := range source.Users {
		cloned.Users[id] = user
	}
	for id, session := range source.Sessions {
		cloned.Sessions[id] = session
	}
	for id, apiKey := range source.APIKeys {
		apiKey.Scopes = append([]string(nil), apiKey.Scopes...)
		cloned.APIKeys[id] = apiKey
	}
	return cloned
}

func cloneEvalRunCaseResults(source []model.EvalRunCaseResult) []model.EvalRunCaseResult {
	if source == nil {
		return nil
	}
	cloned := make([]model.EvalRunCaseResult, len(source))
	for index, item := range source {
		item.Retrieved = append([]model.RetrievalDebugChunk(nil), item.Retrieved...)
		cloned[index] = item
	}
	return cloned
}

func defaultAppState(serverConfig model.ServerConfig) *model.AppState {
	now := time.Now().UTC().Format(time.RFC3339)
	kbID := util.NextID("kb")
	ollamaBaseURL := serverConfig.OllamaBaseURL
	if ollamaBaseURL == "" {
		ollamaBaseURL = "http://localhost:11434"
	}
	return &model.AppState{
		Config: model.AppConfig{
			Chat: model.ChatConfig{
				Provider:             "ollama",
				BaseURL:              ollamaBaseURL,
				Model:                "qwen3.5:0.8b",
				APIKey:               "",
				APIKeyConfigured:     false,
				Temperature:          0.7,
				KnowledgeTemperature: defaultKnowledgeTemperature,
				ContextMessageLimit:  12,
			},
			Embedding: model.EmbeddingConfig{
				Provider:         "ollama",
				BaseURL:          ollamaBaseURL,
				Model:            "nomic-embed-text",
				APIKey:           "",
				APIKeyConfigured: false,
			},
			MCP: model.MCPConfig{
				Enabled:            serverConfig.EnableMCP,
				BasePath:           defaultMCPBasePath(serverConfig.MCPBasePath),
				Token:              generateMCPToken(),
				TokenConfigured:    true,
				LegacyTokenEnabled: serverConfig.EnableMCPLegacyToken,
			},
			Retrieval: defaultRetrievalConfig(serverConfig),
		},
		KnowledgeBases: map[string]model.KnowledgeBase{
			kbID: {
				ID:                  kbID,
				Name:                "默认知识库",
				Description:         "用于存放本地上传文档的默认知识库",
				Documents:           []model.Document{},
				CreatedAt:           now,
				UpdatedAt:           now,
				CurrentIndexVersion: currentIndexVersion,
			},
		},
		EvalDatasets: map[string]model.EvalDataset{},
		EvalRuns:     map[string]model.RunEvalDatasetResponse{},
		Auth: model.AuthState{
			Users:          map[string]model.AuthUser{},
			Sessions:       map[string]model.AuthSession{},
			APIKeys:        map[string]model.APIKey{},
			SecurityEvents: []model.SecurityEvent{},
		},
	}
}

func (s *AppService) GetHealthConfigMap(serverConfig model.ServerConfig) map[string]string {
	s.state.Mu.RLock()
	kbCount := len(s.state.KnowledgeBases)
	setupRequired := serverConfig.EnableAuth && !hasAuthUser(s.state.Auth)
	s.state.Mu.RUnlock()

	qdrantStatus := "disabled"
	if s.qdrant != nil && s.qdrant.IsEnabled() {
		qdrantStatus = "enabled"
	}
	jobHealth := s.GetMCPJobStoreHealth()

	return map[string]string{
		"auth_enabled":                 fmt.Sprintf("%t", serverConfig.EnableAuth),
		"auth_setup_required":          fmt.Sprintf("%t", setupRequired),
		"knowledge_bases":              fmt.Sprintf("%d", kbCount),
		"qdrant_status":                qdrantStatus,
		"mcp_job_store_status":         fmt.Sprintf("%s", jobHealth.Status),
		"mcp_job_store_writable":       fmt.Sprintf("%t", jobHealth.Writable),
		"mcp_jobs_active":              fmt.Sprintf("%d", jobHealth.ActiveJobs),
		"mcp_jobs_recovering":          fmt.Sprintf("%d", jobHealth.RecoveringJobs),
		"mcp_jobs_leased":              fmt.Sprintf("%d", jobHealth.LeasedJobs),
		"mcp_jobs_expired_leases":      fmt.Sprintf("%d", jobHealth.ExpiredLeaseJobs),
		"mcp_job_persistence_failures": fmt.Sprintf("%d", jobHealth.PersistenceFailures),
	}
}

func (s *AppService) GetMCPJobStoreHealth() MCPJobStoreHealth {
	health := MCPJobStoreHealth{Status: "memory_only"}
	if s == nil {
		health.Status = "unavailable"
		return health
	}
	s.mcpJobStatsMu.Lock()
	health.PersistenceFailures = s.mcpJobPersistenceFail
	health.LastPersistenceFailure = s.mcpJobLastFailureAt
	s.mcpJobStatsMu.Unlock()
	if s.mcpJobStore == nil {
		return health
	}
	stats, err := s.mcpJobStore.Stats()
	if err != nil {
		health.Status = "error"
		return health
	}
	health.Status = "ok"
	health.Writable = stats.Writable
	health.ActiveJobs = stats.ActiveJobs
	health.RecoveringJobs = stats.RecoveringJobs
	health.LeasedJobs = stats.LeasedJobs
	health.ExpiredLeaseJobs = stats.ExpiredLeaseJobs
	health.TerminalJobs = stats.TerminalJobs
	if health.PersistenceFailures > 0 {
		health.Status = "warning"
	}
	return health
}

// UploadStagingManifestLoadError reports whether durable staged uploads were
// restored successfully. Callers should expose only the readiness state, not
// the underlying path or parser error.
func (s *AppService) UploadStagingManifestLoadError() error {
	if s == nil {
		return fmt.Errorf("app service is nil")
	}
	if s.staging == nil {
		return fmt.Errorf("upload staging service is not configured")
	}
	return s.staging.ManifestHealth()
}

func (s *AppService) recordMCPJobPersistenceFailure() {
	if s == nil {
		return
	}
	s.mcpJobStatsMu.Lock()
	s.mcpJobPersistenceFail++
	s.mcpJobLastFailureAt = util.NowRFC3339()
	s.mcpJobStatsMu.Unlock()
}

func (s *AppService) GetConfig() model.AppConfig {
	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()

	cfg := s.state.Config
	if cfg.Chat.ContextMessageLimit <= 0 {
		cfg.Chat.ContextMessageLimit = 12
	}
	cfg.Chat.KnowledgeTemperature = normalizeKnowledgeTemperature(cfg.Chat.KnowledgeTemperature)
	cfg.Chat.APIKeyConfigured = strings.TrimSpace(cfg.Chat.APIKey) != ""
	cfg.Embedding.APIKeyConfigured = strings.TrimSpace(cfg.Embedding.APIKey) != ""
	cfg.MCP.BasePath = defaultMCPBasePath(cfg.MCP.BasePath)
	if strings.TrimSpace(cfg.MCP.Token) == "" {
		cfg.MCP.Token = generateMCPToken()
	}
	cfg.MCP.TokenConfigured = strings.TrimSpace(cfg.MCP.Token) != ""
	cfg.MCP.LegacyTokenEnabled = s.serverConfig.EnableMCPLegacyToken
	cfg.Retrieval = normalizeRetrievalConfig(cfg.Retrieval, s.serverConfig)
	return cfg
}

func (s *AppService) GetPublicConfig() model.AppConfig {
	cfg := redactAppConfigSecrets(s.GetConfig())
	cfg.MCP.DeploymentWarnings = s.AuthDeploymentWarnings()
	cfg.MCP.RecommendedAuthMode = "api_key_scopes"
	cfg.MCP.DangerConfirmationMode = "confirm_nonce"
	return cfg
}

func redactAppConfigSecrets(cfg model.AppConfig) model.AppConfig {
	cfg.Chat.APIKeyConfigured = strings.TrimSpace(cfg.Chat.APIKey) != ""
	cfg.Chat.APIKey = ""
	cfg.Embedding.APIKeyConfigured = strings.TrimSpace(cfg.Embedding.APIKey) != ""
	cfg.Embedding.APIKey = ""
	cfg.MCP.TokenConfigured = strings.TrimSpace(cfg.MCP.Token) != ""
	cfg.MCP.Token = ""
	return cfg
}

func (s *AppService) AuthDeploymentWarnings() []string {
	if s == nil {
		return nil
	}
	warnings := []string{}
	setupRequired := false
	if s.serverConfig.EnableAuth {
		if s.state == nil {
			setupRequired = true
		} else {
			s.state.Mu.RLock()
			setupRequired = !hasAuthUser(s.state.Auth)
			s.state.Mu.RUnlock()
		}
	}
	if setupRequired && strings.TrimSpace(s.serverConfig.AuthPassword) == "" && strings.TrimSpace(s.serverConfig.AuthSetupToken) == "" {
		warnings = append(warnings, "未配置 AUTH_PASSWORD 或 AUTH_SETUP_TOKEN，首次初始化仅允许本机回环地址完成")
	}
	if s.serverConfig.EnableMCPLegacyToken {
		warnings = append(warnings, "ENABLE_MCP_LEGACY_TOKEN 已开启，仅建议迁移旧客户端时临时使用")
	}
	return warnings
}

func (s *AppService) StageUpload(file *multipart.FileHeader, source string) (model.StagedUpload, error) {
	return s.StageUploadAs(file, source, AuthPrincipal{})
}

func (s *AppService) StageUploadAs(file *multipart.FileHeader, source string, owner AuthPrincipal) (model.StagedUpload, error) {
	if s == nil || s.staging == nil {
		return model.StagedUpload{}, fmt.Errorf("upload staging service is not configured")
	}
	return s.staging.StageMultipartFileAs(file, source, owner)
}

func (s *AppService) StageInlineUpload(fileName string, content []byte, source string) (model.StagedUpload, error) {
	return s.StageInlineUploadAs(fileName, content, source, AuthPrincipal{})
}

func (s *AppService) StageInlineUploadAs(fileName string, content []byte, source string, owner AuthPrincipal) (model.StagedUpload, error) {
	if s == nil || s.staging == nil {
		return model.StagedUpload{}, fmt.Errorf("upload staging service is not configured")
	}
	return s.staging.StageBytesAs(fileName, content, source, owner)
}

func (s *AppService) CleanupUploadStaging() error {
	if s == nil || s.staging == nil {
		return fmt.Errorf("upload staging service is not configured")
	}
	return s.staging.CleanupExpired()
}

func (s *AppService) PruneMCPJobs() (int, error) {
	if s == nil || s.mcpJobStore == nil {
		return 0, nil
	}
	deleted, err := s.mcpJobStore.PruneWithCount(mcpJobStoreDefaultKeep)
	if err != nil {
		s.recordMCPJobPersistenceFailure()
		return 0, err
	}
	return deleted, nil
}

func (s *AppService) RegisterStagedUpload(uploadID, knowledgeBaseID, fileName string) (model.Document, error) {
	return s.RegisterStagedUploadAs(context.Background(), uploadID, knowledgeBaseID, fileName, AuthPrincipal{})
}

func (s *AppService) RegisterStagedUploadAs(ctx context.Context, uploadID, knowledgeBaseID, fileName string, owner AuthPrincipal) (model.Document, error) {
	return s.registerStagedUploadAs(ctx, uploadID, knowledgeBaseID, fileName, owner, util.NextID("staging-worker"), "")
}

func (s *AppService) registerStagedUploadAs(ctx context.Context, uploadID, knowledgeBaseID, fileName string, owner AuthPrincipal, leaseOwner, expectedChecksum string) (model.Document, error) {
	return s.registerStagedUploadAsForJob(ctx, uploadID, knowledgeBaseID, fileName, owner, "", leaseOwner, expectedChecksum)
}

func (s *AppService) registerStagedUploadAsForJob(ctx context.Context, uploadID, knowledgeBaseID, fileName string, owner AuthPrincipal, jobID, leaseOwner, expectedChecksum string) (model.Document, error) {
	lease, enforceLease := mcpJobLeaseFromContext(ctx)
	if !enforceLease && strings.TrimSpace(jobID) != "" {
		lease, enforceLease = s.currentMCPJobLease(jobID)
	}
	return s.registerStagedUploadAsForJobWithLease(ctx, uploadID, knowledgeBaseID, fileName, owner, jobID, leaseOwner, expectedChecksum, lease, enforceLease)
}

func (s *AppService) registerStagedUploadAsForJobWithLease(ctx context.Context, uploadID, knowledgeBaseID, fileName string, owner AuthPrincipal, jobID, leaseOwner, expectedChecksum string, lease mcpJobLease, enforceLease bool) (model.Document, error) {
	if s == nil || s.staging == nil {
		return model.Document{}, fmt.Errorf("upload staging service is not configured")
	}
	ctx = normalizeServiceContext(ctx)
	if err := ctx.Err(); err != nil {
		return model.Document{}, err
	}
	resolvedKnowledgeBaseID, err := s.ResolveKnowledgeBaseID(knowledgeBaseID)
	if err != nil {
		return model.Document{}, err
	}
	if enforceLease {
		if err := s.ensureMCPJobLease(jobID, lease); err != nil {
			return model.Document{}, err
		}
		if strings.TrimSpace(leaseOwner) == "" {
			leaseOwner = s.mcpStagingLeaseOwnerForLease(jobID, lease)
		}
	}
	leaseDuration := defaultStagedProcessingLease
	if strings.TrimSpace(jobID) != "" {
		// A staged source should become reclaimable before the parent job's lease.
		// The retry loop below also handles uploads claimed just before a crash.
		leaseDuration = mcpJobStagingLeaseDuration
	}
	staged, err := s.claimMCPStagedUpload(ctx, uploadID, owner, leaseOwner, leaseDuration)
	if err != nil {
		return model.Document{}, err
	}
	stagingAttempt := staged.ProcessingAttempt
	if strings.TrimSpace(jobID) != "" {
		s.trackMCPStagingLeaseForJob(jobID, staged.ID, leaseOwner, stagingAttempt, lease.Attempt)
		defer s.forgetMCPStagingLeaseForJob(jobID, staged.ID, leaseOwner, stagingAttempt, lease.Attempt)
	}
	if enforceLease {
		if err := s.ensureMCPJobLease(jobID, lease); err != nil {
			_ = s.staging.ReleaseWithLeaseAttempt(staged.ID, leaseOwner, stagingAttempt)
			return model.Document{}, err
		}
	}
	if expected := strings.ToLower(strings.TrimSpace(expectedChecksum)); expected != "" && !strings.EqualFold(strings.TrimSpace(staged.SHA256), expected) {
		_ = s.staging.ReleaseWithLeaseAttempt(staged.ID, leaseOwner, stagingAttempt)
		return model.Document{}, fmt.Errorf("staged upload checksum metadata mismatch")
	}
	if err := ctx.Err(); err != nil {
		_ = s.staging.ReleaseWithLeaseAttempt(staged.ID, leaseOwner, stagingAttempt)
		return model.Document{}, err
	}
	if existing, found, findErr := s.findDocumentByChecksum(resolvedKnowledgeBaseID, staged.SHA256); findErr != nil {
		_ = s.staging.ReleaseWithLeaseAttempt(staged.ID, leaseOwner, stagingAttempt)
		return model.Document{}, findErr
	} else if found && isIndexedDocumentStatus(existing.Status) {
		if err := s.staging.MarkConsumedWithLeaseAttempt(staged.ID, leaseOwner, stagingAttempt); err != nil {
			log.Printf("failed to mark already indexed staged upload consumed: %v", err)
		} else {
			s.forgetMCPStagingLeaseForJob(jobID, staged.ID, leaseOwner, stagingAttempt, lease.Attempt)
			if err := s.staging.Delete(uploadID); err != nil {
				log.Printf("failed to remove already indexed staged upload: %v", err)
			}
		}
		return existing, nil
	}
	permanentPath, err := s.staging.CopyToWithLeaseAttempt(staged.ID, s.serverConfig.UploadDir, leaseOwner, stagingAttempt)
	if err != nil {
		_ = s.staging.ReleaseWithLeaseAttempt(staged.ID, leaseOwner, stagingAttempt)
		return model.Document{}, err
	}
	documentName := staged.FileName
	if strings.TrimSpace(fileName) != "" {
		var normalizeErr error
		documentName, normalizeErr = util.NormalizeFilename(fileName)
		if normalizeErr != nil {
			_ = os.Remove(permanentPath)
			_ = s.staging.ReleaseWithLeaseAttempt(staged.ID, leaseOwner, stagingAttempt)
			return model.Document{}, normalizeErr
		}
	}
	document := model.Document{
		ID:              util.NextID("doc"),
		KnowledgeBaseID: resolvedKnowledgeBaseID,
		Name:            documentName,
		Size:            staged.Size,
		SizeLabel:       staged.SizeLabel,
		UploadedAt:      util.NowRFC3339(),
		Status:          "processing",
		Source:          staged.Source,
		Version:         1,
		Checksum:        staged.SHA256,
		Path:            permanentPath,
		ContentPreview:  util.ExtractContentPreviewWithContext(ctx, permanentPath),
	}
	if err := ctx.Err(); err != nil {
		_ = os.Remove(permanentPath)
		_ = s.staging.ReleaseWithLeaseAttempt(staged.ID, leaseOwner, stagingAttempt)
		return model.Document{}, err
	}
	if enforceLease {
		if err := s.ensureMCPJobLease(jobID, lease); err != nil {
			_ = os.Remove(permanentPath)
			_ = s.staging.ReleaseWithLeaseAttempt(staged.ID, leaseOwner, stagingAttempt)
			return model.Document{}, err
		}
	}
	uploaded, err := s.IndexDocumentWithContext(ctx, document)
	if err != nil {
		var duplicateErr *DuplicateDocumentError
		if errors.As(err, &duplicateErr) && isIndexedDocumentStatus(duplicateErr.Existing.Status) && batchDocumentMatchesChecksum(duplicateErr.Existing, staged.SHA256) {
			if markErr := s.staging.MarkConsumedWithLeaseAttempt(uploadID, leaseOwner, stagingAttempt); markErr != nil {
				log.Printf("failed to mark duplicate staged upload consumed: %v", markErr)
			} else {
				s.forgetMCPStagingLeaseForJob(jobID, staged.ID, leaseOwner, stagingAttempt, lease.Attempt)
				if deleteErr := s.staging.Delete(uploadID); deleteErr != nil {
					log.Printf("failed to remove duplicate staged upload: %v", deleteErr)
				}
			}
			_ = os.Remove(permanentPath)
			return duplicateErr.Existing, nil
		}
		_ = os.Remove(permanentPath)
		_ = s.staging.ReleaseWithLeaseAttempt(staged.ID, leaseOwner, stagingAttempt)
		return model.Document{}, err
	}
	if enforceLease {
		if err := s.ensureMCPJobLease(jobID, lease); err != nil {
			return model.Document{}, err
		}
	}
	if err := s.staging.MarkConsumedWithLeaseAttempt(uploadID, leaseOwner, stagingAttempt); err != nil {
		log.Printf("failed to mark staged upload consumed: %v", err)
	} else {
		s.forgetMCPStagingLeaseForJob(jobID, staged.ID, leaseOwner, stagingAttempt, lease.Attempt)
		if err := s.staging.Delete(uploadID); err != nil {
			log.Printf("failed to remove consumed staged upload: %v", err)
		}
	}
	return uploaded, nil
}

func defaultMCPBasePath(basePath string) string {
	trimmed := strings.TrimSpace(basePath)
	if trimmed == "" {
		return "/mcp"
	}
	if !strings.HasPrefix(trimmed, "/") {
		return "/" + trimmed
	}
	return trimmed
}

func defaultRetrievalConfig(serverConfig model.ServerConfig) model.RetrievalConfig {
	return normalizeRetrievalConfig(model.RetrievalConfig{}, serverConfig)
}

func normalizeRetrievalConfig(cfg model.RetrievalConfig, serverConfig model.ServerConfig) model.RetrievalConfig {
	emptyConfig := strings.TrimSpace(cfg.DefaultSearchMode) == "" &&
		!cfg.HybridSearchEnabled &&
		strings.TrimSpace(cfg.RerankStrategy) == "" &&
		!cfg.EnableQueryRewrite &&
		cfg.QueryRewriteMaxVariants == 0 &&
		cfg.TopKDocument == 0 &&
		cfg.CandidateTopKDocument == 0 &&
		cfg.TopKKnowledgeBase == 0 &&
		cfg.CandidateTopKAllDocs == 0 &&
		cfg.MaxChunksPerDocument == 0 &&
		cfg.MaxContextChars == 0 &&
		!cfg.EnableLowConfidenceBoost
	mode := normalizeRetrievalMode(cfg.DefaultSearchMode)
	if mode == "auto" {
		mode = "dense"
		if serverConfig.EnableHybridSearch {
			mode = "hybrid"
		}
	}
	rerankStrategy := normalizeRerankStrategy(cfg.RerankStrategy)
	if rerankStrategy == "" {
		rerankStrategy = "keyword"
		if serverConfig.EnableSemanticReranker {
			rerankStrategy = "semantic"
		}
	}
	queryRewriteMaxVariants := cfg.QueryRewriteMaxVariants
	if queryRewriteMaxVariants <= 0 {
		queryRewriteMaxVariants = 3
	}
	topKDocument := cfg.TopKDocument
	if topKDocument <= 0 {
		topKDocument = serverConfig.RetrievalTopKDocument
	}
	if topKDocument <= 0 {
		topKDocument = ragSearchTopKDocument
	}
	candidateTopKDocument := cfg.CandidateTopKDocument
	if candidateTopKDocument <= 0 {
		candidateTopKDocument = serverConfig.RetrievalCandidateTopKDocument
	}
	if candidateTopKDocument <= 0 {
		candidateTopKDocument = ragSearchCandidateTopKDocument
	}
	topKKnowledgeBase := cfg.TopKKnowledgeBase
	if topKKnowledgeBase <= 0 {
		topKKnowledgeBase = serverConfig.RetrievalTopKKnowledgeBase
	}
	if topKKnowledgeBase <= 0 {
		topKKnowledgeBase = ragSearchTopKKnowledgeBase
	}
	candidateTopKAllDocs := cfg.CandidateTopKAllDocs
	if candidateTopKAllDocs <= 0 {
		candidateTopKAllDocs = serverConfig.RetrievalCandidateTopKAllDocs
	}
	if candidateTopKAllDocs <= 0 {
		candidateTopKAllDocs = ragSearchCandidateTopKAllDocs
	}
	maxChunksPerDocument := cfg.MaxChunksPerDocument
	if maxChunksPerDocument <= 0 {
		maxChunksPerDocument = serverConfig.RetrievalMaxChunksPerDocument
	}
	if maxChunksPerDocument <= 0 {
		maxChunksPerDocument = ragMaxChunksPerDocument
	}
	maxContextChars := cfg.MaxContextChars
	if maxContextChars <= 0 {
		maxContextChars = serverConfig.RetrievalMaxContextChars
	}
	if maxContextChars <= 0 {
		maxContextChars = 2400
	}
	hybridSearchEnabled := cfg.HybridSearchEnabled
	enableLowConfidenceBoost := cfg.EnableLowConfidenceBoost
	enableQueryRewrite := cfg.EnableQueryRewrite
	if emptyConfig {
		hybridSearchEnabled = serverConfig.EnableHybridSearch
		enableLowConfidenceBoost = serverConfig.RetrievalEnableAutoExpand
		enableQueryRewrite = serverConfig.EnableQueryRewrite
	}

	return model.RetrievalConfig{
		DefaultSearchMode:        mode,
		HybridSearchEnabled:      hybridSearchEnabled,
		RerankStrategy:           rerankStrategy,
		EnableQueryRewrite:       enableQueryRewrite,
		QueryRewriteMaxVariants:  minInt(maxInt(queryRewriteMaxVariants, 1), 5),
		TopKDocument:             topKDocument,
		CandidateTopKDocument:    maxInt(candidateTopKDocument, topKDocument),
		TopKKnowledgeBase:        topKKnowledgeBase,
		CandidateTopKAllDocs:     maxInt(candidateTopKAllDocs, topKKnowledgeBase),
		MaxChunksPerDocument:     maxChunksPerDocument,
		MaxContextChars:          maxContextChars,
		EnableLowConfidenceBoost: enableLowConfidenceBoost,
	}
}

func validateRetrievalConfig(cfg model.RetrievalConfig) error {
	if normalizeRerankStrategy(cfg.RerankStrategy) == "" {
		return fmt.Errorf("rerank strategy must be keyword or semantic")
	}
	if cfg.QueryRewriteMaxVariants < 1 || cfg.QueryRewriteMaxVariants > 5 {
		return fmt.Errorf("query rewrite max variants must be between 1 and 5")
	}
	if cfg.TopKDocument < 1 || cfg.TopKDocument > 30 {
		return fmt.Errorf("document topK must be between 1 and 30")
	}
	if cfg.CandidateTopKDocument < cfg.TopKDocument || cfg.CandidateTopKDocument > 80 {
		return fmt.Errorf("document candidate topK must be between document topK and 80")
	}
	if cfg.TopKKnowledgeBase < 1 || cfg.TopKKnowledgeBase > 40 {
		return fmt.Errorf("knowledge base topK must be between 1 and 40")
	}
	if cfg.CandidateTopKAllDocs < cfg.TopKKnowledgeBase || cfg.CandidateTopKAllDocs > 120 {
		return fmt.Errorf("knowledge base candidate topK must be between knowledge base topK and 120")
	}
	if cfg.MaxChunksPerDocument < 1 || cfg.MaxChunksPerDocument > 10 {
		return fmt.Errorf("max chunks per document must be between 1 and 10")
	}
	if cfg.MaxContextChars < 800 || cfg.MaxContextChars > 20000 {
		return fmt.Errorf("max context chars must be between 800 and 20000")
	}
	return nil
}

func generateMCPToken() string {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return util.NextID("mcp")
	}
	return "mcp_" + hex.EncodeToString(buffer)
}

func GenerateCSRFToken() (string, error) {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return "csrf_" + hex.EncodeToString(buffer), nil
}

func (s *AppService) CreateMCPDangerConfirmation(req model.MCPDangerConfirmationRequest) (model.MCPDangerConfirmationResponse, error) {
	return s.CreateMCPDangerConfirmationAs(req, AuthPrincipal{})
}

func (s *AppService) CreateMCPDangerConfirmationAs(req model.MCPDangerConfirmationRequest, owner AuthPrincipal) (model.MCPDangerConfirmationResponse, error) {
	if s == nil {
		return model.MCPDangerConfirmationResponse{}, fmt.Errorf("app service is nil")
	}
	toolName := strings.TrimSpace(req.ToolName)
	if toolName == "" {
		return model.MCPDangerConfirmationResponse{}, fmt.Errorf("toolName is required")
	}
	paramHash := strings.ToLower(strings.TrimSpace(req.ParamHash))
	if paramHash == "" {
		var err error
		paramHash, err = hashMCPDangerArguments(req.Arguments)
		if err != nil {
			return model.MCPDangerConfirmationResponse{}, err
		}
	}
	ttl := mcpDangerConfirmationDefaultTTL
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
		if ttl > mcpDangerConfirmationDefaultTTL {
			ttl = mcpDangerConfirmationDefaultTTL
		}
	}
	nonce := generateMCPConfirmNonce()
	expiresAt := time.Now().UTC().Add(ttl)
	ownerAPIKeyID := strings.TrimSpace(owner.APIKeyID)

	s.mcpDangerMu.Lock()
	if s.mcpDangerConfirms == nil {
		s.mcpDangerConfirms = map[string]mcpDangerConfirmationRecord{}
	}
	now := time.Now().UTC()
	s.pruneExpiredMCPDangerConfirmationsLocked(now)
	if err := s.checkMCPDangerConfirmationRateLocked(mcpDangerPrincipalKey(owner), now); err != nil {
		s.mcpDangerMu.Unlock()
		return model.MCPDangerConfirmationResponse{}, err
	}
	s.mcpDangerConfirms[nonce] = mcpDangerConfirmationRecord{
		Nonce:         nonce,
		ToolName:      toolName,
		ParamHash:     paramHash,
		ExpiresAt:     expiresAt,
		OwnerUserID:   strings.TrimSpace(owner.UserID),
		OwnerAPIKeyID: ownerAPIKeyID,
	}
	s.mcpDangerMu.Unlock()

	return model.MCPDangerConfirmationResponse{
		ConfirmNonce: nonce,
		ExpiresAt:    expiresAt.Format(time.RFC3339),
		ToolName:     toolName,
		ParamHash:    paramHash,
	}, nil
}

func (s *AppService) checkMCPDangerConfirmationRateLocked(principalKey string, now time.Time) error {
	if s.mcpDangerRates == nil {
		s.mcpDangerRates = map[string][]time.Time{}
	}
	cutoff := now.Add(-mcpDangerConfirmationRateWindow)
	for key, attempts := range s.mcpDangerRates {
		active := attempts[:0]
		for _, attempt := range attempts {
			if attempt.After(cutoff) {
				active = append(active, attempt)
			}
		}
		if len(active) == 0 {
			delete(s.mcpDangerRates, key)
			continue
		}
		s.mcpDangerRates[key] = active
	}
	attempts := s.mcpDangerRates[principalKey]
	active := attempts
	if len(active) >= mcpDangerConfirmationRateLimit {
		s.mcpDangerRates[principalKey] = active
		return fmt.Errorf("danger confirmation rate limit exceeded: maximum %d confirmations per minute", mcpDangerConfirmationRateLimit)
	}
	s.mcpDangerRates[principalKey] = append(active, now)
	return nil
}

func mcpDangerPrincipalKey(owner AuthPrincipal) string {
	if apiKeyID := strings.TrimSpace(owner.APIKeyID); apiKeyID != "" {
		return "api-key:" + apiKeyID
	}
	if userID := strings.TrimSpace(owner.UserID); userID != "" {
		return "user:" + userID
	}
	if authType := strings.TrimSpace(owner.AuthType); authType != "" {
		return "auth:" + authType
	}
	return "anonymous"
}

func (s *AppService) ConsumeMCPDangerConfirmation(toolName string, args map[string]any, nonce string) error {
	return s.ConsumeMCPDangerConfirmationAs(toolName, args, nonce, AuthPrincipal{})
}

func (s *AppService) ConsumeMCPDangerConfirmationAs(toolName string, args map[string]any, nonce string, owner AuthPrincipal) error {
	if s == nil {
		return fmt.Errorf("app service is nil")
	}
	toolName = strings.TrimSpace(toolName)
	nonce = strings.TrimSpace(nonce)
	if nonce == "" {
		return fmt.Errorf("dangerous tool requires confirmNonce")
	}
	paramHash, err := hashMCPDangerArguments(args)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	s.mcpDangerMu.Lock()
	defer s.mcpDangerMu.Unlock()
	if s.mcpDangerConfirms == nil {
		s.mcpDangerConfirms = map[string]mcpDangerConfirmationRecord{}
	}
	record, ok := s.mcpDangerConfirms[nonce]
	if !ok {
		return fmt.Errorf("invalid or used danger confirmation nonce")
	}
	delete(s.mcpDangerConfirms, nonce)
	if !record.ExpiresAt.After(now) {
		s.pruneExpiredMCPDangerConfirmationsLocked(now)
		return fmt.Errorf("expired danger confirmation nonce")
	}
	if record.ToolName != toolName || record.ParamHash != paramHash {
		s.pruneExpiredMCPDangerConfirmationsLocked(now)
		return fmt.Errorf("invalid danger confirmation nonce")
	}
	if !mcpDangerOwnerMatches(record, owner) {
		s.pruneExpiredMCPDangerConfirmationsLocked(now)
		return fmt.Errorf("danger confirmation belongs to another principal")
	}
	s.pruneExpiredMCPDangerConfirmationsLocked(now)
	return nil
}

func mcpDangerOwnerMatches(record mcpDangerConfirmationRecord, owner AuthPrincipal) bool {
	if record.OwnerAPIKeyID != "" {
		return strings.TrimSpace(owner.APIKeyID) == record.OwnerAPIKeyID
	}
	if record.OwnerUserID != "" {
		return strings.TrimSpace(owner.UserID) == record.OwnerUserID
	}
	return strings.TrimSpace(owner.AuthType) == ""
}

func (s *AppService) pruneExpiredMCPDangerConfirmationsLocked(now time.Time) {
	for nonce, record := range s.mcpDangerConfirms {
		if !record.ExpiresAt.After(now) {
			delete(s.mcpDangerConfirms, nonce)
		}
	}
}

func generateMCPConfirmNonce() string {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return util.NextID("mcp_confirm")
	}
	return "mcp_confirm_" + hex.EncodeToString(buffer)
}

func hashMCPDangerArguments(args map[string]any) (string, error) {
	// The nonce is a transport-level proof and must not change the hash of the
	// business arguments it confirms.
	arguments := make(map[string]any, len(args))
	for key, value := range args {
		if strings.EqualFold(strings.TrimSpace(key), "confirmNonce") {
			continue
		}
		arguments[key] = value
	}
	sanitized := sanitizeMCPDangerValue(arguments)
	encoded, err := json.Marshal(sanitized)
	if err != nil {
		return "", fmt.Errorf("hash danger confirmation arguments: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func sanitizeMCPDangerValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		cloned := make(map[string]any, len(typed))
		for key, item := range typed {
			if key == "confirmNonce" {
				continue
			}
			cloned[key] = sanitizeMCPDangerValue(item)
		}
		return cloned
	case []any:
		cloned := make([]any, len(typed))
		for index, item := range typed {
			cloned[index] = sanitizeMCPDangerValue(item)
		}
		return cloned
	default:
		return value
	}
}

func (s *AppService) StartBatchIndexJob(knowledgeBaseID string, uploadIDs []string, concurrency int) (model.MCPJob, error) {
	return s.StartBatchIndexJobAs(knowledgeBaseID, uploadIDs, concurrency, AuthPrincipal{})
}

func (s *AppService) StartBatchIndexJobAs(knowledgeBaseID string, uploadIDs []string, concurrency int, owner AuthPrincipal) (model.MCPJob, error) {
	return s.startBatchIndexJobAs(knowledgeBaseID, uploadIDs, concurrency, owner, nil)
}

func (s *AppService) startBatchIndexJobAs(knowledgeBaseID string, uploadIDs []string, concurrency int, owner AuthPrincipal, expectedChecksums map[string]string) (model.MCPJob, error) {
	if s == nil {
		return model.MCPJob{}, fmt.Errorf("app service is nil")
	}
	knowledgeBaseID = strings.TrimSpace(knowledgeBaseID)
	if knowledgeBaseID == "" {
		return model.MCPJob{}, fmt.Errorf("knowledgeBaseId is required")
	}
	if _, err := s.ResolveKnowledgeBaseID(knowledgeBaseID); err != nil {
		return model.MCPJob{}, err
	}
	if len(uploadIDs) == 0 {
		return model.MCPJob{}, fmt.Errorf("uploadIds cannot be empty")
	}
	if err := ValidateBatchIndexInputs(uploadIDs); err != nil {
		return model.MCPJob{}, err
	}
	validatedConcurrency, err := ValidateMCPBatchConcurrency(concurrency)
	if err != nil {
		return model.MCPJob{}, err
	}
	concurrency = validatedConcurrency

	ids := make([]string, 0, len(uploadIDs))
	seenIDs := make(map[string]struct{}, len(uploadIDs))
	for _, uploadID := range uploadIDs {
		trimmedID := strings.TrimSpace(uploadID)
		if trimmedID == "" {
			continue
		}
		if _, exists := seenIDs[trimmedID]; exists {
			continue
		}
		seenIDs[trimmedID] = struct{}{}
		ids = append(ids, trimmedID)
	}
	if len(ids) == 0 {
		return model.MCPJob{}, fmt.Errorf("uploadIds cannot be empty")
	}
	batchItems, err := s.prepareMCPBatchItems(knowledgeBaseID, ids, owner)
	if err != nil {
		return model.MCPJob{}, err
	}
	totalInputBytes, err := mcpBatchInputBytes(batchItems)
	if err != nil {
		return model.MCPJob{}, err
	}
	for _, item := range batchItems {
		if expected := strings.ToLower(strings.TrimSpace(expectedChecksums[item.UploadID])); expected != "" && !strings.EqualFold(expected, item.Checksum) {
			return model.MCPJob{}, fmt.Errorf("staged upload checksum metadata mismatch")
		}
	}

	now := util.NowRFC3339()
	job := model.MCPJob{
		ID:            util.NextID("job"),
		Type:          "batch-index",
		Status:        "queued",
		Progress:      0,
		Summary:       fmt.Sprintf("准备索引 %d 个文档。", len(ids)),
		Retryable:     true,
		Resumable:     true,
		CreatedAt:     now,
		UpdatedAt:     now,
		OwnerUserID:   strings.TrimSpace(owner.UserID),
		OwnerAPIKeyID: strings.TrimSpace(owner.APIKeyID),
	}
	ctx, cancel := context.WithCancel(context.Background())
	retryAction := mcpJobRetryAction(func() (model.MCPJob, error) {
		retryUploadIDs, expectedChecksums := s.retryableMCPBatchUploadIDs(job.ID, ids)
		if len(retryUploadIDs) == 0 {
			return model.MCPJob{}, fmt.Errorf("batch job has no retryable items")
		}
		return s.startBatchIndexJobAs(knowledgeBaseID, retryUploadIDs, concurrency, owner, expectedChecksums)
	})
	descriptor := mcpJobDescriptor{
		Version:         mcpJobDescriptorVersion,
		Type:            "batch-index",
		KnowledgeBaseID: knowledgeBaseID,
		UploadIDs:       append([]string(nil), ids...),
		Concurrency:     concurrency,
		InputBytes:      totalInputBytes,
	}

	if ok, err := s.registerMCPJobWithDescriptorAndItems(job, cancel, retryAction, descriptor, batchItems); !ok {
		cancel()
		if err != nil {
			return model.MCPJob{}, err
		}
		return model.MCPJob{}, fmt.Errorf("mcp jobs are shutting down")
	}

	go func() {
		defer s.mcpJobWG.Done()
		s.runMCPJobWorker(job.ID, ctx, func(workerCtx context.Context) {
			s.runBatchIndexJob(workerCtx, job.ID, knowledgeBaseID, ids, concurrency, owner)
		})
	}()
	return publicMCPJob(job), nil
}

// ValidateBatchIndexInputBytes checks the staged files before the synchronous
// HTTP path starts workers. The asynchronous path performs the same check when
// it creates its durable descriptor.
func (s *AppService) ValidateBatchIndexInputBytes(uploadIDs []string, owner AuthPrincipal) error {
	if err := ValidateBatchIndexInputs(uploadIDs); err != nil {
		return err
	}
	ids := make([]string, 0, len(uploadIDs))
	seen := make(map[string]struct{}, len(uploadIDs))
	for _, uploadID := range uploadIDs {
		trimmedID := strings.TrimSpace(uploadID)
		if trimmedID == "" {
			continue
		}
		if _, exists := seen[trimmedID]; exists {
			continue
		}
		seen[trimmedID] = struct{}{}
		ids = append(ids, trimmedID)
	}
	if len(ids) == 0 {
		return fmt.Errorf("uploadIds cannot be empty")
	}
	items, err := s.prepareMCPBatchItems("", ids, owner)
	if err != nil {
		return err
	}
	_, err = mcpBatchInputBytes(items)
	return err
}

func (s *AppService) prepareMCPBatchItems(knowledgeBaseID string, uploadIDs []string, owner AuthPrincipal) ([]mcpJobItem, error) {
	if s == nil || s.staging == nil {
		return nil, fmt.Errorf("upload staging service is not configured")
	}
	items := make([]mcpJobItem, 0, len(uploadIDs))
	for _, uploadID := range uploadIDs {
		item := mcpJobItem{
			UploadID:  uploadID,
			Status:    mcpJobItemPending,
			Retryable: true,
			Size:      0,
			UpdatedAt: util.NowRFC3339(),
		}
		staged, err := s.staging.GetAs(uploadID, owner)
		if err == nil {
			item.FileName = staged.FileName
			item.Checksum = staged.SHA256
			item.Size = staged.Size
			items = append(items, item)
			continue
		}
		if strings.Contains(strings.ToLower(err.Error()), "not owned") {
			return nil, err
		}
		item.Status = mcpJobItemFailed
		item.ErrorCode, item.Error = PublicIndexFailure(err)
		item.Retryable = false
		items = append(items, item)
	}
	return items, nil
}

func (s *AppService) retryableMCPBatchUploadIDs(jobID string, fallback []string) ([]string, map[string]string) {
	if s == nil || s.mcpJobStore == nil {
		return append([]string(nil), fallback...), nil
	}
	items, err := s.mcpJobStore.ListItems(jobID)
	if err != nil {
		return append([]string(nil), fallback...), nil
	}
	result := make([]string, 0, len(items))
	expectedChecksums := make(map[string]string, len(items))
	for _, item := range items {
		if item.Status == mcpJobItemSucceeded || !item.Retryable {
			continue
		}
		result = append(result, item.UploadID)
		expectedChecksums[item.UploadID] = item.Checksum
	}
	return result, expectedChecksums
}

func (s *AppService) runBatchIndexJob(ctx context.Context, jobID, knowledgeBaseID string, uploadIDs []string, concurrency int, owner AuthPrincipal) {
	s.runBatchIndexJobWithLease(ctx, jobID, knowledgeBaseID, uploadIDs, concurrency, owner, s.mcpJobLeaseForWorker(ctx, jobID))
}

func (s *AppService) runBatchIndexJobWithLease(ctx context.Context, jobID, knowledgeBaseID string, uploadIDs []string, concurrency int, owner AuthPrincipal, lease mcpJobLease) {
	if len(uploadIDs) == 0 {
		s.completeMCPJobWithLease(jobID, lease, "failed", 100, "批量索引任务失败。", nil, "uploadIds cannot be empty")
		return
	}
	if err := ValidateBatchIndexInputs(uploadIDs); err != nil {
		s.completeMCPJobWithLease(jobID, lease, "failed", 100, "批量索引任务失败。", nil, err.Error())
		return
	}
	validatedConcurrency, err := ValidateMCPBatchConcurrency(concurrency)
	if err != nil {
		s.failMCPJobForInvalidDescriptor(jobID, lease, err.Error())
		return
	}
	concurrency = validatedConcurrency
	s.updateMCPJobWithLease(jobID, lease, func(job *model.MCPJob) {
		job.Status = "running"
		job.Progress = 5
		job.Summary = fmt.Sprintf("正在索引 %d 个文档。", len(uploadIDs))
	})

	itemByUploadID, err := s.loadMCPBatchItemsForWorker(jobID, uploadIDs, owner, lease)
	if err != nil {
		s.completeMCPJobWithLease(jobID, lease, "failed", 100, "批量索引任务失败。", nil, err.Error())
		return
	}
	if totalInputBytes, sizeErr := s.mcpBatchInputBytesForWorker(jobID, uploadIDs, itemByUploadID); sizeErr != nil {
		s.failMCPJobForInvalidDescriptor(jobID, lease, sizeErr.Error())
		return
	} else if descriptorBytes, descriptorOK := s.mcpBatchDescriptorInputBytes(jobID); descriptorOK && descriptorBytes != totalInputBytes {
		s.failMCPJobForInvalidDescriptor(jobID, lease, "batch input size metadata mismatch")
		return
	}

	resultsByUploadID := make(map[string]map[string]any, len(uploadIDs))
	pendingUploadIDs := make([]string, 0, len(uploadIDs))
	successful := 0
	completed := 0
	for _, uploadID := range uploadIDs {
		item := itemByUploadID[uploadID]
		if item.Status == mcpJobItemSucceeded {
			if document, found := s.findMCPBatchCompletedDocument(knowledgeBaseID, item); found {
				resultsByUploadID[uploadID] = mcpBatchSuccessResult(uploadID, item, document)
				successful++
				completed++
				continue
			}
			// A stale checkpoint is safe to replay only when the source is still
			// available. The normal registration path will produce a precise
			// source error if it has already expired or been removed.
			item.Status = mcpJobItemPending
			item.DocumentID = ""
			item.Error = ""
			item.ErrorCode = ""
			item.Retryable = true
			itemByUploadID[uploadID] = item
			s.persistMCPBatchItemWithLease(item, lease)
		}
		if item.Status == mcpJobItemFailed && !item.Retryable {
			resultsByUploadID[uploadID] = mcpBatchFailureResult(uploadID, item)
			completed++
			continue
		}
		if item.Status == mcpJobItemCancelled {
			resultsByUploadID[uploadID] = mcpBatchFailureResult(uploadID, item)
			completed++
			continue
		}
		pendingUploadIDs = append(pendingUploadIDs, uploadID)
	}
	s.updateMCPBatchProgressWithLease(jobID, completed, len(uploadIDs), lease)

	type result struct {
		uploadID string
		item     mcpJobItem
		value    map[string]any
		ok       bool
	}
	results := make(chan result, len(pendingUploadIDs))
	var wg sync.WaitGroup
	workerCount := minInt(concurrency, len(pendingUploadIDs))
	work := make(chan string)
	workerCtx, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	for index := 0; index < workerCount; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				var id string
				select {
				case <-workerCtx.Done():
					return
				case nextID, ok := <-work:
					if !ok {
						return
					}
					id = nextID
				}
				item := itemByUploadID[id]
				if workerCtx.Err() != nil {
					item = mcpBatchCancelledItem(item, s.isMCPJobsShuttingDown())
					if item.Status == mcpJobItemCancelled {
						s.persistMCPBatchItemWithLease(item, lease)
					}
					results <- result{uploadID: id, item: item, value: mcpBatchFailureResult(id, item)}
					continue
				}
				if !s.markMCPBatchItemRunningWithLease(item, lease) {
					item.Status = mcpJobItemFailed
					item.ErrorCode = "job_lease_lost"
					item.Error = "任务租约已变更，当前 Worker 未获得写入权限。"
					item.Retryable = true
					results <- result{uploadID: id, item: item, value: mcpBatchFailureResult(id, item)}
					// The durable lease is fenced. Stop dispatching new work, but let
					// the other workers finish their current item and let the
					// aggregator account for every remaining upload.
					stopWorkers()
					continue
				}
				leaseOwner := s.mcpStagingLeaseOwnerForLease(jobID, lease)
				document, err := s.registerStagedUploadAsForJob(workerCtx, id, knowledgeBaseID, "", owner, jobID, leaseOwner, item.Checksum)
				if err != nil {
					var duplicateErr *DuplicateDocumentError
					if errors.As(err, &duplicateErr) {
						if duplicate, found := s.findMCPBatchCompletedDocument(knowledgeBaseID, mcpJobItem{UploadID: id, FileName: item.FileName, Checksum: item.Checksum, DocumentID: duplicateErr.Existing.ID}); found {
							item.Status = mcpJobItemSucceeded
							item.DocumentID = duplicate.ID
							item.Error = ""
							item.ErrorCode = ""
							item.Retryable = false
							s.persistMCPBatchItemWithLease(item, lease)
							results <- result{uploadID: id, item: item, value: mcpBatchSuccessResult(id, item, duplicate), ok: true}
							continue
						}
					}
					// If indexing committed before the process crashed, the staging
					// record may already be gone even though this child checkpoint
					// still says pending/running. Treat the indexed checksum as the
					// durable success marker and avoid replaying the upload.
					if completedDocument, found := s.findMCPBatchCompletedDocument(knowledgeBaseID, item); found {
						item.Status = mcpJobItemSucceeded
						item.DocumentID = completedDocument.ID
						item.FileName = completedDocument.Name
						item.Error = ""
						item.ErrorCode = ""
						item.Retryable = false
						s.persistMCPBatchItemWithLease(item, lease)
						results <- result{uploadID: id, item: item, value: mcpBatchSuccessResult(id, item, completedDocument), ok: true}
						continue
					}
					if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
						item = mcpBatchCancelledItem(item, s.isMCPJobsShuttingDown())
						if item.Status == mcpJobItemCancelled {
							s.persistMCPBatchItemWithLease(item, lease)
						}
						results <- result{uploadID: id, item: item, value: mcpBatchFailureResult(id, item)}
						continue
					}
					item.Status = mcpJobItemFailed
					item.ErrorCode, item.Error = PublicIndexFailure(err)
					item.Retryable = mcpBatchItemRetryable(item.ErrorCode)
					s.persistMCPBatchItemWithLease(item, lease)
					results <- result{uploadID: id, item: item, value: mcpBatchFailureResult(id, item)}
					continue
				}
				item.Status = mcpJobItemSucceeded
				item.DocumentID = document.ID
				item.FileName = document.Name
				item.Error = ""
				item.ErrorCode = ""
				item.Retryable = false
				s.persistMCPBatchItemWithLease(item, lease)
				results <- result{uploadID: id, item: item, value: mcpBatchSuccessResult(id, item, document), ok: true}
			}
		}()
	}
	go func() {
		defer close(work)
		for _, uploadID := range pendingUploadIDs {
			select {
			case work <- uploadID:
			case <-workerCtx.Done():
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(results)
	}()

	for item := range results {
		resultsByUploadID[item.uploadID] = item.value
		if item.ok {
			successful++
		}
		completed++
		s.updateMCPBatchProgressWithLease(jobID, completed, len(uploadIDs), lease)
	}

	items := make([]map[string]any, 0, len(uploadIDs))
	for _, uploadID := range uploadIDs {
		if value, exists := resultsByUploadID[uploadID]; exists {
			items = append(items, value)
			continue
		}
		// This can only happen when cancellation races with worker startup. Keep
		// the aggregate complete and explicit instead of silently dropping a file.
		cancelled := mcpJobItem{UploadID: uploadID, Status: mcpJobItemCancelled, ErrorCode: "cancelled", Error: "任务已取消。", Retryable: false}
		items = append(items, mcpBatchFailureResult(uploadID, cancelled))
		completed++
	}
	failed := len(items) - successful
	resultData := map[string]any{
		"total": len(uploadIDs), "successful": successful, "failed": failed, "results": items,
	}
	if ctx.Err() != nil {
		s.completeMCPJobWithLease(jobID, lease, "cancelled", 0, "批量索引任务已取消。", resultData, "")
		return
	}
	status := "succeeded"
	if failed > 0 {
		status = "failed"
	}
	s.completeMCPJobWithLease(jobID, lease, status, 100, fmt.Sprintf("批量索引完成，成功 %d 个，失败 %d 个。", successful, failed), resultData, "")
}

func (s *AppService) loadMCPBatchItems(jobID string, uploadIDs []string) (map[string]mcpJobItem, error) {
	return s.loadMCPBatchItemsForWorker(jobID, uploadIDs, AuthPrincipal{}, s.mcpJobLeaseForWorker(context.Background(), jobID))
}

func (s *AppService) loadMCPBatchItemsForWorker(jobID string, uploadIDs []string, owner AuthPrincipal, lease mcpJobLease) (map[string]mcpJobItem, error) {
	items := make(map[string]mcpJobItem, len(uploadIDs))
	if s == nil || s.mcpJobStore == nil {
		for _, uploadID := range uploadIDs {
			item := mcpJobItem{JobID: jobID, UploadID: uploadID, Status: mcpJobItemPending, Retryable: true}
			if s != nil && s.staging != nil {
				if staged, stageErr := s.staging.GetAs(uploadID, owner); stageErr == nil {
					item.FileName = staged.FileName
					item.Checksum = staged.SHA256
					item.Size = staged.Size
				}
			}
			items[uploadID] = item
		}
		return items, nil
	}
	persisted, err := s.mcpJobStore.ListItems(jobID)
	if err != nil {
		return nil, err
	}
	for _, item := range persisted {
		if item.Size == 0 && s.staging != nil && item.Status != mcpJobItemFailed && item.Status != mcpJobItemCancelled {
			if staged, stageErr := s.staging.GetAs(item.UploadID, owner); stageErr == nil {
				item.FileName = staged.FileName
				item.Checksum = staged.SHA256
				item.Size = staged.Size
			}
		}
		items[item.UploadID] = item
	}
	missing := make([]mcpJobItem, 0)
	for _, uploadID := range uploadIDs {
		if _, exists := items[uploadID]; !exists {
			item := mcpJobItem{JobID: jobID, UploadID: uploadID, Status: mcpJobItemPending, Retryable: true, UpdatedAt: util.NowRFC3339()}
			if s.staging != nil {
				if staged, stageErr := s.staging.GetAs(uploadID, owner); stageErr == nil {
					item.FileName = staged.FileName
					item.Checksum = staged.SHA256
					item.Size = staged.Size
				} else {
					item.Status = mcpJobItemFailed
					item.ErrorCode, item.Error = PublicIndexFailure(stageErr)
					item.Retryable = mcpBatchItemRetryable(item.ErrorCode)
				}
			}
			items[uploadID] = item
			missing = append(missing, item)
		}
	}
	if len(missing) > 0 && s.mcpJobStore != nil {
		var ensured bool
		if validMCPJobLease(lease) {
			ensured, err = s.mcpJobStore.EnsureItemsForLease(jobID, missing, lease.Owner, lease.Attempt)
		} else {
			err = s.mcpJobStore.EnsureItems(jobID, missing)
		}
		if err != nil {
			return nil, err
		}
		if !ensured {
			return nil, ErrMCPJobLeaseLost
		}
	}
	return items, nil
}

func (s *AppService) mcpBatchInputBytesForWorker(jobID string, uploadIDs []string, items map[string]mcpJobItem) (int64, error) {
	if len(uploadIDs) == 0 {
		return 0, fmt.Errorf("uploadIds cannot be empty")
	}
	batchItems := make([]mcpJobItem, 0, len(uploadIDs))
	for _, uploadID := range uploadIDs {
		item, ok := items[uploadID]
		if !ok {
			return 0, fmt.Errorf("batch item %s is missing", uploadID)
		}
		item.JobID = jobID
		item.UploadID = uploadID
		batchItems = append(batchItems, item)
	}
	return mcpBatchInputBytes(batchItems)
}

func (s *AppService) mcpBatchDescriptorInputBytes(jobID string) (int64, bool) {
	if s == nil {
		return 0, false
	}
	s.mcpJobMu.Lock()
	defer s.mcpJobMu.Unlock()
	descriptor, ok := s.mcpJobDescriptors[strings.TrimSpace(jobID)]
	if !ok || descriptor.Type != "batch-index" || descriptor.InputBytes <= 0 {
		return 0, false
	}
	return descriptor.InputBytes, true
}

func (s *AppService) markMCPBatchItemRunning(item mcpJobItem) bool {
	lease, _ := s.currentMCPJobLease(item.JobID)
	return s.markMCPBatchItemRunningWithLease(item, lease)
}

func (s *AppService) markMCPBatchItemRunningWithLease(item mcpJobItem, lease mcpJobLease) bool {
	item.Status = mcpJobItemRunning
	item.Error = ""
	item.ErrorCode = ""
	item.Retryable = true
	return s.persistMCPBatchItemWithLease(item, lease)
}

func (s *AppService) persistMCPBatchItem(item mcpJobItem) bool {
	lease, _ := s.currentMCPJobLease(item.JobID)
	return s.persistMCPBatchItemWithLease(item, lease)
}

func (s *AppService) persistMCPBatchItemWithLease(item mcpJobItem, lease mcpJobLease) bool {
	if s == nil || s.mcpJobStore == nil {
		return true
	}
	updated, err := s.mcpJobStore.UpdateItem(item, lease.Owner, lease.Attempt)
	if err != nil {
		log.Printf("failed to persist MCP job item %s/%s: %v", item.JobID, item.UploadID, err)
		s.recordMCPJobPersistenceFailure()
		return false
	}
	if !updated {
		log.Printf("MCP job item %s/%s lease is no longer owned by this worker", item.JobID, item.UploadID)
		s.recordMCPJobPersistenceFailure()
	}
	return updated
}

func (s *AppService) updateMCPBatchProgress(jobID string, completed, total int) {
	lease, _ := s.currentMCPJobLease(jobID)
	s.updateMCPBatchProgressWithLease(jobID, completed, total, lease)
}

func (s *AppService) updateMCPBatchProgressWithLease(jobID string, completed, total int, lease mcpJobLease) {
	if total <= 0 {
		return
	}
	if completed < 0 {
		completed = 0
	}
	if completed > total {
		completed = total
	}
	progress := 10 + completed*85/total
	s.updateMCPJobWithLease(jobID, lease, func(job *model.MCPJob) {
		job.Progress = progress
		job.Summary = fmt.Sprintf("已完成 %d/%d 个文档。", completed, total)
	})
}

func (s *AppService) findMCPBatchCompletedDocument(knowledgeBaseID string, item mcpJobItem) (model.Document, bool) {
	if s == nil {
		return model.Document{}, false
	}
	if documentID := strings.TrimSpace(item.DocumentID); documentID != "" {
		if document, found, err := s.findDocumentByID(knowledgeBaseID, documentID); err == nil && found {
			document = enrichDocumentGovernance(document)
			if batchDocumentMatchesChecksum(document, item.Checksum) && isIndexedDocumentStatus(document.Status) {
				return document, true
			}
		}
	}
	if checksum := strings.TrimSpace(item.Checksum); checksum != "" {
		if document, found, err := s.findDocumentByChecksum(knowledgeBaseID, checksum); err == nil && found && isIndexedDocumentStatus(document.Status) {
			return enrichDocumentGovernance(document), true
		}
	}
	return model.Document{}, false
}

func batchDocumentMatchesChecksum(document model.Document, expected string) bool {
	expected = strings.TrimSpace(expected)
	if expected == "" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(document.Checksum), expected)
}

func isIndexedDocumentStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "indexed", "ready":
		return true
	default:
		return false
	}
}

// isRetrievableDocument keeps legacy state files with an empty status usable,
// while ensuring explicitly processing, failed, or deleting documents never
// contribute half-written or stale vectors to a chat answer.
func isRetrievableDocument(document model.Document) bool {
	return !document.DeletionPending && (strings.TrimSpace(document.Status) == "" || isIndexedDocumentStatus(document.Status))
}

func (s *AppService) hasRetrievableDocuments(knowledgeBaseID, targetDocumentID string) bool {
	if s == nil || s.state == nil {
		return false
	}
	knowledgeBaseID = strings.TrimSpace(knowledgeBaseID)
	targetDocumentID = strings.TrimSpace(targetDocumentID)
	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()
	kb, ok := s.state.KnowledgeBases[knowledgeBaseID]
	if !ok {
		return false
	}
	for _, document := range kb.Documents {
		if targetDocumentID != "" && strings.TrimSpace(document.ID) != targetDocumentID {
			continue
		}
		if isRetrievableDocument(document) {
			return true
		}
		if targetDocumentID != "" {
			return false
		}
	}
	return false
}

func mcpBatchSuccessResult(uploadID string, item mcpJobItem, document model.Document) map[string]any {
	fileName := strings.TrimSpace(item.FileName)
	if fileName == "" {
		fileName = document.Name
	}
	return map[string]any{
		"uploadId":   uploadID,
		"documentId": document.ID,
		"fileName":   fileName,
		"success":    true,
		"document":   document,
	}
}

func mcpBatchFailureResult(uploadID string, item mcpJobItem) map[string]any {
	return map[string]any{
		"uploadId":  uploadID,
		"fileName":  strings.TrimSpace(item.FileName),
		"success":   false,
		"errorCode": strings.TrimSpace(item.ErrorCode),
		"error":     strings.TrimSpace(item.Error),
	}
}

func mcpBatchCancelledItem(item mcpJobItem, shuttingDown bool) mcpJobItem {
	if shuttingDown {
		if item.Status == mcpJobItemPending {
			item.Status = mcpJobItemPending
		} else {
			item.Status = mcpJobItemRunning
		}
		item.Error = ""
		item.ErrorCode = ""
		item.Retryable = true
		return item
	}
	item.Status = mcpJobItemCancelled
	item.ErrorCode = "cancelled"
	item.Error = "任务已取消。"
	item.Retryable = false
	return item
}

func mcpBatchItemRetryable(errorCode string) bool {
	switch strings.TrimSpace(errorCode) {
	case "source_missing", "source_changed", "source_unreadable", "duplicate_document", "invalid_argument", "cancelled":
		return false
	default:
		return true
	}
}

func (s *AppService) ensureMCPJobLoaded(jobID string) (model.MCPJob, mcpJobDescriptor, bool, error) {
	if s == nil {
		return model.MCPJob{}, mcpJobDescriptor{}, false, fmt.Errorf("app service is nil")
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return model.MCPJob{}, mcpJobDescriptor{}, false, fmt.Errorf("job id is required")
	}
	if s.mcpJobStore != nil {
		// SQLite is authoritative whenever durable jobs are enabled. In-memory
		// entries are only a worker cache and may outlive a maintenance prune or
		// lag behind another process that updated the same job.
		record, found, err := s.mcpJobStore.Get(jobID)
		if err != nil || !found {
			if !found {
				s.mcpJobMu.Lock()
				delete(s.mcpJobs, jobID)
				delete(s.mcpJobDescriptors, jobID)
				delete(s.mcpJobLeases, jobID)
				s.mcpJobMu.Unlock()
			}
			return model.MCPJob{}, mcpJobDescriptor{}, found, err
		}
		s.mcpJobMu.Lock()
		s.ensureMCPJobMapsLocked()
		s.mcpJobs[jobID] = record.Job
		s.mcpJobDescriptors[jobID] = record.Descriptor
		if record.LeaseOwner != "" {
			s.mcpJobLeases[jobID] = mcpJobLease{Owner: record.LeaseOwner, Attempt: record.Job.Attempt, ExpiresAt: record.LeaseExpiresAt}
		} else {
			delete(s.mcpJobLeases, jobID)
		}
		s.mcpJobMu.Unlock()
		return record.Job, record.Descriptor, true, nil
	}

	s.mcpJobMu.Lock()
	defer s.mcpJobMu.Unlock()
	s.ensureMCPJobMapsLocked()
	job, ok := s.mcpJobs[jobID]
	if !ok {
		return model.MCPJob{}, mcpJobDescriptor{}, false, nil
	}
	return job, s.mcpJobDescriptors[jobID], true, nil
}

type MCPJobPage struct {
	Items      []model.MCPJob
	NextCursor string
}

type mcpJobPageCursor struct {
	UpdatedAt string `json:"updatedAt"`
	ID        string `json:"id"`
}

func (s *AppService) ListMCPJobsPageAs(limit int, cursor string, owner AuthPrincipal) (MCPJobPage, error) {
	if s == nil {
		return MCPJobPage{}, fmt.Errorf("app service is nil")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	decodedCursor, err := decodeMCPJobPageCursor(cursor)
	if err != nil {
		return MCPJobPage{}, err
	}
	storeCursor := ""
	if decodedCursor != nil {
		storeCursor = decodedCursor.UpdatedAt + "\x00" + decodedCursor.ID
	}
	if s.mcpJobStore != nil {
		records, err := s.mcpJobStore.ListForPrincipal(limit+1, owner, storeCursor)
		if err != nil {
			return MCPJobPage{}, err
		}
		page := MCPJobPage{Items: make([]model.MCPJob, 0, minInt(limit, len(records)))}
		for _, record := range records {
			page.Items = append(page.Items, publicMCPJob(record.Job))
		}
		if len(page.Items) > limit {
			page.Items = page.Items[:limit]
			last := page.Items[len(page.Items)-1]
			page.NextCursor = encodeMCPJobPageCursor(last.UpdatedAt, last.ID)
		}
		return page, nil
	}

	items := s.listMCPJobsFromMemory(owner, decodedCursor)
	page := MCPJobPage{Items: make([]model.MCPJob, 0, minInt(limit, len(items)))}
	for _, item := range items {
		page.Items = append(page.Items, publicMCPJob(item))
		if len(page.Items) == limit {
			break
		}
	}
	if len(items) > limit && len(page.Items) > 0 {
		last := page.Items[len(page.Items)-1]
		page.NextCursor = encodeMCPJobPageCursor(last.UpdatedAt, last.ID)
	}
	return page, nil
}

func (s *AppService) listMCPJobsFromMemory(owner AuthPrincipal, cursor *mcpJobPageCursor) []model.MCPJob {
	s.mcpJobMu.Lock()
	defer s.mcpJobMu.Unlock()
	s.ensureMCPJobMapsLocked()
	items := make([]model.MCPJob, 0, len(s.mcpJobs))
	for _, job := range s.mcpJobs {
		if !mcpJobOwnerMatches(job, owner) || !mcpJobAfterCursor(job, cursor) {
			continue
		}
		items = append(items, cloneMCPJob(job))
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].UpdatedAt == items[j].UpdatedAt {
			return items[i].ID > items[j].ID
		}
		return items[i].UpdatedAt > items[j].UpdatedAt
	})
	return items
}

func mcpJobAfterCursor(job model.MCPJob, cursor *mcpJobPageCursor) bool {
	if cursor == nil {
		return true
	}
	if job.UpdatedAt != cursor.UpdatedAt {
		return job.UpdatedAt < cursor.UpdatedAt
	}
	return job.ID < cursor.ID
}

func encodeMCPJobPageCursor(updatedAt, jobID string) string {
	payload, err := json.Marshal(mcpJobPageCursor{UpdatedAt: updatedAt, ID: jobID})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(payload)
}

func decodeMCPJobPageCursor(value string) (*mcpJobPageCursor, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("invalid mcp job cursor")
	}
	var cursor mcpJobPageCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil || strings.TrimSpace(cursor.UpdatedAt) == "" || strings.TrimSpace(cursor.ID) == "" {
		return nil, fmt.Errorf("invalid mcp job cursor")
	}
	return &cursor, nil
}

func (s *AppService) StartMCPImportJob(req model.MCPStartImportJobRequest) (model.MCPJob, error) {
	return s.StartMCPImportJobAs(req, AuthPrincipal{})
}

func (s *AppService) StartMCPImportJobAs(req model.MCPStartImportJobRequest, owner AuthPrincipal) (model.MCPJob, error) {
	if s == nil {
		return model.MCPJob{}, fmt.Errorf("app service is nil")
	}
	switch strings.ToLower(strings.TrimSpace(req.JobType)) {
	case "", "import":
		// Preserve the original text import contract.
	case "reindex":
		return s.startMCPReindexJob(req, owner)
	case "eval_dataset":
		return s.startMCPEvalDatasetJob(req, owner)
	case "batch_index":
		return s.StartBatchIndexJobAs(req.KnowledgeBaseID, req.UploadIDs, req.Concurrency, owner)
	default:
		return model.MCPJob{}, fmt.Errorf("unsupported MCP job type: %s", req.JobType)
	}
	knowledgeBaseID := strings.TrimSpace(req.KnowledgeBaseID)
	if knowledgeBaseID == "" {
		return model.MCPJob{}, fmt.Errorf("knowledgeBaseId is required")
	}
	rawFileName := strings.TrimSpace(req.FileName)
	if rawFileName == "" {
		return model.MCPJob{}, fmt.Errorf("fileName is required")
	}
	fileName, err := util.NormalizeFilename(rawFileName)
	if err != nil {
		return model.MCPJob{}, err
	}
	if int64(len(req.Content)) > mcpImportJobContentLimit {
		return model.MCPJob{}, fmt.Errorf("inline import content too large: current=%s, max=%s; please POST file stream to /api/uploads first, then call register_staged_upload", util.FormatFileSize(int64(len(req.Content))), util.FormatFileSize(mcpImportJobContentLimit))
	}

	now := util.NowRFC3339()
	job := model.MCPJob{
		ID:            util.NextID("job"),
		Type:          "import",
		Status:        "queued",
		Progress:      0,
		Summary:       fmt.Sprintf("准备导入《%s》。", fileName),
		Retryable:     true,
		Resumable:     true,
		CreatedAt:     now,
		UpdatedAt:     now,
		OwnerUserID:   strings.TrimSpace(owner.UserID),
		OwnerAPIKeyID: strings.TrimSpace(owner.APIKeyID),
	}
	uploadID := strings.TrimSpace(req.UploadID)
	inlineUploadCreated := false
	if uploadID == "" && strings.TrimSpace(req.Content) != "" {
		if err := validateMCPJobTextFileName(fileName, s.GetConfig()); err != nil {
			return model.MCPJob{}, err
		}
		staged, err := s.StageInlineUploadAs(fileName, []byte(req.Content), "mcp-job-import", owner)
		if err != nil {
			return model.MCPJob{}, err
		}
		uploadID = staged.ID
		inlineUploadCreated = true
	}
	checksum := ""
	if uploadID != "" {
		staged, err := s.staging.GetAs(uploadID, owner)
		if err != nil {
			if inlineUploadCreated {
				_ = s.staging.Delete(uploadID)
			}
			return model.MCPJob{}, err
		}
		checksum = staged.SHA256
		if expected := strings.ToLower(strings.TrimSpace(req.ExpectedChecksum)); expected != "" && !strings.EqualFold(expected, checksum) {
			if inlineUploadCreated {
				_ = s.staging.Delete(uploadID)
			}
			return model.MCPJob{}, fmt.Errorf("staged upload checksum metadata mismatch")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	retryRequest := req
	retryRequest.KnowledgeBaseID = knowledgeBaseID
	retryRequest.FileName = fileName
	retryRequest.Content = ""
	retryRequest.UploadID = uploadID
	retryRequest.ExpectedChecksum = checksum
	retryAction := mcpJobRetryAction(func() (model.MCPJob, error) {
		return s.StartMCPImportJobAs(retryRequest, owner)
	})
	descriptor := mcpJobDescriptor{
		Version:         mcpJobDescriptorVersion,
		Type:            "import",
		KnowledgeBaseID: knowledgeBaseID,
		FileName:        fileName,
		UploadID:        uploadID,
		Checksum:        checksum,
	}

	if ok, err := s.registerMCPJobWithDescriptor(job, cancel, retryAction, descriptor); !ok {
		cancel()
		if uploadID != "" && strings.TrimSpace(req.UploadID) == "" {
			_ = s.staging.Delete(uploadID)
		}
		if err != nil {
			return model.MCPJob{}, err
		}
		return model.MCPJob{}, fmt.Errorf("mcp jobs are shutting down")
	}

	go func() {
		defer s.mcpJobWG.Done()
		s.runMCPJobWorker(job.ID, ctx, func(workerCtx context.Context) {
			s.runMCPImportJob(workerCtx, job.ID, descriptor, owner)
		})
	}()

	return publicMCPJob(job), nil
}

func (s *AppService) startMCPReindexJob(req model.MCPStartImportJobRequest, owner AuthPrincipal) (model.MCPJob, error) {
	knowledgeBaseID := strings.TrimSpace(req.KnowledgeBaseID)
	documentID := strings.TrimSpace(req.DocumentID)
	if knowledgeBaseID == "" {
		return model.MCPJob{}, fmt.Errorf("knowledgeBaseId is required")
	}
	if documentID == "" {
		return model.MCPJob{}, fmt.Errorf("documentId is required")
	}
	if _, err := s.ResolveKnowledgeBaseID(knowledgeBaseID); err != nil {
		return model.MCPJob{}, err
	}

	now := util.NowRFC3339()
	job := model.MCPJob{
		ID:            util.NextID("job"),
		Type:          "reindex",
		Status:        "queued",
		Summary:       fmt.Sprintf("准备重建文档 %s 的索引。", documentID),
		Retryable:     true,
		Resumable:     true,
		CreatedAt:     now,
		UpdatedAt:     now,
		OwnerUserID:   strings.TrimSpace(owner.UserID),
		OwnerAPIKeyID: strings.TrimSpace(owner.APIKeyID),
	}
	ctx, cancel := context.WithCancel(context.Background())
	retryRequest := req
	retryRequest.KnowledgeBaseID = knowledgeBaseID
	retryRequest.DocumentID = documentID
	retryRequest.Content = ""
	retryRequest.UploadID = ""
	retryAction := mcpJobRetryAction(func() (model.MCPJob, error) {
		return s.StartMCPImportJobAs(retryRequest, owner)
	})
	descriptor := mcpJobDescriptor{
		Version:         mcpJobDescriptorVersion,
		Type:            "reindex",
		KnowledgeBaseID: knowledgeBaseID,
		DocumentID:      documentID,
	}
	if ok, err := s.registerMCPJobWithDescriptor(job, cancel, retryAction, descriptor); !ok {
		cancel()
		if err != nil {
			return model.MCPJob{}, err
		}
		return model.MCPJob{}, fmt.Errorf("mcp jobs are shutting down")
	}
	go func() {
		defer s.mcpJobWG.Done()
		s.runMCPJobWorker(job.ID, ctx, func(workerCtx context.Context) {
			s.runMCPReindexJob(workerCtx, job.ID, knowledgeBaseID, documentID)
		})
	}()
	return publicMCPJob(job), nil
}

func (s *AppService) runMCPReindexJob(ctx context.Context, jobID, knowledgeBaseID, documentID string) {
	s.runMCPReindexJobWithLease(ctx, jobID, knowledgeBaseID, documentID, s.mcpJobLeaseForWorker(ctx, jobID))
}

func (s *AppService) runMCPReindexJobWithLease(ctx context.Context, jobID, knowledgeBaseID, documentID string, lease mcpJobLease) {
	s.updateMCPJobWithLease(jobID, lease, func(job *model.MCPJob) {
		job.Status = "running"
		job.Progress = 10
		job.Summary = fmt.Sprintf("正在重建文档 %s 的索引。", documentID)
	})
	if err := ctx.Err(); err != nil {
		s.completeMCPJobWithLease(jobID, lease, "cancelled", 0, "重建索引任务已取消。", nil, "")
		return
	}
	document, err := s.ReindexDocumentWithContext(ctx, knowledgeBaseID, documentID)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			s.completeMCPJobWithLease(jobID, lease, "cancelled", 10, "重建索引任务已取消。", nil, "")
			return
		}
		s.completeMCPJobWithLease(jobID, lease, "failed", 100, "重建索引任务失败。", nil, err.Error())
		return
	}
	s.completeMCPJobWithLease(jobID, lease, "succeeded", 100, fmt.Sprintf("文档《%s》索引重建完成。", document.Name), map[string]any{
		"document":        document,
		"knowledgeBaseId": knowledgeBaseID,
	}, "")
}

func (s *AppService) startMCPEvalDatasetJob(req model.MCPStartImportJobRequest, owner AuthPrincipal) (model.MCPJob, error) {
	now := util.NowRFC3339()
	job := model.MCPJob{
		ID:            util.NextID("job"),
		Type:          "eval-dataset",
		Status:        "queued",
		Summary:       "准备生成评估数据集。",
		Retryable:     true,
		Resumable:     true,
		CreatedAt:     now,
		UpdatedAt:     now,
		OwnerUserID:   strings.TrimSpace(owner.UserID),
		OwnerAPIKeyID: strings.TrimSpace(owner.APIKeyID),
	}
	ctx, cancel := context.WithCancel(context.Background())
	retryRequest := req
	retryAction := mcpJobRetryAction(func() (model.MCPJob, error) {
		return s.StartMCPImportJobAs(retryRequest, owner)
	})
	descriptor := mcpJobDescriptor{
		Version:         mcpJobDescriptorVersion,
		Type:            "eval-dataset",
		KnowledgeBaseID: strings.TrimSpace(req.KnowledgeBaseID),
		DocumentID:      strings.TrimSpace(req.DocumentID),
		MaxPerDocument:  req.MaxPerDocument,
	}
	if ok, err := s.registerMCPJobWithDescriptor(job, cancel, retryAction, descriptor); !ok {
		cancel()
		if err != nil {
			return model.MCPJob{}, err
		}
		return model.MCPJob{}, fmt.Errorf("mcp jobs are shutting down")
	}
	evalRequest := model.GenerateEvalDatasetRequest{
		KnowledgeBaseID: strings.TrimSpace(req.KnowledgeBaseID),
		DocumentID:      strings.TrimSpace(req.DocumentID),
		MaxPerDocument:  req.MaxPerDocument,
	}
	go func() {
		defer s.mcpJobWG.Done()
		s.runMCPJobWorker(job.ID, ctx, func(workerCtx context.Context) {
			s.runMCPEvalDatasetJob(workerCtx, job.ID, evalRequest)
		})
	}()
	return publicMCPJob(job), nil
}

func (s *AppService) runMCPEvalDatasetJob(ctx context.Context, jobID string, req model.GenerateEvalDatasetRequest) {
	s.runMCPEvalDatasetJobWithLease(ctx, jobID, req, s.mcpJobLeaseForWorker(ctx, jobID))
}

func (s *AppService) runMCPEvalDatasetJobWithLease(ctx context.Context, jobID string, req model.GenerateEvalDatasetRequest, lease mcpJobLease) {
	s.updateMCPJobWithLease(jobID, lease, func(job *model.MCPJob) {
		job.Status = "running"
		job.Progress = 10
		job.Summary = "正在生成评估数据集。"
	})
	response, err := s.GenerateEvalDatasetWithContext(ctx, req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			s.completeMCPJobWithLease(jobID, lease, "cancelled", 10, "评估数据集任务已取消。", nil, "")
			return
		}
		s.completeMCPJobWithLease(jobID, lease, "failed", 100, "评估数据集任务失败。", nil, err.Error())
		return
	}
	// The generated dataset is available through the dedicated evaluation API.
	// A long-running Job only stores operational metadata so samples and source
	// text are not copied into the durable job result.
	s.completeMCPJobWithLease(jobID, lease, "succeeded", 100, fmt.Sprintf("评估数据集生成完成，共 %d 条样本。", response.Count), map[string]any{
		"datasetId":       response.DatasetID,
		"knowledgeBaseId": response.KnowledgeBaseID,
		"documentId":      response.DocumentID,
		"count":           response.Count,
		"documentCount":   response.DocumentCount,
	}, "")
}

func (s *AppService) registerMCPJob(job model.MCPJob, cancel context.CancelFunc) bool {
	return s.registerMCPJobWithRetry(job, cancel, nil)
}

func (s *AppService) registerMCPJobWithRetry(job model.MCPJob, cancel context.CancelFunc, retryAction mcpJobRetryAction) bool {
	ok, _ := s.registerMCPJobWithDescriptor(job, cancel, retryAction, mcpJobDescriptor{Type: job.Type})
	return ok
}

func (s *AppService) registerMCPJobWithDescriptor(job model.MCPJob, cancel context.CancelFunc, retryAction mcpJobRetryAction, descriptor mcpJobDescriptor) (bool, error) {
	return s.registerMCPJobWithDescriptorAndItems(job, cancel, retryAction, descriptor, nil)
}

func (s *AppService) registerMCPJobWithDescriptorAndItems(job model.MCPJob, cancel context.CancelFunc, retryAction mcpJobRetryAction, descriptor mcpJobDescriptor, items []mcpJobItem) (bool, error) {
	if s == nil {
		return false, fmt.Errorf("app service is nil")
	}
	s.mcpJobLifecycleMu.Lock()
	defer s.mcpJobLifecycleMu.Unlock()
	if s.mcpJobsShutdown {
		return false, nil
	}

	s.mcpJobMu.Lock()
	defer s.mcpJobMu.Unlock()
	s.ensureMCPJobMapsLocked()
	if strings.TrimSpace(s.mcpWorkerID) == "" {
		s.mcpWorkerID = util.NextID("mcp-worker")
	}
	descriptor = normalizeMCPJobDescriptor(descriptor, job.Type)
	job.Resumable = true
	if s.mcpJobStore != nil {
		if err := s.mcpJobStore.Create(mcpJobStoreRecord{Job: job, Descriptor: descriptor}); err != nil {
			return false, err
		}
		if len(items) > 0 {
			if err := s.mcpJobStore.CreateItems(job.ID, items); err != nil {
				_ = s.mcpJobStore.Delete(job.ID)
				return false, err
			}
		}
		claimed, claimedOK, err := s.mcpJobStore.Claim(job.ID, s.mcpWorkerID, mcpJobLeaseDuration, time.Now().UTC())
		if err != nil {
			_ = s.mcpJobStore.Delete(job.ID)
			return false, err
		}
		if !claimedOK {
			_ = s.mcpJobStore.Delete(job.ID)
			return false, fmt.Errorf("mcp job was not claimable after creation")
		}
		job = claimed.Job
		s.mcpJobLeases[job.ID] = mcpJobLease{
			Owner:     claimed.LeaseOwner,
			Attempt:   job.Attempt,
			ExpiresAt: claimed.LeaseExpiresAt,
		}
	}
	s.mcpJobs[job.ID] = job
	s.mcpJobCancels[job.ID] = cancel
	s.mcpJobDescriptors[job.ID] = descriptor
	if retryAction != nil {
		s.mcpJobRetries[job.ID] = retryAction
	}
	s.pruneMCPJobsLocked()
	s.mcpJobWG.Add(1)
	return true, nil
}

// ShutdownJobs stops workers without turning a process shutdown into a user
// cancellation. Active durable jobs keep their description and are reclaimed
// by the next single-instance process.
func (s *AppService) ShutdownJobs(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mcpJobLifecycleMu.Lock()
	s.mcpJobsShutdown = true
	s.mcpJobLifecycleMu.Unlock()
	s.mcpJobRecoveryOnce.Do(func() {
		if s.mcpJobRecoveryStop != nil {
			close(s.mcpJobRecoveryStop)
		}
	})

	s.mcpJobMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.mcpJobCancels))
	for _, cancel := range s.mcpJobCancels {
		if cancel != nil {
			cancels = append(cancels, cancel)
		}
	}
	s.mcpJobMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}

	done := make(chan struct{})
	go func() {
		s.mcpJobWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		s.mcpJobRecoveryWG.Wait()
		s.releaseMCPJobLeases()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WaitForMCPJobs waits for all workers and the recovery monitor to exit. It is
// intended for the final resource cleanup after ShutdownJobs has cancelled the
// workers; keeping this wait separate prevents a timed-out HTTP shutdown from
// closing the durable Job Store while a worker can still write to it.
func (s *AppService) WaitForMCPJobs() {
	if s == nil {
		return
	}
	s.mcpJobWG.Wait()
	s.mcpJobRecoveryWG.Wait()
}

func (s *AppService) restoreMCPJobs() {
	if s == nil || s.mcpJobStore == nil {
		return
	}
	records, err := s.mcpJobStore.List(mcpJobStoreDefaultKeep)
	if err != nil {
		log.Printf("failed to load MCP jobs: %v", err)
		return
	}
	s.mcpJobMu.Lock()
	for _, record := range records {
		s.mcpJobs[record.Job.ID] = record.Job
		s.mcpJobDescriptors[record.Job.ID] = record.Descriptor
		if record.LeaseOwner != "" {
			s.mcpJobLeases[record.Job.ID] = mcpJobLease{
				Owner:     record.LeaseOwner,
				Attempt:   record.Job.Attempt,
				ExpiresAt: record.LeaseExpiresAt,
			}
		}
	}
	s.mcpJobMu.Unlock()

	// Claim only queued jobs without a lease or jobs whose previous lease has
	// expired. A short monitor below handles crash recovery without allowing a
	// second live worker to take over an unexpired lease.
	s.claimRecoverableMCPJobs()
	s.mcpJobRecoveryWG.Add(1)
	go s.monitorMCPJobRecovery()
}

func (s *AppService) claimRecoverableMCPJobs() {
	if s == nil || s.mcpJobStore == nil {
		return
	}

	// Serialize the recovery scan with shutdown. Without holding the lifecycle
	// lock through claim and registration, ShutdownJobs could start waiting
	// while this scan adds a new worker to the same WaitGroup.
	s.mcpJobLifecycleMu.Lock()
	defer s.mcpJobLifecycleMu.Unlock()
	if s.mcpJobsShutdown {
		return
	}
	if s.mcpJobRecoverySlots == nil {
		s.mcpJobRecoverySlots = make(chan struct{}, mcpJobRecoveryConcurrency)
	}
	availableSlots := cap(s.mcpJobRecoverySlots) - len(s.mcpJobRecoverySlots)
	if availableSlots <= 0 {
		return
	}
	recovered, err := s.mcpJobStore.ClaimRecoverableLimited(s.mcpWorkerID, mcpJobLeaseDuration, time.Now().UTC(), availableSlots)
	if err != nil {
		log.Printf("failed to claim recoverable MCP jobs: %v", err)
		return
	}
	for _, record := range recovered {
		select {
		case s.mcpJobRecoverySlots <- struct{}{}:
		default:
			return
		}
		s.startRecoveredMCPJob(record)
	}
}

func (s *AppService) monitorMCPJobRecovery() {
	defer s.mcpJobRecoveryWG.Done()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.claimRecoverableMCPJobs()
		case <-s.mcpJobRecoveryStop:
			return
		}
	}
}

func (s *AppService) startRecoveredMCPJob(record mcpJobStoreRecord) {
	if s == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.mcpJobMu.Lock()
	s.ensureMCPJobMapsLocked()
	s.mcpJobs[record.Job.ID] = record.Job
	s.mcpJobDescriptors[record.Job.ID] = record.Descriptor
	s.mcpJobLeases[record.Job.ID] = mcpJobLease{
		Owner:     record.LeaseOwner,
		Attempt:   record.Job.Attempt,
		ExpiresAt: record.LeaseExpiresAt,
	}
	s.mcpJobCancels[record.Job.ID] = cancel
	s.mcpJobWG.Add(1)
	s.mcpJobMu.Unlock()

	owner := mcpJobOwnerFromRecord(record.Job)
	go func() {
		defer s.mcpJobWG.Done()
		defer s.releaseMCPJobRecoverySlot()
		s.runMCPJobWorker(record.Job.ID, ctx, func(workerCtx context.Context) {
			s.runRecoveredMCPJob(workerCtx, record.Job, record.Descriptor, owner)
		})
	}()
}

func (s *AppService) releaseMCPJobRecoverySlot() {
	if s == nil || s.mcpJobRecoverySlots == nil {
		return
	}
	select {
	case <-s.mcpJobRecoverySlots:
	default:
	}
}

func mcpJobOwnerFromRecord(job model.MCPJob) AuthPrincipal {
	owner := AuthPrincipal{
		UserID:   strings.TrimSpace(job.OwnerUserID),
		APIKeyID: strings.TrimSpace(job.OwnerAPIKeyID),
	}
	if owner.APIKeyID != "" {
		owner.AuthType = "api_key"
		return owner
	}
	if owner.UserID != "" {
		owner.AuthType = "session"
		return owner
	}
	// An empty owner is the intentional identity used when authentication is
	// disabled. Preserve it across restarts so anonymous local jobs can reclaim
	// their staged uploads.
	return owner
}

func (s *AppService) runRecoveredMCPJob(ctx context.Context, job model.MCPJob, descriptor mcpJobDescriptor, owner AuthPrincipal) {
	lease := s.mcpJobLeaseForWorker(ctx, job.ID)
	validatedDescriptor, err := validateMCPJobDescriptor(descriptor, job.Type)
	if err != nil {
		s.failMCPJobForInvalidDescriptor(job.ID, lease, err.Error())
		return
	}
	descriptor = validatedDescriptor
	switch descriptor.Type {
	case "import":
		s.runMCPImportJob(ctx, job.ID, descriptor, owner)
	case "batch-index":
		s.runBatchIndexJob(ctx, job.ID, descriptor.KnowledgeBaseID, descriptor.UploadIDs, descriptor.Concurrency, owner)
	case "reindex":
		s.runMCPReindexJob(ctx, job.ID, descriptor.KnowledgeBaseID, descriptor.DocumentID)
	case "eval-dataset":
		s.runMCPEvalDatasetJob(ctx, job.ID, jobRequestFromMCPDescriptor(descriptor))
	default:
		s.completeMCPJobWithLease(job.ID, lease, "failed", 100, "任务恢复失败。", nil, "unsupported persisted job type")
	}
}

// failMCPJobForInvalidDescriptor rejects a persisted job before its worker can
// touch an upload or an index. The invalid field is cleared only for the
// terminal diagnostic write, so the worker never silently executes a clamped
// value and the failure itself remains durable.
func (s *AppService) failMCPJobForInvalidDescriptor(jobID string, lease mcpJobLease, message string) {
	if s == nil {
		return
	}
	s.mcpJobMu.Lock()
	job, jobExists := s.mcpJobs[jobID]
	descriptor := s.mcpJobDescriptors[jobID]
	if descriptor.Type == "batch-index" || job.Type == "batch-index" {
		descriptor.Type = "batch-index"
		descriptor.Concurrency = 0
		descriptor.InputBytes = 0
	}
	s.mcpJobDescriptors[jobID] = normalizeMCPJobDescriptor(descriptor, job.Type)
	if jobExists {
		job.Resumable = false
		s.mcpJobs[jobID] = job
	}
	s.mcpJobMu.Unlock()
	s.completeMCPJobWithLease(jobID, lease, "failed", 100, "任务恢复失败。", nil, message)
}

func jobRequestFromMCPDescriptor(descriptor mcpJobDescriptor) model.GenerateEvalDatasetRequest {
	return model.GenerateEvalDatasetRequest{
		KnowledgeBaseID: descriptor.KnowledgeBaseID,
		DocumentID:      descriptor.DocumentID,
		MaxPerDocument:  descriptor.MaxPerDocument,
	}
}

func (s *AppService) startMCPJobFromDescriptor(descriptor mcpJobDescriptor, owner AuthPrincipal) (model.MCPJob, error) {
	validatedDescriptor, err := validateMCPJobDescriptor(descriptor, descriptor.Type)
	if err != nil {
		return model.MCPJob{}, err
	}
	descriptor = validatedDescriptor
	switch descriptor.Type {
	case "import":
		return s.StartMCPImportJobAs(model.MCPStartImportJobRequest{
			KnowledgeBaseID:  descriptor.KnowledgeBaseID,
			FileName:         descriptor.FileName,
			UploadID:         descriptor.UploadID,
			ExpectedChecksum: descriptor.Checksum,
			JobType:          "import",
		}, owner)
	case "batch-index":
		return s.StartBatchIndexJobAs(descriptor.KnowledgeBaseID, descriptor.UploadIDs, descriptor.Concurrency, owner)
	case "reindex":
		return s.StartMCPImportJobAs(model.MCPStartImportJobRequest{
			KnowledgeBaseID: descriptor.KnowledgeBaseID,
			DocumentID:      descriptor.DocumentID,
			JobType:         "reindex",
		}, owner)
	case "eval-dataset":
		return s.StartMCPImportJobAs(model.MCPStartImportJobRequest{
			KnowledgeBaseID: descriptor.KnowledgeBaseID,
			DocumentID:      descriptor.DocumentID,
			MaxPerDocument:  descriptor.MaxPerDocument,
			JobType:         "eval_dataset",
		}, owner)
	default:
		return model.MCPJob{}, fmt.Errorf("unsupported persisted job type: %s", descriptor.Type)
	}
}

func (s *AppService) runMCPJobWorker(jobID string, ctx context.Context, run func(context.Context)) {
	s.runMCPJobWorkerWithHeartbeatInterval(jobID, ctx, run, mcpJobHeartbeatInterval)
}

func (s *AppService) runMCPJobWorkerWithHeartbeatInterval(jobID string, ctx context.Context, run func(context.Context), heartbeatInterval time.Duration) {
	if s == nil || run == nil {
		return
	}
	if heartbeatInterval <= 0 {
		heartbeatInterval = mcpJobHeartbeatInterval
	}
	workerCtx := normalizeServiceContext(ctx)
	lease, hasLease := s.currentMCPJobLease(jobID)
	var leaseLost atomic.Bool
	if hasLease {
		// The token is captured once. A later recovery attempt may replace the
		// jobID entry in mcpJobLeases, but it must never change this worker's
		// authorization to write state or touch a staged source.
		workerCtx = context.WithValue(workerCtx, mcpJobLeaseContextKey{}, mcpJobExecution{JobID: jobID, Lease: lease})
	}
	workerCtx, cancel := context.WithCancel(workerCtx)
	defer cancel()
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if hasLease && (!s.renewMCPJobLeaseForLease(jobID, lease) || !s.renewMCPJobStagingLeasesForLease(jobID, lease)) {
					leaseLost.Store(true)
					cancel()
					return
				}
			case <-workerCtx.Done():
				return
			}
		}
	}()
	run(workerCtx)
	cancel()
	<-heartbeatDone
	if s.isMCPJobsShuttingDown() {
		if hasLease {
			s.releaseMCPJobLeaseForLease(jobID, lease)
		} else {
			s.releaseMCPJobLease(jobID)
		}
	} else if leaseLost.Load() {
		// A stale worker cannot release the durable job lease after takeover, but
		// it can still release the staged uploads fenced to its own lease. This
		// prevents a lost worker from holding sources until lease expiry while
		// preserving any upload already claimed by the new worker.
		s.releaseMCPJobStagingLeasesForLease(jobID, lease)
	}
}

func (s *AppService) isMCPJobsShuttingDown() bool {
	if s == nil {
		return false
	}
	s.mcpJobLifecycleMu.Lock()
	defer s.mcpJobLifecycleMu.Unlock()
	return s.mcpJobsShutdown
}

func mcpJobLeaseFromContext(ctx context.Context) (mcpJobLease, bool) {
	execution, ok := mcpJobExecutionFromContext(ctx)
	if !ok {
		return mcpJobLease{}, false
	}
	return execution.Lease, true
}

func mcpJobExecutionFromContext(ctx context.Context) (mcpJobExecution, bool) {
	if ctx == nil {
		return mcpJobExecution{}, false
	}
	switch value := ctx.Value(mcpJobLeaseContextKey{}).(type) {
	case mcpJobExecution:
		value.JobID = strings.TrimSpace(value.JobID)
		return value, value.JobID != "" && validMCPJobLease(value.Lease)
	case mcpJobLease:
		// Keep compatibility with older in-package callers that stored only the
		// lease token. New workers always include the job ID as well.
		return mcpJobExecution{Lease: value}, validMCPJobLease(value)
	default:
		return mcpJobExecution{}, false
	}
}

func validMCPJobLease(lease mcpJobLease) bool {
	return strings.TrimSpace(lease.Owner) != "" && lease.Attempt > 0
}

// indexFenceForContext returns a generation token for durable MCP workers.
// It is intentionally derived from the immutable job attempt, so every retry
// or lease takeover writes into a separate Qdrant generation.
func indexFenceForContext(ctx context.Context) string {
	execution, ok := mcpJobExecutionFromContext(ctx)
	if !ok || execution.JobID == "" || execution.Lease.Attempt <= 0 {
		return ""
	}
	return fmt.Sprintf("mcp:%s:%d", execution.JobID, execution.Lease.Attempt)
}

func documentWithIndexFence(document model.Document, ctx context.Context) model.Document {
	if fence := indexFenceForContext(ctx); fence != "" {
		document.IndexFence = fence
	} else if strings.TrimSpace(document.IndexFence) == "" {
		document.IndexFence = newIndexFence(ctx)
	}
	return document
}

func mcpJobLeaseMatches(left, right mcpJobLease) bool {
	return strings.TrimSpace(left.Owner) == strings.TrimSpace(right.Owner) && left.Attempt == right.Attempt
}

func (s *AppService) currentMCPJobLease(jobID string) (mcpJobLease, bool) {
	if s == nil {
		return mcpJobLease{}, false
	}
	s.mcpJobMu.Lock()
	defer s.mcpJobMu.Unlock()
	lease, ok := s.mcpJobLeases[strings.TrimSpace(jobID)]
	return lease, ok
}

func (s *AppService) mcpJobLeaseForWorker(ctx context.Context, jobID string) mcpJobLease {
	if lease, ok := mcpJobLeaseFromContext(ctx); ok {
		return lease
	}
	lease, _ := s.currentMCPJobLease(jobID)
	return lease
}

func (s *AppService) ensureMCPJobLease(jobID string, lease mcpJobLease) error {
	if s == nil || s.mcpJobStore == nil || !validMCPJobLease(lease) {
		return nil
	}
	owned, err := s.mcpJobStore.LeaseOwned(jobID, lease.Owner, lease.Attempt)
	if err != nil {
		return err
	}
	if !owned {
		return ErrMCPJobLeaseLost
	}
	return nil
}

func (s *AppService) ensureIndexOperationLease(ctx context.Context) error {
	ctx = normalizeServiceContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	execution, ok := mcpJobExecutionFromContext(ctx)
	if !ok || execution.JobID == "" {
		return nil
	}
	if err := s.ensureMCPJobLease(execution.JobID, execution.Lease); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *AppService) claimMCPStagedUpload(ctx context.Context, uploadID string, owner AuthPrincipal, leaseOwner string, leaseDuration time.Duration) (model.StagedUpload, error) {
	ctx = normalizeServiceContext(ctx)
	deadline := time.NewTimer(mcpJobStagingLeaseWaitTimeout)
	defer deadline.Stop()
	for {
		staged, err := s.staging.ClaimWithLeaseAs(uploadID, owner, leaseOwner, leaseDuration)
		if err == nil || !errors.Is(err, ErrUploadStagingBusy) {
			return staged, err
		}
		wait := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			if !wait.Stop() {
				<-wait.C
			}
			return model.StagedUpload{}, ctx.Err()
		case <-deadline.C:
			if !wait.Stop() {
				<-wait.C
			}
			return model.StagedUpload{}, err
		case <-wait.C:
		}
	}
}

func (s *AppService) renewMCPJobLease(jobID string) bool {
	lease, ok := s.currentMCPJobLease(jobID)
	if !ok {
		return true
	}
	return s.renewMCPJobLeaseForLease(jobID, lease)
}

func (s *AppService) renewMCPJobLeaseForLease(jobID string, lease mcpJobLease) bool {
	if s == nil || s.mcpJobStore == nil || !validMCPJobLease(lease) {
		return true
	}
	renewed, err := s.mcpJobStore.RenewLease(jobID, lease.Owner, lease.Attempt, mcpJobLeaseDuration, time.Now().UTC())
	if err != nil {
		log.Printf("failed to renew MCP job lease %s: %v", jobID, err)
		s.recordMCPJobPersistenceFailure()
		return false
	}
	if renewed {
		s.mcpJobMu.Lock()
		if current, exists := s.mcpJobLeases[jobID]; exists && mcpJobLeaseMatches(current, lease) {
			current.ExpiresAt = time.Now().UTC().Add(mcpJobLeaseDuration).Format(time.RFC3339Nano)
			s.mcpJobLeases[jobID] = current
		}
		if current, exists := s.mcpJobLeases[jobID]; exists && mcpJobLeaseMatches(current, lease) {
			job, jobExists := s.mcpJobs[jobID]
			if !jobExists {
				s.mcpJobMu.Unlock()
				return renewed
			}
			job.LastHeartbeatAt = util.NowRFC3339()
			s.mcpJobs[jobID] = job
		}
		s.mcpJobMu.Unlock()
	}
	return renewed
}

func (s *AppService) releaseMCPJobLease(jobID string) {
	lease, ok := s.currentMCPJobLease(jobID)
	if !ok {
		return
	}
	s.releaseMCPJobLeaseForLease(jobID, lease)
}

func (s *AppService) releaseMCPJobLeaseForLease(jobID string, expectedLease mcpJobLease) {
	if s == nil {
		return
	}
	s.mcpJobMu.Lock()
	lease, ok := s.mcpJobLeases[jobID]
	if ok && validMCPJobLease(expectedLease) && !mcpJobLeaseMatches(lease, expectedLease) {
		s.mcpJobMu.Unlock()
		return
	}
	job, jobOK := s.mcpJobs[jobID]
	descriptor := s.mcpJobDescriptors[jobID]
	s.mcpJobMu.Unlock()
	if !ok || !jobOK {
		return
	}
	// A graceful shutdown gives the next worker an immediately reusable job
	// lease. Release the matching staged-upload leases as well, otherwise the
	// job can be recoverable while its source remains fenced for 30 seconds.
	s.releaseMCPJobStagingLeasesForLease(jobID, expectedLease)
	if s.mcpJobStore == nil {
		return
	}
	if !isMCPJobTerminalStatus(job.Status) {
		job.Status = "queued"
		job.RecoveryState = "shutdown"
		job.NextAction = "worker will resume after restart"
		job.UpdatedAt = util.NowRFC3339()
	}
	record := mcpJobStoreRecord{
		Job:            job,
		Descriptor:     descriptor,
		LeaseOwner:     "",
		LeaseExpiresAt: "",
	}
	if updated, err := s.mcpJobStore.Update(record, lease.Owner, lease.Attempt); err != nil || !updated {
		if err != nil {
			log.Printf("failed to release MCP job lease %s: %v", jobID, err)
			s.recordMCPJobPersistenceFailure()
		}
		return
	}
	if err := s.mcpJobStore.ReleaseRecoverySlot(jobID, expectedLease.Owner, expectedLease.Attempt); err != nil {
		log.Printf("failed to release MCP job recovery slot %s during shutdown: %v", jobID, err)
	}
	s.mcpJobMu.Lock()
	if current, exists := s.mcpJobs[jobID]; exists && !isMCPJobTerminalStatus(current.Status) {
		s.mcpJobs[jobID] = job
	}
	delete(s.mcpJobLeases, jobID)
	delete(s.mcpJobCancels, jobID)
	delete(s.mcpJobStagingLeases, jobID)
	s.mcpJobMu.Unlock()
}

func (s *AppService) releaseMCPJobLeases() {
	if s == nil {
		return
	}
	s.mcpJobMu.Lock()
	ids := make([]string, 0, len(s.mcpJobLeases))
	for id := range s.mcpJobLeases {
		ids = append(ids, id)
	}
	s.mcpJobMu.Unlock()
	for _, id := range ids {
		s.releaseMCPJobLease(id)
	}
}

func (s *AppService) runMCPImportJob(ctx context.Context, jobID string, descriptor mcpJobDescriptor, owner AuthPrincipal) {
	s.runMCPImportJobWithLease(ctx, jobID, descriptor, owner, s.mcpJobLeaseForWorker(ctx, jobID))
}

func (s *AppService) runMCPImportJobWithLease(ctx context.Context, jobID string, descriptor mcpJobDescriptor, owner AuthPrincipal, lease mcpJobLease) {
	s.updateMCPJobWithLease(jobID, lease, func(job *model.MCPJob) {
		job.Status = "running"
		job.Progress = 10
		job.Summary = fmt.Sprintf("正在导入《%s》。", descriptor.FileName)
	})

	select {
	case <-ctx.Done():
		s.completeMCPJobWithLease(jobID, lease, "cancelled", 0, "导入任务已取消。", nil, "")
		return
	case <-time.After(50 * time.Millisecond):
	}

	if strings.TrimSpace(descriptor.UploadID) == "" {
		s.completeMCPJobWithLease(jobID, lease, "failed", 100, "导入任务失败。", nil, "content is required")
		return
	}
	if err := validateMCPJobTextFileName(descriptor.FileName, s.GetConfig()); err != nil {
		s.completeMCPJobWithLease(jobID, lease, "failed", 100, "导入任务失败。", nil, err.Error())
		return
	}

	s.updateMCPJobWithLease(jobID, lease, func(job *model.MCPJob) {
		job.Progress = 45
		job.Summary = "正在校验暂存文件。"
	})
	select {
	case <-ctx.Done():
		s.completeMCPJobWithLease(jobID, lease, "cancelled", 50, "导入任务已取消。", nil, "")
		return
	default:
	}

	s.updateMCPJobWithLease(jobID, lease, func(job *model.MCPJob) {
		job.Progress = 70
		job.Summary = "正在注册并索引文档。"
	})
	select {
	case <-ctx.Done():
		s.completeMCPJobWithLease(jobID, lease, "cancelled", 70, "导入任务已取消。", nil, "")
		return
	default:
	}
	leaseOwner := s.mcpStagingLeaseOwnerForLease(jobID, lease)
	uploaded, err := s.registerStagedUploadAsForJob(ctx, descriptor.UploadID, descriptor.KnowledgeBaseID, descriptor.FileName, owner, jobID, leaseOwner, descriptor.Checksum)
	if err != nil {
		// A graceful shutdown can land after indexing has committed the document
		// but before the job reaches its terminal state. In that window the
		// staging record may already be consumed, so converge on the indexed
		// document instead of replaying a now-missing upload.
		if checksum := strings.TrimSpace(descriptor.Checksum); checksum != "" {
			if existing, found, findErr := s.findDocumentByChecksum(descriptor.KnowledgeBaseID, checksum); findErr == nil && found && isIndexedDocumentStatus(existing.Status) {
				s.completeMCPJobWithLease(jobID, lease, "succeeded", 100, fmt.Sprintf("文档《%s》导入完成。", existing.Name), map[string]any{
					"uploaded":        existing,
					"knowledgeBaseId": existing.KnowledgeBaseID,
					"stagedUploadId":  descriptor.UploadID,
				}, "")
				return
			}
		}
		s.completeMCPJobWithLease(jobID, lease, "failed", 100, "导入任务失败。", nil, err.Error())
		return
	}
	select {
	case <-ctx.Done():
		s.completeMCPJobWithLease(jobID, lease, "cancelled", 100, "导入任务已取消。", nil, "")
		return
	default:
	}
	s.completeMCPJobWithLease(jobID, lease, "succeeded", 100, fmt.Sprintf("文档《%s》导入完成。", uploaded.Name), map[string]any{
		"uploaded":        uploaded,
		"knowledgeBaseId": uploaded.KnowledgeBaseID,
		"stagedUploadId":  descriptor.UploadID,
	}, "")
}

func (s *AppService) GetMCPJobStatus(jobID string) (model.MCPJob, error) {
	return s.GetMCPJobStatusAs(jobID, AuthPrincipal{})
}

func (s *AppService) GetMCPJobStatusAs(jobID string, owner AuthPrincipal) (model.MCPJob, error) {
	if s == nil {
		return model.MCPJob{}, fmt.Errorf("app service is nil")
	}
	job, _, ok, err := s.ensureMCPJobLoaded(jobID)
	if err != nil {
		return model.MCPJob{}, err
	}
	if !ok {
		return model.MCPJob{}, fmt.Errorf("job not found")
	}
	s.mcpJobMu.Lock()
	if !mcpJobOwnerMatches(job, owner) {
		s.mcpJobMu.Unlock()
		return model.MCPJob{}, fmt.Errorf("job is not owned by this principal")
	}
	cloned := publicMCPJob(job)
	s.mcpJobMu.Unlock()
	return cloned, nil
}

func (s *AppService) RetryMCPJob(jobID string) (model.MCPJob, error) {
	return s.RetryMCPJobAs(jobID, AuthPrincipal{})
}

func (s *AppService) RetryMCPJobAs(jobID string, owner AuthPrincipal) (model.MCPJob, error) {
	if s == nil {
		return model.MCPJob{}, fmt.Errorf("app service is nil")
	}
	jobID = strings.TrimSpace(jobID)
	loadedJob, loadedDescriptor, found, err := s.ensureMCPJobLoaded(jobID)
	if err != nil {
		return model.MCPJob{}, err
	}
	if !found {
		return model.MCPJob{}, fmt.Errorf("job not found")
	}
	s.mcpJobMu.Lock()
	s.ensureMCPJobMapsLocked()
	job, ok := s.mcpJobs[jobID]
	if !ok {
		job = loadedJob
		s.mcpJobs[jobID] = loadedJob
		s.mcpJobDescriptors[jobID] = loadedDescriptor
		ok = true
	}
	if !mcpJobOwnerMatches(job, owner) {
		s.mcpJobMu.Unlock()
		return model.MCPJob{}, fmt.Errorf("job is not owned by this principal")
	}
	if job.Status != "failed" {
		s.mcpJobMu.Unlock()
		return model.MCPJob{}, fmt.Errorf("job cannot be retried: only failed jobs can be retried")
	}
	if job.RetryCount >= mcpJobMaxRetries || !job.Retryable {
		s.mcpJobMu.Unlock()
		return model.MCPJob{}, fmt.Errorf("job cannot be retried: retry limit reached or job is not retryable")
	}
	retryOwner := mcpJobOwnerFromRecord(job)
	retryAction := s.mcpJobRetries[jobID]
	if retryAction == nil {
		descriptor := s.mcpJobDescriptors[jobID]
		if descriptor.Type == "batch-index" {
			retryAction = func() (model.MCPJob, error) {
				retryUploadIDs, expectedChecksums := s.retryableMCPBatchUploadIDs(jobID, descriptor.UploadIDs)
				if len(retryUploadIDs) == 0 {
					return model.MCPJob{}, fmt.Errorf("batch job has no retryable items")
				}
				return s.startBatchIndexJobAs(descriptor.KnowledgeBaseID, retryUploadIDs, descriptor.Concurrency, retryOwner, expectedChecksums)
			}
		} else if descriptor.Type != "" {
			retryAction = func() (model.MCPJob, error) {
				return s.startMCPJobFromDescriptor(descriptor, retryOwner)
			}
		}
	}
	if retryAction == nil {
		s.mcpJobMu.Unlock()
		return model.MCPJob{}, fmt.Errorf("job cannot be retried: retry payload is unavailable")
	}
	if s.mcpJobRetrying == nil {
		s.mcpJobRetrying = map[string]bool{}
	}
	if s.mcpJobRetrying[jobID] {
		s.mcpJobMu.Unlock()
		return model.MCPJob{}, fmt.Errorf("job cannot be retried: another retry is already running")
	}
	s.mcpJobRetrying[jobID] = true
	nextRetryCount := job.RetryCount + 1
	s.mcpJobMu.Unlock()

	retriedJob, err := retryAction()
	s.mcpJobMu.Lock()
	delete(s.mcpJobRetrying, jobID)
	if err != nil {
		s.mcpJobMu.Unlock()
		return model.MCPJob{}, err
	}
	retriedJob.RetryCount = nextRetryCount
	retriedJob.ParentJobID = jobID
	// The administrator is authorized to operate on behalf of the source job,
	// but the retry child must remain visible to that job's original owner.
	retriedJob.OwnerUserID = job.OwnerUserID
	retriedJob.OwnerAPIKeyID = job.OwnerAPIKeyID
	if s.mcpJobStore != nil {
		parentRecord, childRecord, linkErr := s.mcpJobStore.LinkRetry(
			jobID,
			retriedJob.ID,
			nextRetryCount,
			job.OwnerUserID,
			job.OwnerAPIKeyID,
		)
		if linkErr != nil {
			cancel := s.mcpJobCancels[retriedJob.ID]
			s.mcpJobMu.Unlock()
			if cancel != nil {
				cancel()
			}
			return model.MCPJob{}, fmt.Errorf("persist retry relationship failed: %w", linkErr)
		}
		// The transaction is authoritative. The child may already have started
		// running while the retry request was linking it, so do not overwrite its
		// newer state with the value returned by the start call.
		s.mcpJobs[jobID] = parentRecord.Job
		s.mcpJobs[retriedJob.ID] = childRecord.Job
		retriedJob = childRecord.Job
		s.mcpJobMu.Unlock()
		return publicMCPJob(retriedJob), nil
	}
	if stored, exists := s.mcpJobs[retriedJob.ID]; exists {
		stored.RetryCount = nextRetryCount
		stored.ParentJobID = jobID
		if isMCPJobTerminalStatus(stored.Status) {
			stored.Retryable = stored.Status == "failed" && nextRetryCount < mcpJobMaxRetries
		}
		s.mcpJobs[retriedJob.ID] = stored
		if !s.persistMCPJobLocked(stored, false) {
			s.mcpJobMu.Unlock()
			return model.MCPJob{}, fmt.Errorf("persist retry child relationship failed")
		}
		retriedJob = stored
	}
	if stored, exists := s.mcpJobs[jobID]; exists {
		// A failed attempt can produce only one child; continue the retry chain from that child.
		stored.Retryable = false
		stored.UpdatedAt = util.NowRFC3339()
		s.mcpJobs[jobID] = stored
		if !s.persistMCPJobLocked(stored, false) {
			s.mcpJobMu.Unlock()
			return model.MCPJob{}, fmt.Errorf("persist retry parent relationship failed")
		}
	}
	s.mcpJobMu.Unlock()
	return publicMCPJob(retriedJob), nil
}

func (s *AppService) CancelMCPJob(jobID string) (model.MCPJob, error) {
	return s.CancelMCPJobAs(jobID, AuthPrincipal{})
}

func (s *AppService) CancelMCPJobAs(jobID string, owner AuthPrincipal) (model.MCPJob, error) {
	if s == nil {
		return model.MCPJob{}, fmt.Errorf("app service is nil")
	}
	jobID = strings.TrimSpace(jobID)
	loadedJob, loadedDescriptor, found, err := s.ensureMCPJobLoaded(jobID)
	if err != nil {
		return model.MCPJob{}, err
	}
	if !found {
		return model.MCPJob{}, fmt.Errorf("job not found")
	}
	s.mcpJobMu.Lock()
	s.ensureMCPJobMapsLocked()
	job, ok := s.mcpJobs[jobID]
	if !ok {
		job = loadedJob
		s.mcpJobs[jobID] = loadedJob
		s.mcpJobDescriptors[jobID] = loadedDescriptor
		ok = true
	}
	if !mcpJobOwnerMatches(job, owner) {
		s.mcpJobMu.Unlock()
		return model.MCPJob{}, fmt.Errorf("job is not owned by this principal")
	}
	cancel := s.mcpJobCancels[jobID]
	lease := mcpJobLease{}
	if job.Status == "queued" || job.Status == "running" {
		job.Status = "cancelled"
		job.Summary = "任务已取消。"
		job.Retryable = false
		job.Resumable = false
		job.Warnings = appendMCPJobWarning(job.Warnings, mcpJobCancelWarning)
		job.UpdatedAt = util.NowRFC3339()
		job.CompletedAt = job.UpdatedAt
		if s.mcpJobStore != nil {
			lease = s.mcpJobLeases[jobID]
			expectedAttempt := lease.Attempt
			if expectedAttempt <= 0 {
				// A queued job released during graceful shutdown has no in-memory
				// lease, but its attempt remains the CAS token in SQLite.
				expectedAttempt = job.Attempt
			}
			record := mcpJobStoreRecord{
				Job:        job,
				Descriptor: s.mcpJobDescriptors[jobID],
			}
			updated, cancelErr := s.mcpJobStore.Cancel(record, lease.Owner, expectedAttempt)
			if !updated {
				s.recordMCPJobPersistenceFailure()
				s.mcpJobMu.Unlock()
				if cancelErr != nil {
					return model.MCPJob{}, fmt.Errorf("persist cancelled MCP job failed")
				}
				return model.MCPJob{}, fmt.Errorf("MCP job is no longer cancellable")
			}
			if cancelErr != nil {
				// The database transition has committed. File permission repair is
				// operationally important, but must not make a successful cancel look
				// like a failed request that callers may retry.
				log.Printf("MCP job %s cancelled but post-commit protection failed: %v", jobID, cancelErr)
				s.recordMCPJobPersistenceFailure()
			}
		} else if !s.persistMCPJobLocked(job, true) {
			s.mcpJobMu.Unlock()
			return model.MCPJob{}, fmt.Errorf("persist cancelled MCP job failed")
		}
		if s.mcpJobStore != nil && validMCPJobLease(lease) {
			if err := s.mcpJobStore.ReleaseRecoverySlot(jobID, lease.Owner, lease.Attempt); err != nil {
				log.Printf("failed to release MCP job recovery slot %s after cancellation: %v", jobID, err)
			}
		}
		s.mcpJobs[jobID] = job
		delete(s.mcpJobCancels, jobID)
		delete(s.mcpJobLeases, jobID)
	}
	s.mcpJobMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if job.Status == "cancelled" {
		s.releaseMCPJobStagingLeasesForLease(jobID, lease)
		s.mcpJobMu.Lock()
		delete(s.mcpJobStagingLeases, jobID)
		s.mcpJobMu.Unlock()
	}
	return publicMCPJob(job), nil
}

func (s *AppService) ListRecentMCPJobs(limit int) []model.MCPJob {
	return s.ListRecentMCPJobsAs(limit, AuthPrincipal{})
}

func (s *AppService) ListRecentMCPJobsAs(limit int, owner AuthPrincipal) []model.MCPJob {
	if s == nil {
		return nil
	}
	page, err := s.ListMCPJobsPageAs(limit, "", owner)
	if err == nil {
		return page.Items
	}
	items := s.listMCPJobsFromMemory(owner, nil)
	if limit <= 0 || limit > 20 {
		limit = 20
	}
	if len(items) > limit {
		items = items[:limit]
	}
	result := make([]model.MCPJob, 0, len(items))
	for _, item := range items {
		result = append(result, publicMCPJob(item))
	}
	return result
}

func mcpJobOwnerMatches(job model.MCPJob, owner AuthPrincipal) bool {
	if strings.TrimSpace(owner.AuthType) == "" {
		return true
	}
	if hasScope(owner.Scopes, "mcp:admin") {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(owner.AuthType), "compatible_token") {
		// The legacy token has no durable user or API-key identity. It may only
		// read jobs created before principal binding, never another user's job.
		return strings.TrimSpace(job.OwnerUserID) == "" && strings.TrimSpace(job.OwnerAPIKeyID) == ""
	}
	if strings.EqualFold(strings.TrimSpace(owner.AuthType), "api_key") {
		return strings.TrimSpace(job.OwnerAPIKeyID) != "" && strings.TrimSpace(job.OwnerAPIKeyID) == strings.TrimSpace(owner.APIKeyID)
	}
	return strings.TrimSpace(job.OwnerAPIKeyID) == "" && strings.TrimSpace(job.OwnerUserID) != "" && strings.TrimSpace(job.OwnerUserID) == strings.TrimSpace(owner.UserID)
}

func (s *AppService) updateMCPJob(jobID string, update func(*model.MCPJob)) {
	lease, _ := s.currentMCPJobLease(jobID)
	s.updateMCPJobWithLease(jobID, lease, update)
}

func (s *AppService) updateMCPJobWithLease(jobID string, expectedLease mcpJobLease, update func(*model.MCPJob)) {
	if update == nil {
		return
	}
	s.mcpJobMu.Lock()
	defer s.mcpJobMu.Unlock()
	job, ok := s.mcpJobs[jobID]
	if !ok {
		return
	}
	if validMCPJobLease(expectedLease) {
		current, exists := s.mcpJobLeases[jobID]
		if !exists || !mcpJobLeaseMatches(current, expectedLease) {
			return
		}
	}
	if isMCPJobTerminalStatus(job.Status) {
		return
	}
	update(&job)
	if job.Status == "running" {
		if job.RecoveryState == "recovering" {
			job.RecoveryState = "recovered"
		}
		job.NextAction = ""
	}
	job.UpdatedAt = util.NowRFC3339()
	if !s.persistMCPJobLockedWithLease(job, false, expectedLease) {
		return
	}
	s.mcpJobs[jobID] = job
}

func (s *AppService) ensureMCPJobMapsLocked() {
	if s == nil {
		return
	}
	if s.mcpJobs == nil {
		s.mcpJobs = map[string]model.MCPJob{}
	}
	if s.mcpJobCancels == nil {
		s.mcpJobCancels = map[string]context.CancelFunc{}
	}
	if s.mcpJobRetries == nil {
		s.mcpJobRetries = map[string]mcpJobRetryAction{}
	}
	if s.mcpJobRetrying == nil {
		s.mcpJobRetrying = map[string]bool{}
	}
	if s.mcpJobDescriptors == nil {
		s.mcpJobDescriptors = map[string]mcpJobDescriptor{}
	}
	if s.mcpJobLeases == nil {
		s.mcpJobLeases = map[string]mcpJobLease{}
	}
	if s.mcpJobStagingLeases == nil {
		s.mcpJobStagingLeases = map[string]map[string]mcpStagingLease{}
	}
}

func (s *AppService) trackMCPStagingLease(jobID, uploadID, owner string, attempt int) {
	s.trackMCPStagingLeaseForJob(jobID, uploadID, owner, attempt, 0)
}

func (s *AppService) trackMCPStagingLeaseForJob(jobID, uploadID, owner string, stagingAttempt, jobAttempt int) {
	jobID = strings.TrimSpace(jobID)
	uploadID = strings.TrimSpace(uploadID)
	owner = strings.TrimSpace(owner)
	if s == nil || jobID == "" || uploadID == "" || owner == "" || stagingAttempt <= 0 {
		return
	}
	s.mcpJobMu.Lock()
	defer s.mcpJobMu.Unlock()
	s.ensureMCPJobMapsLocked()
	if s.mcpJobStagingLeases[jobID] == nil {
		s.mcpJobStagingLeases[jobID] = map[string]mcpStagingLease{}
	}
	s.mcpJobStagingLeases[jobID][uploadID] = mcpStagingLease{Owner: owner, Attempt: stagingAttempt, JobAttempt: jobAttempt}
}

func (s *AppService) forgetMCPStagingLease(jobID, uploadID, owner string, attempt int) {
	s.forgetMCPStagingLeaseForJob(jobID, uploadID, owner, attempt, 0)
}

func (s *AppService) forgetMCPStagingLeaseForJob(jobID, uploadID, owner string, stagingAttempt, jobAttempt int) {
	if s == nil {
		return
	}
	s.mcpJobMu.Lock()
	defer s.mcpJobMu.Unlock()
	leases := s.mcpJobStagingLeases[jobID]
	current, ok := leases[uploadID]
	if !ok || current.Owner != strings.TrimSpace(owner) || current.Attempt != stagingAttempt || (jobAttempt > 0 && current.JobAttempt != jobAttempt) {
		return
	}
	delete(leases, uploadID)
	if len(leases) == 0 {
		delete(s.mcpJobStagingLeases, jobID)
	}
}

func (s *AppService) mcpStagingLeaseOwner(jobID string) string {
	if s == nil {
		return ""
	}
	s.mcpJobMu.Lock()
	jobID = strings.TrimSpace(jobID)
	lease := s.mcpJobLeases[jobID]
	attempt := lease.Attempt
	if attempt <= 0 {
		if job, ok := s.mcpJobs[jobID]; ok {
			attempt = job.Attempt
		}
	}
	s.mcpJobMu.Unlock()
	lease.Attempt = attempt
	return s.mcpStagingLeaseOwnerForLease(jobID, lease)
}

func (s *AppService) mcpStagingLeaseOwnerForLease(jobID string, lease mcpJobLease) string {
	if s == nil {
		return ""
	}
	jobID = strings.TrimSpace(jobID)
	workerID := strings.TrimSpace(lease.Owner)
	if workerID == "" {
		s.mcpJobMu.Lock()
		workerID = strings.TrimSpace(s.mcpWorkerID)
		s.mcpJobMu.Unlock()
	}
	if workerID == "" {
		workerID = "unknown-worker"
	}
	return fmt.Sprintf("mcp-job:%s:%s:%d", workerID, jobID, lease.Attempt)
}

func (s *AppService) mcpStagingLeaseStillTracked(jobID, uploadID string, expected mcpStagingLease) bool {
	return s.mcpStagingLeaseStillTrackedForLease(jobID, uploadID, expected)
}

func (s *AppService) mcpStagingLeaseStillTrackedForLease(jobID, uploadID string, expected mcpStagingLease) bool {
	if s == nil {
		return false
	}
	s.mcpJobMu.Lock()
	defer s.mcpJobMu.Unlock()
	current, ok := s.mcpJobStagingLeases[strings.TrimSpace(jobID)][strings.TrimSpace(uploadID)]
	return ok && current == expected
}

func isMCPStagingLeaseCompletionError(err error) bool {
	if err == nil {
		return false
	}
	switch strings.TrimSpace(err.Error()) {
	case "staged upload not found", "staged upload is not being processed", "staged upload is not available":
		return true
	default:
		return false
	}
}

func (s *AppService) renewMCPJobStagingLeases(jobID string) bool {
	if s == nil {
		return true
	}
	lease, ok := s.currentMCPJobLease(jobID)
	if ok {
		return s.renewMCPJobStagingLeasesForLease(jobID, lease)
	}
	return s.renewMCPJobStagingLeasesForLease(jobID, mcpJobLease{})
}

func (s *AppService) renewMCPJobStagingLeasesForLease(jobID string, expectedLease mcpJobLease) bool {
	if s == nil || s.staging == nil {
		return true
	}
	if validMCPJobLease(expectedLease) {
		if err := s.ensureMCPJobLease(jobID, expectedLease); err != nil {
			return false
		}
	}
	expectedStagingOwner := ""
	if validMCPJobLease(expectedLease) {
		expectedStagingOwner = s.mcpStagingLeaseOwnerForLease(jobID, expectedLease)
	}
	leaseDuration := mcpJobStagingLeaseDuration
	if !validMCPJobLease(expectedLease) {
		// Keep the legacy helper's behavior for non-job callers and older tests;
		// real MCP workers always pass a valid parent lease and use the shorter
		// staging lease above.
		leaseDuration = mcpJobLeaseDuration
	}
	s.mcpJobMu.Lock()
	job, jobExists := s.mcpJobs[jobID]
	tracked := make(map[string]mcpStagingLease, len(s.mcpJobStagingLeases[jobID]))
	for uploadID, lease := range s.mcpJobStagingLeases[jobID] {
		if validMCPJobLease(expectedLease) && (lease.JobAttempt != 0 && lease.JobAttempt != expectedLease.Attempt || lease.Owner != expectedStagingOwner) {
			continue
		}
		tracked[uploadID] = lease
	}
	s.mcpJobMu.Unlock()
	if jobExists && isMCPJobTerminalStatus(job.Status) {
		return true
	}
	for uploadID, lease := range tracked {
		if err := s.staging.RenewProcessingLease(uploadID, lease.Owner, lease.Attempt, leaseDuration); err != nil {
			if isMCPStagingLeaseCompletionError(err) {
				continue
			}
			// The worker may have completed and forgotten this lease after the
			// heartbeat snapshot was taken. Do not turn that expected race into a
			// cancellation; a still-tracked lease error remains a real fencing or
			// storage failure and must stop the worker.
			if !s.mcpStagingLeaseStillTrackedForLease(jobID, uploadID, lease) {
				continue
			}
			log.Printf("failed to renew staged upload lease %s for MCP job %s: %v", uploadID, jobID, err)
			return false
		}
	}
	return true
}

func (s *AppService) releaseMCPJobStagingLeases(jobID string) {
	if s == nil {
		return
	}
	lease, ok := s.currentMCPJobLease(jobID)
	if ok {
		s.releaseMCPJobStagingLeasesForLease(jobID, lease)
		return
	}
	s.releaseMCPJobStagingLeasesForLease(jobID, mcpJobLease{})
}

func (s *AppService) releaseMCPJobStagingLeasesForLease(jobID string, expectedLease mcpJobLease) {
	if s == nil || s.staging == nil {
		return
	}
	expectedStagingOwner := ""
	if validMCPJobLease(expectedLease) {
		expectedStagingOwner = s.mcpStagingLeaseOwnerForLease(jobID, expectedLease)
	}
	s.mcpJobMu.Lock()
	tracked := make(map[string]mcpStagingLease, len(s.mcpJobStagingLeases[jobID]))
	for uploadID, lease := range s.mcpJobStagingLeases[jobID] {
		if validMCPJobLease(expectedLease) && (lease.JobAttempt != 0 && lease.JobAttempt != expectedLease.Attempt || lease.Owner != expectedStagingOwner) {
			continue
		}
		tracked[uploadID] = lease
	}
	s.mcpJobMu.Unlock()
	for uploadID, lease := range tracked {
		if err := s.staging.ReleaseWithLeaseAttempt(uploadID, lease.Owner, lease.Attempt); err != nil && !isMCPStagingLeaseCompletionError(err) {
			log.Printf("failed to release staged upload lease %s for MCP job %s: %v", uploadID, jobID, err)
		}
		s.forgetMCPStagingLeaseForJob(jobID, uploadID, lease.Owner, lease.Attempt, lease.JobAttempt)
	}
}

func (s *AppService) completeMCPJob(jobID, status string, progress int, summary string, result map[string]any, errorMessage string) {
	lease, _ := s.currentMCPJobLease(jobID)
	s.completeMCPJobWithLease(jobID, lease, status, progress, summary, result, errorMessage)
}

func (s *AppService) completeMCPJobWithLease(jobID string, expectedLease mcpJobLease, status string, progress int, summary string, result map[string]any, errorMessage string) {
	if status == "cancelled" && s.isMCPJobsShuttingDown() {
		return
	}
	s.mcpJobMu.Lock()
	defer s.mcpJobMu.Unlock()
	job, ok := s.mcpJobs[jobID]
	if !ok {
		return
	}
	if validMCPJobLease(expectedLease) {
		current, exists := s.mcpJobLeases[jobID]
		if !exists || !mcpJobLeaseMatches(current, expectedLease) {
			return
		}
	}
	if isMCPJobTerminalStatus(job.Status) {
		return
	}
	var resultPersistenceErr error
	if s.mcpJobStore != nil {
		// Oversized results are reduced to a bounded summary by the store
		// serializer. Only an actually unserializable result is a persistence
		// failure; result size must not rewrite the task's business outcome.
		job.Result, resultPersistenceErr = prepareMCPJobResult(result)
		if resultPersistenceErr != nil {
			log.Printf("MCP job %s result cannot be persisted: %v", jobID, resultPersistenceErr)
			status = "failed"
			progress = 100
			summary = "任务结果无法持久化。"
			errorMessage = "job result could not be persisted"
			job.Result = nil
			job.Resumable = false
		}
	} else {
		job.Result = sanitizeMCPJobResult(result)
	}
	job.Status = status
	job.Progress = progress
	job.Summary = redactMCPJobMessage(summary)
	job.Error = PublicMCPJobError(errors.New(errorMessage))
	job.ErrorCode = classifyMCPJobErrorCode(status, errorMessage)
	job.Retryable = status == "failed" && job.Resumable && job.RetryCount < mcpJobMaxRetries
	if resultPersistenceErr != nil {
		job.ErrorCode = "result_persistence_failed"
		job.Retryable = false
	}
	if status == "cancelled" {
		job.Resumable = false
		job.Warnings = appendMCPJobWarning(job.Warnings, mcpJobCancelWarning)
	}
	if job.RecoveryState == "recovering" {
		job.RecoveryState = "recovered"
	}
	job.NextAction = ""
	job.UpdatedAt = util.NowRFC3339()
	job.CompletedAt = job.UpdatedAt
	if !s.persistMCPJobLockedWithLease(job, true, expectedLease) {
		return
	}
	if s.mcpJobStore != nil && validMCPJobLease(expectedLease) {
		if err := s.mcpJobStore.ReleaseRecoverySlot(jobID, expectedLease.Owner, expectedLease.Attempt); err != nil {
			log.Printf("failed to release MCP job recovery slot %s: %v", jobID, err)
		}
	}
	s.mcpJobs[jobID] = job
	delete(s.mcpJobCancels, jobID)
	delete(s.mcpJobLeases, jobID)
	delete(s.mcpJobStagingLeases, jobID)
}

func publicMCPJob(job model.MCPJob) model.MCPJob {
	job.Summary = redactMCPJobMessage(job.Summary)
	job.Error = PublicMCPJobError(errors.New(job.Error))
	job.Warnings = append([]string(nil), job.Warnings...)
	for index := range job.Warnings {
		job.Warnings[index] = PublicMCPJobError(errors.New(job.Warnings[index]))
	}
	job.Result = sanitizeMCPJobResult(job.Result)
	return job
}

// PublicMCPJobError keeps the job API useful for callers while preventing
// storage paths, dependency URLs, and implementation details from crossing
// the HTTP or MCP boundary.
func PublicMCPJobError(err error) string {
	if err == nil {
		return ""
	}
	message := strings.TrimSpace(err.Error())
	if message == "" {
		return ""
	}
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "not owned by this principal"):
		return "job is not owned by this principal"
	case strings.Contains(lower, "job not found") || strings.Contains(lower, "mcp job not found"):
		return "job not found"
	case strings.Contains(lower, "knowledge base") && strings.Contains(lower, "not found"):
		return "knowledge base not found"
	case strings.Contains(lower, "document") && strings.Contains(lower, "not found"):
		return "document not found"
	case strings.Contains(lower, "staged upload") && strings.Contains(lower, "not found"):
		return "staged upload not found"
	case strings.Contains(lower, "not found"):
		return "resource not found"
	case strings.Contains(lower, "cannot be retried"):
		return "job cannot be retried"
	case strings.Contains(lower, "another retry"):
		return "another retry is already running"
	case strings.Contains(lower, "persist") || strings.Contains(lower, "sqlite") || strings.Contains(lower, "job store"):
		return "job state persistence is temporarily unavailable"
	default:
		return redactMCPJobMessage(message)
	}
}

func classifyMCPJobErrorCode(status, errorMessage string) string {
	if status == "cancelled" {
		return "cancelled"
	}
	if status != "failed" {
		return ""
	}
	message := strings.ToLower(strings.TrimSpace(errorMessage))
	switch {
	case strings.Contains(message, "not found"):
		return "not_found"
	case strings.Contains(message, "invalid"), strings.Contains(message, "between"):
		return "invalid_argument"
	case strings.Contains(message, "required"), strings.Contains(message, "unsupported"):
		return "invalid_argument"
	case strings.Contains(message, "timeout"), strings.Contains(message, "deadline"):
		return "timeout"
	case strings.Contains(message, "qdrant"), strings.Contains(message, "ollama"), strings.Contains(message, "connection"):
		return "dependency_unavailable"
	default:
		return "internal_error"
	}
}

func (s *AppService) persistMCPJobLocked(job model.MCPJob, clearLease bool) bool {
	if s == nil {
		return false
	}
	lease := s.mcpJobLeases[job.ID]
	return s.persistMCPJobLockedWithLease(job, clearLease, lease)
}

func (s *AppService) persistMCPJobLockedWithLease(job model.MCPJob, clearLease bool, expectedLease mcpJobLease) bool {
	if s == nil || s.mcpJobStore == nil {
		return true
	}
	lease := s.mcpJobLeases[job.ID]
	expectedOwner := lease.Owner
	expectedAttempt := lease.Attempt
	if validMCPJobLease(expectedLease) {
		current, exists := s.mcpJobLeases[job.ID]
		if !exists || !mcpJobLeaseMatches(current, expectedLease) {
			return false
		}
		lease = expectedLease
		expectedOwner = expectedLease.Owner
		expectedAttempt = expectedLease.Attempt
	}
	if expectedAttempt == 0 {
		expectedAttempt = job.Attempt
	}
	record := mcpJobStoreRecord{
		Job:            job,
		Descriptor:     s.mcpJobDescriptors[job.ID],
		LeaseOwner:     lease.Owner,
		LeaseExpiresAt: lease.ExpiresAt,
	}
	if clearLease {
		record.LeaseOwner = ""
		record.LeaseExpiresAt = ""
	}
	var updated bool
	var err error
	if clearLease {
		updated, err = s.mcpJobStore.Update(record, expectedOwner, expectedAttempt)
	} else {
		updated, err = s.mcpJobStore.UpdateState(record, expectedOwner, expectedAttempt)
	}
	if err != nil {
		log.Printf("failed to persist MCP job %s: %v", job.ID, err)
		s.recordMCPJobPersistenceFailure()
		return false
	}
	if !updated {
		log.Printf("MCP job %s lease is no longer owned by this worker", job.ID)
		s.recordMCPJobPersistenceFailure()
		return false
	}
	return true
}

func isMCPJobTerminalStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case "succeeded", "failed", "cancelled":
		return true
	default:
		return false
	}
}

func appendMCPJobWarning(warnings []string, warning string) []string {
	warning = strings.TrimSpace(warning)
	if warning == "" {
		return warnings
	}
	for _, item := range warnings {
		if item == warning {
			return warnings
		}
	}
	return append(warnings, warning)
}

func (s *AppService) pruneMCPJobsLocked() {
	if len(s.mcpJobs) <= 50 {
		return
	}
	terminal := make([]model.MCPJob, 0, len(s.mcpJobs))
	for _, job := range s.mcpJobs {
		if isMCPJobTerminalStatus(job.Status) {
			terminal = append(terminal, job)
		}
	}
	sort.Slice(terminal, func(i, j int) bool {
		return terminal[i].UpdatedAt < terminal[j].UpdatedAt
	})
	removeCount := len(s.mcpJobs) - 50
	if removeCount > len(terminal) {
		removeCount = len(terminal)
	}
	for _, job := range terminal {
		if s.hasMCPJobChildLocked(job.ID) {
			continue
		}
		if removeCount <= 0 {
			break
		}
		delete(s.mcpJobs, job.ID)
		delete(s.mcpJobCancels, job.ID)
		delete(s.mcpJobRetries, job.ID)
		delete(s.mcpJobRetrying, job.ID)
		removeCount--
	}
}

func (s *AppService) hasMCPJobChildLocked(parentJobID string) bool {
	parentJobID = strings.TrimSpace(parentJobID)
	if parentJobID == "" {
		return false
	}
	for _, job := range s.mcpJobs {
		if strings.TrimSpace(job.ParentJobID) == parentJobID {
			return true
		}
	}
	return false
}

func cloneMCPJob(job model.MCPJob) model.MCPJob {
	if job.Result != nil {
		result := make(map[string]any, len(job.Result))
		for key, value := range job.Result {
			result[key] = value
		}
		job.Result = result
	}
	job.Warnings = append([]string(nil), job.Warnings...)
	return job
}

func validateMCPJobTextFileName(fileName string, cfg model.AppConfig) error {
	normalizedName, err := util.NormalizeFilename(fileName)
	if err != nil {
		return err
	}
	ext := strings.ToLower(filepath.Ext(normalizedName))
	allowed := map[string]struct{}{
		".txt": {},
		".md":  {},
		".csv": {},
	}
	if _, ok := allowed[ext]; !ok {
		if ext == "" {
			return fmt.Errorf("unsupported text upload type: missing extension, allowed types are .txt, .md, .csv")
		}
		return fmt.Errorf("unsupported text upload type: %s, allowed types are .txt, .md, .csv", ext)
	}
	if IsSensitiveStructuredFileExtension(ext) && !IsLocalOllamaConfig(cfg.Chat, cfg.Embedding) {
		return fmt.Errorf("sensitive structured file type %s requires local ollama for both chat and embedding", ext)
	}
	return nil
}

func IsSensitiveStructuredFileExtension(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".csv", ".xlsx":
		return true
	default:
		return false
	}
}

func IsLocalOllamaConfig(chat model.ChatConfig, embedding model.EmbeddingConfig) bool {
	return strings.EqualFold(strings.TrimSpace(chat.Provider), "ollama") && strings.EqualFold(strings.TrimSpace(embedding.Provider), "ollama")
}

func (s *AppService) hasSensitiveStructuredDocuments() bool {
	if s == nil || s.state == nil {
		return false
	}

	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()
	for _, kb := range s.state.KnowledgeBases {
		for _, document := range kb.Documents {
			if IsSensitiveStructuredFileExtension(filepath.Ext(document.Name)) {
				return true
			}
		}
	}
	return false
}

func (s *AppService) defaultBaseURL(provider string) string {
	if provider == "ollama" {
		return s.serverConfig.OllamaBaseURL
	}
	return s.serverConfig.OllamaBaseURL + "/v1"
}

func (s *AppService) UpdateConfig(req model.ConfigUpdateRequest) (model.AppConfig, error) {
	s.state.Mu.RLock()
	previousConfig := s.state.Config
	s.state.Mu.RUnlock()

	chatProvider := strings.TrimSpace(req.Chat.Provider)
	chatBaseURL := strings.TrimSpace(req.Chat.BaseURL)
	chatModel := strings.TrimSpace(req.Chat.Model)
	chatAPIKey := strings.TrimSpace(req.Chat.APIKey)
	if req.Chat.ClearAPIKey {
		chatAPIKey = ""
	} else if chatAPIKey == "" && req.Chat.APIKeyConfigured {
		chatAPIKey = strings.TrimSpace(previousConfig.Chat.APIKey)
	}

	if chatProvider == "" || chatModel == "" {
		return model.AppConfig{}, fmt.Errorf("chat provider and model are required")
	}
	if chatBaseURL == "" {
		chatBaseURL = s.defaultBaseURL(chatProvider)
	}
	if req.Chat.Temperature < 0 || req.Chat.Temperature > 2 {
		return model.AppConfig{}, fmt.Errorf("chat temperature must be between 0 and 2")
	}
	knowledgeTemperature := req.Chat.KnowledgeTemperature
	if knowledgeTemperature == 0 {
		knowledgeTemperature = defaultKnowledgeTemperature
	}
	if knowledgeTemperature < defaultKnowledgeTemperature || knowledgeTemperature > maxKnowledgeTemperature {
		return model.AppConfig{}, fmt.Errorf("knowledge temperature must be between 0.1 and 0.5")
	}

	embedProvider := strings.TrimSpace(req.Embedding.Provider)
	embedBaseURL := strings.TrimSpace(req.Embedding.BaseURL)
	embedModel := strings.TrimSpace(req.Embedding.Model)
	embedAPIKey := strings.TrimSpace(req.Embedding.APIKey)
	if req.Embedding.ClearAPIKey {
		embedAPIKey = ""
	} else if embedAPIKey == "" && req.Embedding.APIKeyConfigured {
		embedAPIKey = strings.TrimSpace(previousConfig.Embedding.APIKey)
	}

	if embedProvider == "" || embedModel == "" {
		return model.AppConfig{}, fmt.Errorf("embedding provider and model are required")
	}
	if embedBaseURL == "" {
		embedBaseURL = s.defaultBaseURL(embedProvider)
	}

	contextMessageLimit := req.Chat.ContextMessageLimit
	if contextMessageLimit <= 0 {
		contextMessageLimit = 12
	}
	if contextMessageLimit > 100 {
		return model.AppConfig{}, fmt.Errorf("context message limit must be between 1 and 100")
	}

	mcpBasePath := defaultMCPBasePath(req.MCP.BasePath)
	mcpToken := strings.TrimSpace(req.MCP.Token)
	if mcpToken == "" && req.MCP.TokenConfigured {
		mcpToken = strings.TrimSpace(previousConfig.MCP.Token)
	}
	if mcpToken == "" {
		mcpToken = generateMCPToken()
	}

	nextConfig := model.AppConfig{
		Chat: model.ChatConfig{
			Provider:             chatProvider,
			BaseURL:              chatBaseURL,
			Model:                chatModel,
			APIKey:               chatAPIKey,
			APIKeyConfigured:     chatAPIKey != "",
			Temperature:          req.Chat.Temperature,
			KnowledgeTemperature: knowledgeTemperature,
			ContextMessageLimit:  contextMessageLimit,
		},
		Embedding: model.EmbeddingConfig{
			Provider:         embedProvider,
			BaseURL:          embedBaseURL,
			Model:            embedModel,
			APIKey:           embedAPIKey,
			APIKeyConfigured: embedAPIKey != "",
		},
		MCP: model.MCPConfig{
			Enabled:            req.MCP.Enabled,
			BasePath:           mcpBasePath,
			Token:              mcpToken,
			TokenConfigured:    mcpToken != "",
			LegacyTokenEnabled: s.serverConfig.EnableMCPLegacyToken,
		},
		Retrieval: normalizeRetrievalConfig(req.Retrieval, s.serverConfig),
	}
	if err := validateRetrievalConfig(nextConfig.Retrieval); err != nil {
		return model.AppConfig{}, err
	}
	if s.hasSensitiveStructuredDocuments() && !IsLocalOllamaConfig(nextConfig.Chat, nextConfig.Embedding) {
		return model.AppConfig{}, fmt.Errorf("sensitive structured documents require local ollama for both chat and embedding")
	}

	s.state.Mu.Lock()
	s.state.Config = nextConfig
	s.state.Mu.Unlock()

	if err := s.saveState(); err != nil {
		s.state.Mu.Lock()
		s.state.Config = previousConfig
		s.state.Mu.Unlock()
		return model.AppConfig{}, err
	}
	s.invalidateSemanticCache()
	return nextConfig, nil
}

func (s *AppService) ResetMCPToken() (model.MCPConfig, error) {
	if s == nil {
		return model.MCPConfig{}, fmt.Errorf("app service is nil")
	}
	if !s.serverConfig.EnableMCPLegacyToken {
		return model.MCPConfig{}, fmt.Errorf("mcp legacy token authentication is disabled")
	}

	s.state.Mu.Lock()
	previousConfig := s.state.Config
	nextConfig := s.state.Config
	nextConfig.MCP.Enabled = s.serverConfig.EnableMCP
	nextConfig.MCP.BasePath = defaultMCPBasePath(nextConfig.MCP.BasePath)
	nextConfig.MCP.Token = generateMCPToken()
	nextConfig.MCP.TokenConfigured = true
	nextConfig.MCP.LegacyTokenEnabled = s.serverConfig.EnableMCPLegacyToken
	s.state.Config = nextConfig
	s.state.Mu.Unlock()

	if err := s.saveState(); err != nil {
		s.state.Mu.Lock()
		s.state.Config = previousConfig
		s.state.Mu.Unlock()
		return model.MCPConfig{}, err
	}

	return nextConfig.MCP, nil
}

func (s *AppService) ListKnowledgeBases() []model.KnowledgeBase {
	s.state.Mu.RLock()
	knowledgeBases := make([]model.KnowledgeBase, 0, len(s.state.KnowledgeBases))
	for _, kb := range s.state.KnowledgeBases {
		knowledgeBases = append(knowledgeBases, publicKnowledgeBase(kb))
	}
	s.state.Mu.RUnlock()

	sort.Slice(knowledgeBases, func(i, j int) bool {
		return knowledgeBases[i].CreatedAt > knowledgeBases[j].CreatedAt
	})

	return knowledgeBases
}

func (s *AppService) CreateKnowledgeBase(req model.KnowledgeBaseInput) (model.KnowledgeBase, error) {
	if strings.TrimSpace(req.Name) == "" {
		return model.KnowledgeBase{}, fmt.Errorf("knowledge base name is required")
	}

	knowledgeBase := model.KnowledgeBase{
		ID:                  util.NextID("kb"),
		Name:                strings.TrimSpace(req.Name),
		Description:         strings.TrimSpace(req.Description),
		Tags:                normalizeKnowledgeBaseTags(req.Tags),
		Documents:           []model.Document{},
		CreatedAt:           time.Now().UTC().Format(time.RFC3339),
		UpdatedAt:           time.Now().UTC().Format(time.RFC3339),
		CurrentIndexVersion: currentIndexVersion,
	}
	cleanupTask := newIndexCleanupTask(indexCleanupTypeCollection, knowledgeBase.ID)
	qdrantEnabled := s.qdrant != nil && s.qdrant.IsEnabled()
	if qdrantEnabled {
		// Persist the cleanup intent before creating the external collection. A
		// crash between these two operations leaves a durable, harmless delete
		// task instead of an untracked Qdrant collection.
		s.state.Mu.Lock()
		s.state.IndexCleanupTasks = appendIndexCleanupTaskLocked(s.state.IndexCleanupTasks, cleanupTask)
		s.state.Mu.Unlock()
		if err := s.saveState(); err != nil {
			s.state.Mu.Lock()
			s.state.IndexCleanupTasks, _ = removeIndexCleanupTaskLocked(s.state.IndexCleanupTasks, cleanupTask.ID)
			s.state.Mu.Unlock()
			return model.KnowledgeBase{}, err
		}
	}

	if err := s.ensureKnowledgeBaseCollection(knowledgeBase.ID); err != nil {
		if qdrantEnabled {
			if cleanupErr := s.executeIndexCleanupTask(cleanupTask); cleanupErr != nil {
				s.recordIndexCleanupFailure(cleanupTask.ID, cleanupErr, time.Now().UTC())
			} else if cleanupErr := s.removeIndexCleanupTask(cleanupTask.ID); cleanupErr != nil {
				log.Printf("failed to remove knowledge base creation cleanup task %s: %v", cleanupTask.ID, cleanupErr)
			}
		}
		return model.KnowledgeBase{}, err
	}

	s.state.Mu.Lock()
	s.state.KnowledgeBases[knowledgeBase.ID] = knowledgeBase
	if qdrantEnabled {
		s.state.IndexCleanupTasks, _ = removeIndexCleanupTaskLocked(s.state.IndexCleanupTasks, cleanupTask.ID)
	}
	s.state.Mu.Unlock()

	if err := s.saveState(); err != nil {
		s.state.Mu.Lock()
		delete(s.state.KnowledgeBases, knowledgeBase.ID)
		if qdrantEnabled {
			s.state.IndexCleanupTasks = appendIndexCleanupTaskLocked(s.state.IndexCleanupTasks, cleanupTask)
		}
		s.state.Mu.Unlock()
		// Keep the already persisted outbox entry when possible. The external
		// collection can then be removed after restart even if this write failed.
		_ = s.saveState()
		return model.KnowledgeBase{}, err
	}

	return knowledgeBase, nil
}

func (s *AppService) DeleteKnowledgeBase(id string) (int, error) {
	s.state.Mu.Lock()
	if _, ok := s.state.KnowledgeBases[id]; !ok {
		s.state.Mu.Unlock()
		return 0, fmt.Errorf("knowledge base not found")
	}

	removedKnowledgeBase := s.state.KnowledgeBases[id]
	delete(s.state.KnowledgeBases, id)
	if s.state.EvalDatasets == nil {
		s.state.EvalDatasets = map[string]model.EvalDataset{}
	}
	if s.state.EvalRuns == nil {
		s.state.EvalRuns = map[string]model.RunEvalDatasetResponse{}
	}
	removedEvalDatasets := make(map[string]model.EvalDataset)
	for datasetID, dataset := range s.state.EvalDatasets {
		if dataset.KnowledgeBaseID == id {
			removedEvalDatasets[datasetID] = dataset
			delete(s.state.EvalDatasets, datasetID)
		}
	}
	removedEvalRuns := make(map[string]model.RunEvalDatasetResponse)
	for runID, run := range s.state.EvalRuns {
		if run.KnowledgeBaseID == id {
			removedEvalRuns[runID] = run
			delete(s.state.EvalRuns, runID)
		}
	}
	cleanupTask := newIndexCleanupTask(indexCleanupTypeKnowledgeBase, id)
	cleanupTask.DocumentIDs = make([]string, 0, len(removedKnowledgeBase.Documents))
	cleanupTask.SourcePaths = make([]string, 0, len(removedKnowledgeBase.Documents))
	for _, document := range removedKnowledgeBase.Documents {
		cleanupTask.DocumentIDs = append(cleanupTask.DocumentIDs, strings.TrimSpace(document.ID))
		cleanupTask.SourcePaths = append(cleanupTask.SourcePaths, strings.TrimSpace(document.Path))
	}
	s.state.IndexCleanupTasks = appendIndexCleanupTaskLocked(s.state.IndexCleanupTasks, cleanupTask)
	remaining := len(s.state.KnowledgeBases)
	s.state.Mu.Unlock()

	if err := s.saveState(); err != nil {
		s.state.Mu.Lock()
		s.state.KnowledgeBases[id] = removedKnowledgeBase
		for datasetID, dataset := range removedEvalDatasets {
			s.state.EvalDatasets[datasetID] = dataset
		}
		for runID, run := range removedEvalRuns {
			s.state.EvalRuns[runID] = run
		}
		s.state.IndexCleanupTasks, _ = removeIndexCleanupTaskLocked(s.state.IndexCleanupTasks, cleanupTask.ID)
		s.state.Mu.Unlock()
		return remaining, err
	}

	if err := s.executeIndexCleanupTask(cleanupTask); err != nil {
		s.recordIndexCleanupFailure(cleanupTask.ID, err, time.Now().UTC())
		return remaining, err
	}
	if err := s.removeIndexCleanupTask(cleanupTask.ID); err != nil {
		return remaining, err
	}

	s.invalidateSemanticCache()
	return remaining, nil
}

func (s *AppService) GetKnowledgeBaseDocuments(id string) ([]model.Document, error) {
	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()

	kb, ok := s.state.KnowledgeBases[id]
	if !ok {
		return nil, fmt.Errorf("knowledge base not found")
	}

	documents := make([]model.Document, len(kb.Documents))
	for index, document := range kb.Documents {
		documents[index] = publicDocument(document)
	}
	return documents, nil
}

// GetDocumentIndexStatus returns persisted index fields without reading or
// reparsing the source file. Status polling should not perform document work.
func (s *AppService) GetDocumentIndexStatus(knowledgeBaseID, documentID string) (model.Document, error) {
	document, err := s.findDocument(knowledgeBaseID, documentID)
	if err != nil {
		return model.Document{}, err
	}
	return publicDocument(document), nil
}

type DocumentDetailOptions struct {
	IncludeFullContent bool
	IncludeAllChunks   bool
}

const (
	vectorCountSourceActual        = "actual"
	vectorCountSourceUnknown       = "unknown"
	vectorCountSourceNotApplicable = "not_applicable"

	vectorCountStatusOK                = "ok"
	vectorCountStatusError             = "error"
	vectorCountStatusCollectionMissing = "collection_missing"
	vectorCountStatusDimensionMismatch = "dimension_mismatch"
	vectorCountStatusSparseMismatch    = "sparse_vectors_missing"
	vectorCountStatusNotApplicable     = "not_applicable"
)

type documentVectorHealth struct {
	Count     int
	Status    string
	Source    string
	ErrorCode string
}

type knowledgeBaseQdrantHealth struct {
	Status           string
	CollectionStatus string
	ErrorCode        string
	Collection       QdrantCollectionHealth
}

func notApplicableVectorHealth() documentVectorHealth {
	return documentVectorHealth{
		Status: vectorCountStatusNotApplicable,
		Source: vectorCountSourceNotApplicable,
	}
}

func (s *AppService) GetDocumentDetail(knowledgeBaseID, documentID, focusChunkID string) (model.DocumentDetailResponse, error) {
	return s.GetDocumentDetailWithOptions(knowledgeBaseID, documentID, focusChunkID, DocumentDetailOptions{})
}

func (s *AppService) GetDocumentDetailWithOptions(knowledgeBaseID, documentID, focusChunkID string, options DocumentDetailOptions) (model.DocumentDetailResponse, error) {
	return s.GetDocumentDetailWithContext(context.Background(), knowledgeBaseID, documentID, focusChunkID, options)
}

func (s *AppService) GetDocumentDetailWithContext(ctx context.Context, knowledgeBaseID, documentID, focusChunkID string, options DocumentDetailOptions) (model.DocumentDetailResponse, error) {
	ctx = normalizeServiceContext(ctx)
	if err := ctx.Err(); err != nil {
		return model.DocumentDetailResponse{}, err
	}
	document, err := s.findDocument(knowledgeBaseID, documentID)
	if err != nil {
		return model.DocumentDetailResponse{}, err
	}
	if err := ctx.Err(); err != nil {
		return model.DocumentDetailResponse{}, err
	}

	content, contentSource, err := s.resolveDocumentContentWithContext(ctx, document)
	if err != nil {
		return model.DocumentDetailResponse{}, err
	}

	chunks := s.rag.BuildDocumentChunks(document, content)
	if err := ctx.Err(); err != nil {
		return model.DocumentDetailResponse{}, err
	}
	vectorHealth := s.documentVectorHealth(ctx, knowledgeBaseID, document, s.inspectKnowledgeBaseQdrantHealth(ctx, knowledgeBaseID))
	if err := ctx.Err(); err != nil {
		return model.DocumentDetailResponse{}, err
	}
	return buildDocumentDetailResponse(s, document, content, contentSource, chunks, focusChunkID, options, vectorHealth), nil
}

func (s *AppService) GetKnowledgeBaseHealth(knowledgeBaseID string) (model.KnowledgeBaseHealthResponse, error) {
	return s.GetKnowledgeBaseHealthWithContext(context.Background(), knowledgeBaseID)
}

func (s *AppService) GetKnowledgeBaseHealthWithContext(ctx context.Context, knowledgeBaseID string) (model.KnowledgeBaseHealthResponse, error) {
	ctx = normalizeServiceContext(ctx)
	knowledgeBaseID = strings.TrimSpace(knowledgeBaseID)
	if knowledgeBaseID == "" {
		return model.KnowledgeBaseHealthResponse{}, fmt.Errorf("knowledge base id is required")
	}
	if s == nil || s.state == nil {
		return model.KnowledgeBaseHealthResponse{}, fmt.Errorf("app service is nil")
	}

	s.state.Mu.RLock()
	kb, ok := s.state.KnowledgeBases[knowledgeBaseID]
	s.state.Mu.RUnlock()
	if !ok {
		return model.KnowledgeBaseHealthResponse{}, fmt.Errorf("knowledge base not found")
	}

	qdrantHealth := s.inspectKnowledgeBaseQdrantHealth(ctx, knowledgeBaseID)
	metrics := model.KnowledgeBaseHealthMetrics{
		DocumentCount:          len(kb.Documents),
		QdrantEnabled:          s.qdrant != nil && s.qdrant.IsEnabled(),
		QdrantStatus:           qdrantHealth.Status,
		QdrantCollectionStatus: qdrantHealth.CollectionStatus,
		QdrantCollectionExists: qdrantHealth.Collection.Exists,
		QdrantPointCount:       qdrantHealth.Collection.PointCount,
		QdrantPointCountKnown:  qdrantHealth.Collection.PointCountKnown,
		ExpectedVectorSize:     s.qdrantVectorSize(),
		QdrantVectorSize:       qdrantHealth.Collection.DenseVectorSize,
		QdrantSparseEnabled:    qdrantHealth.Collection.SparseVectorConfigured,
		VectorCountStatus:      vectorCountStatusNotApplicable,
		VectorCountSource:      vectorCountSourceNotApplicable,
	}
	documents := make([]model.KnowledgeBaseDocumentHealth, 0, len(kb.Documents))
	needsReindexCount := 0
	indexedVectorCount := 0
	indexedVectorChecks := 0
	vectorCheckFailed := false
	for _, document := range kb.Documents {
		if err := ctx.Err(); err != nil {
			return model.KnowledgeBaseHealthResponse{}, err
		}
		vectorHealth := s.documentVectorHealth(ctx, knowledgeBaseID, document, qdrantHealth)
		item := s.buildKnowledgeBaseDocumentHealthWithContext(ctx, document, vectorHealth)
		if err := ctx.Err(); err != nil {
			return model.KnowledgeBaseHealthResponse{}, err
		}
		documents = append(documents, item)

		switch document.Status {
		case "indexed":
			metrics.IndexedCount++
		case "processing":
			metrics.ProcessingCount++
		}
		if documentIndexErrorCode(document) != "" || document.Status == "failed" {
			metrics.FailedCount++
		}
		if !item.RawContentAvailable {
			metrics.EmptyContentCount++
		}
		if item.NeedsReindex {
			needsReindexCount++
		}
		if document.Status == "indexed" && metrics.QdrantEnabled {
			indexedVectorChecks++
			if item.VectorCountSource == vectorCountSourceActual {
				indexedVectorCount += item.VectorCount
			} else {
				vectorCheckFailed = true
			}
		}
		metrics.ChunkCount += item.ChunkCount
		metrics.SummaryChunkCount += item.SummaryChunkCount
		metrics.StructuredRowCount += item.StructuredRowCount
		metrics.RawContentChars += item.RawContentChars
		if isLaterRFC3339(item.IndexedAt, metrics.LastIndexedAt) {
			metrics.LastIndexedAt = item.IndexedAt
		}
	}
	if indexedVectorChecks > 0 {
		metrics.VectorCount = indexedVectorCount
		if vectorCheckFailed {
			metrics.VectorCountSource = vectorCountSourceUnknown
			if metrics.QdrantStatus == vectorCountStatusOK {
				metrics.VectorCountStatus = vectorCountStatusError
				metrics.VectorCountErrorCode = "qdrant_count_failed"
			} else {
				metrics.VectorCountStatus = metrics.QdrantStatus
				metrics.VectorCountErrorCode = qdrantHealth.ErrorCode
			}
		} else {
			metrics.VectorCountSource = vectorCountSourceActual
			metrics.VectorCountStatus = vectorCountStatusOK
		}
	}

	score := knowledgeBaseHealthScore(metrics, needsReindexCount)
	status := knowledgeBaseHealthStatus(score, metrics, needsReindexCount)
	return model.KnowledgeBaseHealthResponse{
		KnowledgeBaseID:     kb.ID,
		Name:                kb.Name,
		Status:              status,
		Score:               score,
		CurrentIndexVersion: currentKnowledgeBaseIndexVersion(kb),
		Metrics:             metrics,
		Recommendations:     knowledgeBaseHealthRecommendations(metrics, needsReindexCount),
		Documents:           documents,
		IndexHistory:        publicIndexRunRecords(kb.IndexHistory),
	}, nil
}

func (s *AppService) inspectKnowledgeBaseQdrantHealth(ctx context.Context, knowledgeBaseID string) knowledgeBaseQdrantHealth {
	health := knowledgeBaseQdrantHealth{
		Status:           vectorCountStatusNotApplicable,
		CollectionStatus: "disabled",
	}
	if s == nil || s.qdrant == nil || !s.qdrant.IsEnabled() {
		return health
	}

	collection, err := s.qdrant.InspectCollection(ctx, knowledgeBaseID)
	if err != nil {
		health.Status = vectorCountStatusError
		health.CollectionStatus = "unavailable"
		health.ErrorCode = qdrantHealthErrorCode(err)
		return health
	}
	health.Collection = collection
	if !collection.Exists {
		health.Status = vectorCountStatusCollectionMissing
		health.CollectionStatus = "missing"
		health.ErrorCode = "qdrant_collection_missing"
		return health
	}
	health.CollectionStatus = strings.TrimSpace(collection.Status)
	if health.CollectionStatus == "" {
		health.CollectionStatus = "present"
	}
	if strings.EqualFold(collection.Status, "red") {
		health.Status = "collection_unhealthy"
		health.ErrorCode = "qdrant_collection_unhealthy"
		return health
	}
	if !collection.DenseVectorConfigured {
		health.Status = vectorCountStatusError
		health.ErrorCode = "qdrant_dense_vector_missing"
		return health
	}
	if expected := s.qdrantVectorSize(); expected > 0 && collection.DenseVectorSize != expected {
		health.Status = vectorCountStatusDimensionMismatch
		health.ErrorCode = "qdrant_vector_dimension_mismatch"
		return health
	}
	if s.serverConfig.EnableHybridSearch && !collection.SparseVectorConfigured {
		health.Status = vectorCountStatusSparseMismatch
		health.ErrorCode = "qdrant_sparse_vector_missing"
		return health
	}
	health.Status = vectorCountStatusOK
	return health
}

func (s *AppService) documentVectorHealth(ctx context.Context, knowledgeBaseID string, document model.Document, qdrantHealth knowledgeBaseQdrantHealth) documentVectorHealth {
	if document.Status != "indexed" || qdrantHealth.Status == vectorCountStatusNotApplicable {
		return notApplicableVectorHealth()
	}
	if qdrantHealth.Status != vectorCountStatusOK {
		return documentVectorHealth{
			Status:    qdrantHealth.Status,
			Source:    vectorCountSourceUnknown,
			ErrorCode: qdrantHealth.ErrorCode,
		}
	}

	filter := s.withCurrentIndexFenceFilter(knowledgeBaseID, documentFilter(document.ID), document.ID)
	count, err := s.qdrant.CountPointsByFilter(ctx, knowledgeBaseID, filter)
	if err != nil {
		return documentVectorHealth{
			Status:    vectorCountStatusError,
			Source:    vectorCountSourceUnknown,
			ErrorCode: qdrantHealthErrorCode(err),
		}
	}
	return documentVectorHealth{
		Count:  count,
		Status: vectorCountStatusOK,
		Source: vectorCountSourceActual,
	}
}

func qdrantHealthErrorCode(err error) string {
	var requestErr *qdrantRequestError
	if errors.As(err, &requestErr) {
		switch requestErr.StatusCode {
		case 401, 403:
			return "qdrant_unauthorized"
		case 408, 429:
			return "qdrant_rate_limited_or_timeout"
		case 500, 502, 503, 504:
			return "qdrant_unavailable"
		}
	}
	return "qdrant_unavailable"
}

func (s *AppService) buildKnowledgeBaseDocumentHealth(document model.Document, vectorHealth documentVectorHealth) model.KnowledgeBaseDocumentHealth {
	return s.buildKnowledgeBaseDocumentHealthWithContext(context.Background(), document, vectorHealth)
}

func (s *AppService) buildKnowledgeBaseDocumentHealthWithContext(ctx context.Context, document model.Document, vectorHealth documentVectorHealth) model.KnowledgeBaseDocumentHealth {
	errorCode := documentIndexErrorCode(document)
	item := model.KnowledgeBaseDocumentHealth{
		DocumentID:           document.ID,
		DocumentName:         document.Name,
		Status:               document.Status,
		IndexedAt:            document.IndexedAt,
		IndexError:           publicIndexError(errorCode),
		IndexErrorCode:       errorCode,
		IndexVersion:         document.IndexVersion,
		ChunkCount:           document.ChunkCount,
		VectorCount:          vectorHealth.Count,
		VectorCountStatus:    vectorHealth.Status,
		VectorCountSource:    vectorHealth.Source,
		VectorCountErrorCode: vectorHealth.ErrorCode,
		EmbeddingIndexStatus: embeddingIndexCompatibilityStatus(
			document,
			embeddingConfigFingerprint(s.currentEmbeddingConfig(), s.qdrantVectorSize()),
		),
	}

	content, _, err := s.resolveDocumentContentWithContext(ctx, document)
	if err == nil {
		item.RawContentChars = len([]rune(content))
		item.RawContentAvailable = strings.TrimSpace(content) != ""
		if s != nil && s.rag != nil {
			chunks := s.rag.BuildDocumentChunks(document, content)
			item.ChunkCount = len(chunks)
			for _, chunk := range chunks {
				if chunk.Kind == "structured_summary" {
					item.SummaryChunkCount++
				}
				if chunk.Kind == "structured_row" {
					item.StructuredRowCount++
				}
			}
		}
	} else {
		item.Recommendation = "无法读取原始文件，建议检查文件是否仍存在后重新上传。"
	}

	item.NeedsReindex = documentNeedsReindex(document, item)
	switch item.EmbeddingIndexStatus {
	case embeddingIndexStatusUnverified:
		item.NeedsReindex = true
		item.Recommendation = strings.TrimSpace(item.Recommendation + " Embedding 索引来源未记录，无法确认与当前模型兼容；请重建索引。")
	case embeddingIndexStatusMismatch:
		item.NeedsReindex = true
		item.Recommendation = strings.TrimSpace(item.Recommendation + " Embedding 配置与当前索引不一致；请重建索引后再进行语义检索。")
	}
	if item.Recommendation == "" {
		item.Recommendation = documentHealthRecommendation(document, item)
	}
	return item
}

func (s *AppService) findDocument(knowledgeBaseID, documentID string) (model.Document, error) {
	knowledgeBaseID = strings.TrimSpace(knowledgeBaseID)
	documentID = strings.TrimSpace(documentID)
	if knowledgeBaseID == "" {
		return model.Document{}, fmt.Errorf("knowledge base id is required")
	}
	if documentID == "" {
		return model.Document{}, fmt.Errorf("document id is required")
	}

	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()
	kb, ok := s.state.KnowledgeBases[knowledgeBaseID]
	if !ok {
		return model.Document{}, fmt.Errorf("knowledge base not found")
	}
	for _, document := range kb.Documents {
		if document.ID == documentID {
			return document, nil
		}
	}
	return model.Document{}, fmt.Errorf("document not found")
}

func (s *AppService) ResolveKnowledgeBaseID(candidate string) (string, error) {
	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()

	candidate = strings.TrimSpace(candidate)
	if candidate != "" {
		if _, ok := s.state.KnowledgeBases[candidate]; !ok {
			return "", fmt.Errorf("knowledge base not found")
		}
		return candidate, nil
	}

	for id := range s.state.KnowledgeBases {
		return id, nil
	}

	return "", fmt.Errorf("knowledge base not found")
}

func (s *AppService) AddDocument(knowledgeBaseID string, document model.Document) (model.Document, error) {
	return s.addDocumentWithContext(context.Background(), knowledgeBaseID, document)
}

func (s *AppService) addDocumentWithContext(ctx context.Context, knowledgeBaseID string, document model.Document) (model.Document, error) {
	ctx = normalizeServiceContext(ctx)
	if err := s.ensureIndexOperationLease(ctx); err != nil {
		return model.Document{}, err
	}
	document = enrichDocumentGovernance(document)
	s.state.Mu.Lock()
	kb, ok := s.state.KnowledgeBases[knowledgeBaseID]
	if !ok {
		s.state.Mu.Unlock()
		return model.Document{}, fmt.Errorf("knowledge base not found")
	}
	if existing, duplicate := findDuplicateDocument(kb.Documents, document); duplicate {
		s.state.Mu.Unlock()
		return model.Document{}, &DuplicateDocumentError{Existing: existing}
	}
	originalDocuments := append([]model.Document(nil), kb.Documents...)
	kb.Documents = append([]model.Document{document}, kb.Documents...)
	s.state.KnowledgeBases[knowledgeBaseID] = kb
	if err := s.ensureIndexOperationLease(ctx); err != nil {
		kb.Documents = originalDocuments
		s.state.KnowledgeBases[knowledgeBaseID] = kb
		s.state.Mu.Unlock()
		return model.Document{}, err
	}
	s.state.Mu.Unlock()
	if err := s.saveState(); err != nil {
		s.state.Mu.Lock()
		currentKB := s.state.KnowledgeBases[knowledgeBaseID]
		filtered := make([]model.Document, 0, len(currentKB.Documents))
		for _, item := range currentKB.Documents {
			if item.ID != document.ID {
				filtered = append(filtered, item)
			}
		}
		currentKB.Documents = filtered
		s.state.KnowledgeBases[knowledgeBaseID] = currentKB
		s.state.Mu.Unlock()
		return model.Document{}, err
	}
	return document, nil
}

func (s *AppService) updateDocument(knowledgeBaseID string, nextDocument model.Document) error {
	return s.updateDocumentWithContext(context.Background(), knowledgeBaseID, nextDocument)
}

func (s *AppService) updateDocumentWithContext(ctx context.Context, knowledgeBaseID string, nextDocument model.Document) error {
	ctx = normalizeServiceContext(ctx)
	if err := s.ensureIndexOperationLease(ctx); err != nil {
		return err
	}
	s.state.Mu.Lock()
	kb, ok := s.state.KnowledgeBases[knowledgeBaseID]
	if !ok {
		s.state.Mu.Unlock()
		return fmt.Errorf("knowledge base not found")
	}
	originalDocuments := append([]model.Document(nil), kb.Documents...)
	updated := false
	for index, document := range kb.Documents {
		if document.ID == nextDocument.ID {
			if incomingFence := strings.TrimSpace(nextDocument.IndexFence); incomingFence != "" {
				currentFence := strings.TrimSpace(document.IndexFence)
				if currentFence != "" && currentFence != incomingFence {
					s.state.Mu.Unlock()
					return ErrMCPJobLeaseLost
				}
			}
			kb.Documents[index] = nextDocument
			updated = true
			break
		}
	}
	if !updated {
		s.state.Mu.Unlock()
		return fmt.Errorf("document not found")
	}
	s.state.KnowledgeBases[knowledgeBaseID] = kb
	if err := s.ensureIndexOperationLease(ctx); err != nil {
		kb.Documents = originalDocuments
		s.state.KnowledgeBases[knowledgeBaseID] = kb
		s.state.Mu.Unlock()
		return err
	}
	s.state.Mu.Unlock()
	return s.saveState()
}

func (s *AppService) DeleteDocument(knowledgeBaseID, documentID string) (model.Document, error) {
	removedDocument, err := s.findDocument(knowledgeBaseID, documentID)
	if err != nil {
		return model.Document{}, err
	}
	removedDocument = enrichDocumentGovernance(removedDocument)
	if removedDocument.DeletionPending {
		return removedDocument, ErrDocumentDeletionPending
	}
	reservation, err := s.reserveDocumentIndex(context.Background(), removedDocument)
	if err != nil {
		return model.Document{}, err
	}
	defer reservation()

	s.state.Mu.Lock()
	kb, ok := s.state.KnowledgeBases[knowledgeBaseID]
	if !ok {
		s.state.Mu.Unlock()
		return model.Document{}, fmt.Errorf("knowledge base not found")
	}

	documentIndex := -1
	for index, document := range kb.Documents {
		if document.ID == documentID {
			documentIndex = index
			break
		}
	}
	if documentIndex < 0 {
		s.state.Mu.Unlock()
		return model.Document{}, fmt.Errorf("document not found")
	}

	originalDocuments := append([]model.Document(nil), kb.Documents...)
	markedDocument := kb.Documents[documentIndex]
	markedDocument.DeletionPending = true
	kb.Documents[documentIndex] = markedDocument
	s.state.KnowledgeBases[knowledgeBaseID] = kb
	cleanupTask := newIndexCleanupTask(indexCleanupTypeDocument, knowledgeBaseID)
	cleanupTask.DocumentID = documentID
	cleanupTask.SourcePaths = []string{strings.TrimSpace(removedDocument.Path)}
	s.state.IndexCleanupTasks = appendIndexCleanupTaskLocked(s.state.IndexCleanupTasks, cleanupTask)
	s.state.Mu.Unlock()

	if err := s.saveState(); err != nil {
		s.state.Mu.Lock()
		kb.Documents = originalDocuments
		s.state.KnowledgeBases[knowledgeBaseID] = kb
		s.state.IndexCleanupTasks, _ = removeIndexCleanupTaskLocked(s.state.IndexCleanupTasks, cleanupTask.ID)
		s.state.Mu.Unlock()
		return model.Document{}, err
	}

	if err := s.executeIndexCleanupTask(cleanupTask); err != nil {
		s.recordIndexCleanupFailure(cleanupTask.ID, err, time.Now().UTC())
		removedDocument.DeletionPending = true
		return removedDocument, &IndexCleanupError{Err: err}
	}

	if err := s.finalizeDocumentCleanup(cleanupTask); err != nil {
		s.recordIndexCleanupFailure(cleanupTask.ID, err, time.Now().UTC())
		return removedDocument, &IndexCleanupError{Err: err}
	}
	return removedDocument, nil
}

func (s *AppService) BuildRetrievalContext(req model.ChatCompletionRequest) (string, []map[string]string, error) {
	return s.BuildRetrievalContextWithContext(context.Background(), req)
}

func (s *AppService) BuildRetrievalContextWithContext(ctx context.Context, req model.ChatCompletionRequest) (string, []map[string]string, error) {
	return s.retrievalBoundary().BuildContext(ctx, req)
}

func (s *AppService) EvaluateRetrieve(req model.ChatCompletionRequest) ([]RetrievedChunk, error) {
	return s.EvaluateRetrieveWithContext(context.Background(), req)
}

func (s *AppService) EvaluateRetrieveWithContext(ctx context.Context, req model.ChatCompletionRequest) ([]RetrievedChunk, error) {
	return s.retrievalBoundary().Evaluate(ctx, req)
}

func (s *AppService) DebugRetrieve(req model.RetrievalDebugRequest) (model.RetrievalDebugResponse, error) {
	return s.DebugRetrieveWithContext(context.Background(), req)
}

func (s *AppService) DebugRetrieveWithContext(ctx context.Context, req model.RetrievalDebugRequest) (model.RetrievalDebugResponse, error) {
	return s.retrievalBoundary().Debug(ctx, req)
}

func (s *AppService) CurrentEmbeddingConfig() model.EmbeddingModelConfig {
	if s == nil {
		return model.EmbeddingModelConfig{}
	}
	return s.currentEmbeddingConfig()
}

func (s *AppService) CurrentChatConfig() model.ChatModelConfig {
	if s == nil {
		return model.ChatModelConfig{}
	}
	return s.currentChatConfig()
}

func (s *AppService) KnowledgeTemperature() float64 {
	if s == nil {
		return defaultKnowledgeTemperature
	}
	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()
	return normalizeKnowledgeTemperature(s.state.Config.Chat.KnowledgeTemperature)
}

func (s *AppService) ServerConfig() model.ServerConfig {
	if s == nil {
		return model.ServerConfig{}
	}
	return s.serverConfig
}

func (s *AppService) BuildChatContext(req model.ChatCompletionRequest, relevantDocumentIDs []string) (string, []map[string]string, error) {
	knowledgeScope, err := ResolveKnowledgeScope(req.KnowledgeScope, req.KnowledgeBaseID, req.DocumentID)
	if err != nil {
		return "", nil, err
	}
	if knowledgeScope == KnowledgeScopeNone {
		return "", nil, nil
	}

	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()

	if req.DocumentID != "" {
		if req.KnowledgeBaseID != "" {
			kb, ok := s.state.KnowledgeBases[req.KnowledgeBaseID]
			if !ok {
				return "", nil, fmt.Errorf("knowledge base not found")
			}
			for _, document := range kb.Documents {
				if document.ID == req.DocumentID {
					return fmt.Sprintf("当前问答范围为文档《%s》，所属知识库为“%s”。文档摘要：%s", document.Name, kb.Name, document.ContentPreview), []map[string]string{{
						"knowledgeBaseId": kb.ID,
						"documentId":      document.ID,
						"documentName":    document.Name,
					}}, nil
				}
			}
			return "", nil, fmt.Errorf("document does not belong to knowledge base")
		}

		var matchedKnowledgeBase *model.KnowledgeBase
		var matchedDocument *model.Document
		for _, kb := range s.state.KnowledgeBases {
			for _, document := range kb.Documents {
				if document.ID == req.DocumentID {
					if matchedDocument != nil {
						return "", nil, fmt.Errorf("document id is ambiguous; knowledgeBaseId is required")
					}
					kbCopy := kb
					documentCopy := document
					matchedKnowledgeBase = &kbCopy
					matchedDocument = &documentCopy
				}
			}
		}
		if matchedDocument == nil || matchedKnowledgeBase == nil {
			return "", nil, fmt.Errorf("document not found")
		}
		return fmt.Sprintf("当前问答范围为文档《%s》，所属知识库为“%s”。文档摘要：%s", matchedDocument.Name, matchedKnowledgeBase.Name, matchedDocument.ContentPreview), []map[string]string{{
			"knowledgeBaseId": matchedKnowledgeBase.ID,
			"documentId":      matchedDocument.ID,
			"documentName":    matchedDocument.Name,
		}}, nil
	}

	if req.KnowledgeBaseID != "" {
		kb, ok := s.state.KnowledgeBases[req.KnowledgeBaseID]
		if !ok {
			return "", nil, fmt.Errorf("knowledge base not found")
		}

		relevantIDs := make(map[string]struct{}, len(relevantDocumentIDs))
		for _, documentID := range relevantDocumentIDs {
			if documentID = strings.TrimSpace(documentID); documentID != "" {
				relevantIDs[documentID] = struct{}{}
			}
		}

		summaryLines := []string{fmt.Sprintf("当前问答范围为知识库“%s”，其中包含 %d 份文档。", kb.Name, len(kb.Documents))}
		previewDocuments := make([]model.Document, 0, minInt(len(relevantIDs), 3))
		for _, document := range kb.Documents {
			if _, ok := relevantIDs[document.ID]; !ok {
				continue
			}
			previewDocuments = append(previewDocuments, document)
			if len(previewDocuments) >= 3 {
				break
			}
		}
		if len(previewDocuments) > 0 {
			summaryLines = append(summaryLines, "文档概览：")
			for _, document := range previewDocuments {
				preview := truncateRunes(strings.TrimSpace(document.ContentPreview), 120)
				if preview == "" {
					preview = "暂无内容预览"
				}
				summaryLines = append(summaryLines, fmt.Sprintf("- %s：%s", document.Name, preview))
			}
		}

		return strings.Join(summaryLines, "\n"), nil, nil
	}

	if len(s.state.KnowledgeBases) == 0 {
		return "当前系统中尚未创建知识库。", nil, nil
	}

	kbNames := make([]string, 0, len(s.state.KnowledgeBases))
	for _, kb := range s.state.KnowledgeBases {
		kbNames = append(kbNames, kb.Name)
	}
	sort.Strings(kbNames)

	return "当前已显式限定为全部知识库检索。当前知识库包括：" + strings.Join(kbNames, "、"), nil, nil
}

func (s *AppService) ensureKnowledgeBaseCollection(knowledgeBaseID string) error {
	return s.ensureKnowledgeBaseCollectionWithContext(context.Background(), knowledgeBaseID)
}

func (s *AppService) ensureKnowledgeBaseCollectionWithContext(ctx context.Context, knowledgeBaseID string) error {
	if s.qdrant == nil || !s.qdrant.IsEnabled() {
		return nil
	}
	if err := s.ensureIndexOperationLease(ctx); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(normalizeServiceContext(ctx), 5*time.Second)
	defer cancel()

	if err := s.qdrant.EnsureCollection(ctx, knowledgeBaseID); err != nil {
		return fmt.Errorf("ensure qdrant collection for knowledge base %s: %w", knowledgeBaseID, err)
	}
	return s.ensureIndexOperationLease(ctx)
}

func (s *AppService) deleteKnowledgeBaseCollection(knowledgeBaseID string) error {
	if s.qdrant == nil || !s.qdrant.IsEnabled() {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := s.qdrant.DeleteCollection(ctx, knowledgeBaseID); err != nil {
		return fmt.Errorf("delete qdrant collection for knowledge base %s: %w", knowledgeBaseID, err)
	}

	return nil
}

func (s *AppService) currentEmbeddingConfig() model.EmbeddingModelConfig {
	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()

	return model.EmbeddingModelConfig{
		Provider: strings.TrimSpace(s.state.Config.Embedding.Provider),
		BaseURL:  strings.TrimSpace(s.state.Config.Embedding.BaseURL),
		Model:    strings.TrimSpace(s.state.Config.Embedding.Model),
		APIKey:   strings.TrimSpace(s.state.Config.Embedding.APIKey),
	}
}

func (s *AppService) currentChatConfig() model.ChatModelConfig {
	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()

	contextMessageLimit := s.state.Config.Chat.ContextMessageLimit
	if contextMessageLimit <= 0 {
		contextMessageLimit = 12
	}

	return model.ChatModelConfig{
		Provider:            strings.TrimSpace(s.state.Config.Chat.Provider),
		BaseURL:             strings.TrimSpace(s.state.Config.Chat.BaseURL),
		Model:               strings.TrimSpace(s.state.Config.Chat.Model),
		APIKey:              strings.TrimSpace(s.state.Config.Chat.APIKey),
		Temperature:         s.state.Config.Chat.Temperature,
		ContextMessageLimit: contextMessageLimit,
	}
}

func normalizeKnowledgeTemperature(value float64) float64 {
	if value < defaultKnowledgeTemperature {
		return defaultKnowledgeTemperature
	}
	if value > maxKnowledgeTemperature {
		return maxKnowledgeTemperature
	}
	return value
}

func (s *AppService) resolveEmbeddingConfig(req model.ChatCompletionRequest) model.EmbeddingModelConfig {
	cfg := req.Embedding
	cfg.Provider = strings.TrimSpace(cfg.Provider)
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.Model = strings.TrimSpace(cfg.Model)
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	if cfg.Provider != "" && cfg.BaseURL != "" && cfg.Model != "" {
		if cfg.APIKey == "" {
			stored := s.currentEmbeddingConfig()
			if sameModelEndpoint(cfg.Provider, cfg.BaseURL, stored.Provider, stored.BaseURL) {
				cfg.APIKey = stored.APIKey
			}
		}
		return cfg
	}
	return s.currentEmbeddingConfig()
}

func (s *AppService) resolveChatConfig(req model.ChatCompletionRequest) model.ChatModelConfig {
	cfg := req.Config
	cfg.Provider = strings.TrimSpace(cfg.Provider)
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.Model = strings.TrimSpace(cfg.Model)
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	if cfg.Provider != "" && cfg.BaseURL != "" && cfg.Model != "" {
		if cfg.APIKey == "" {
			stored := s.currentChatConfig()
			if sameModelEndpoint(cfg.Provider, cfg.BaseURL, stored.Provider, stored.BaseURL) {
				cfg.APIKey = stored.APIKey
			}
		}
		if cfg.ContextMessageLimit <= 0 {
			cfg.ContextMessageLimit = s.currentChatConfig().ContextMessageLimit
		}
		return cfg
	}
	return s.currentChatConfig()
}

func sameModelEndpoint(provider, baseURL, storedProvider, storedBaseURL string) bool {
	return strings.EqualFold(strings.TrimSpace(provider), strings.TrimSpace(storedProvider)) &&
		strings.TrimRight(strings.TrimSpace(baseURL), "/") == strings.TrimRight(strings.TrimSpace(storedBaseURL), "/")
}

func (s *AppService) ContextMessageLimit() int {
	if s == nil {
		return 12
	}
	limit := s.currentChatConfig().ContextMessageLimit
	if limit <= 0 {
		return 12
	}
	return limit
}

func (s *AppService) SaveConversation(req model.SaveConversationRequest) (*model.Conversation, error) {
	if s == nil {
		return nil, fmt.Errorf("app service is nil")
	}
	if s.chatHistory == nil {
		return nil, fmt.Errorf("chat history store is not configured")
	}
	conversationID := strings.TrimSpace(req.ID)
	if conversationID == "" {
		return nil, fmt.Errorf("conversation id is required")
	}
	if err := s.validateKnowledgeScope(req.KnowledgeBaseID, req.DocumentID); err != nil {
		return nil, err
	}
	knowledgeScope, err := ResolveKnowledgeScope(req.KnowledgeScope, req.KnowledgeBaseID, req.DocumentID)
	if err != nil {
		return nil, err
	}
	existing, err := s.chatHistory.GetConversation(conversationID)
	if err != nil {
		return nil, err
	}
	if existing != nil && !conversationScopesEqual(
		existing.KnowledgeScope,
		existing.KnowledgeBaseID,
		existing.DocumentID,
		knowledgeScope,
		req.KnowledgeBaseID,
		req.DocumentID,
	) {
		return nil, fmt.Errorf(
			"%w: existing knowledgeScope=%q knowledgeBaseId=%q documentId=%q, requested knowledgeScope=%q knowledgeBaseId=%q documentId=%q",
			ErrConversationScopeMismatch,
			existing.KnowledgeScope,
			existing.KnowledgeBaseID,
			existing.DocumentID,
			knowledgeScope,
			strings.TrimSpace(req.KnowledgeBaseID),
			strings.TrimSpace(req.DocumentID),
		)
	}
	if existing != nil && existing.ScopeVersion < conversationScopeVersion {
		return nil, fmt.Errorf("%w: create a new conversation before continuing", ErrConversationScopeUpgradeNeeded)
	}
	messages := cloneStoredMessages(req.Messages)
	if len(messages) == 0 {
		return nil, fmt.Errorf("conversation messages cannot be empty")
	}
	createdAt := normalizeTimestamp(messages[0].CreatedAt)
	updatedAt := normalizeTimestamp(messages[len(messages)-1].CreatedAt)
	conversation := model.Conversation{
		ID:              conversationID,
		Title:           strings.TrimSpace(req.Title),
		KnowledgeBaseID: strings.TrimSpace(req.KnowledgeBaseID),
		DocumentID:      strings.TrimSpace(req.DocumentID),
		KnowledgeScope:  knowledgeScope,
		ScopeVersion:    conversationScopeVersion,
		CreatedAt:       createdAt,
		UpdatedAt:       updatedAt,
		Messages:        messages,
	}
	if conversation.Title == "" {
		conversation.Title = buildConversationTitle(messages)
	}
	if err := s.chatHistory.SaveConversation(conversation); err != nil {
		return nil, err
	}
	return &conversation, nil
}

func (s *AppService) ValidateChatRequestScope(req model.ChatCompletionRequest) error {
	if s == nil {
		return fmt.Errorf("app service is nil")
	}
	if err := s.validateKnowledgeScope(req.KnowledgeBaseID, req.DocumentID); err != nil {
		return err
	}
	knowledgeScope, err := ResolveKnowledgeScope(req.KnowledgeScope, req.KnowledgeBaseID, req.DocumentID)
	if err != nil {
		return err
	}
	conversationID := strings.TrimSpace(req.ConversationID)
	if conversationID == "" || s.chatHistory == nil {
		return nil
	}
	existing, err := s.chatHistory.GetConversation(conversationID)
	if err != nil {
		return err
	}
	if existing == nil {
		return nil
	}
	if existing.ScopeVersion < conversationScopeVersion {
		return fmt.Errorf("%w: create a new conversation before continuing", ErrConversationScopeUpgradeNeeded)
	}
	if !conversationScopesEqual(
		existing.KnowledgeScope,
		existing.KnowledgeBaseID,
		existing.DocumentID,
		knowledgeScope,
		req.KnowledgeBaseID,
		req.DocumentID,
	) {
		return fmt.Errorf(
			"%w: create a new conversation before changing knowledgeScope, knowledgeBaseId, or documentId",
			ErrConversationScopeMismatch,
		)
	}
	return nil
}

func (s *AppService) validateKnowledgeScope(knowledgeBaseID, documentID string) error {
	if s == nil || s.state == nil {
		return fmt.Errorf("app service is nil")
	}
	knowledgeBaseID = strings.TrimSpace(knowledgeBaseID)
	documentID = strings.TrimSpace(documentID)
	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()

	if knowledgeBaseID != "" {
		kb, ok := s.state.KnowledgeBases[knowledgeBaseID]
		if !ok {
			return fmt.Errorf("knowledge base not found")
		}
		if documentID == "" {
			return nil
		}
		for _, document := range kb.Documents {
			if document.ID == documentID {
				return nil
			}
		}
		return fmt.Errorf("document does not belong to knowledge base")
	}

	if documentID == "" {
		return nil
	}
	matches := 0
	for _, kb := range s.state.KnowledgeBases {
		for _, document := range kb.Documents {
			if document.ID == documentID {
				matches++
			}
		}
	}
	if matches == 0 {
		return fmt.Errorf("document not found")
	}
	if matches > 1 {
		return fmt.Errorf("document id is ambiguous; knowledgeBaseId is required")
	}
	return nil
}

func conversationScopesEqual(
	leftKnowledgeScope, leftKnowledgeBaseID, leftDocumentID,
	rightKnowledgeScope, rightKnowledgeBaseID, rightDocumentID string,
) bool {
	return normalizeStoredKnowledgeScope(leftKnowledgeScope, leftKnowledgeBaseID, leftDocumentID) ==
		normalizeStoredKnowledgeScope(rightKnowledgeScope, rightKnowledgeBaseID, rightDocumentID) &&
		strings.TrimSpace(leftKnowledgeBaseID) == strings.TrimSpace(rightKnowledgeBaseID) &&
		strings.TrimSpace(leftDocumentID) == strings.TrimSpace(rightDocumentID)
}

func (s *AppService) ListConversations() ([]model.ConversationListItem, error) {
	if s == nil {
		return nil, fmt.Errorf("app service is nil")
	}
	if s.chatHistory == nil {
		return []model.ConversationListItem{}, nil
	}
	items, err := s.chatHistory.ListConversations()
	if err != nil {
		return nil, err
	}
	sortConversationItems(items)
	return items, nil
}

func (s *AppService) GetConversation(id string) (*model.Conversation, error) {
	if s == nil {
		return nil, fmt.Errorf("app service is nil")
	}
	if s.chatHistory == nil {
		return nil, nil
	}
	return s.chatHistory.GetConversation(id)
}

func (s *AppService) DeleteConversation(id string) error {
	if s == nil {
		return fmt.Errorf("app service is nil")
	}
	if s.chatHistory == nil {
		return nil
	}
	return s.chatHistory.DeleteConversation(id)
}

func (s *AppService) EditMessage(conversationID, messageID string, req model.EditMessageRequest) (*model.Conversation, error) {
	if s == nil {
		return nil, fmt.Errorf("app service is nil")
	}
	if s.chatHistory == nil {
		return nil, fmt.Errorf("chat history store is not configured")
	}

	conversationID = strings.TrimSpace(conversationID)
	messageID = strings.TrimSpace(messageID)
	newContent := strings.TrimSpace(req.Content)

	if conversationID == "" {
		return nil, fmt.Errorf("conversation id is required")
	}
	if messageID == "" {
		return nil, fmt.Errorf("message id is required")
	}
	if newContent == "" {
		return nil, fmt.Errorf("message content cannot be empty")
	}

	conversation, err := s.chatHistory.GetConversation(conversationID)
	if err != nil {
		return nil, err
	}
	if conversation == nil {
		return nil, fmt.Errorf("conversation not found")
	}

	messageIndex := -1
	for i, msg := range conversation.Messages {
		if msg.ID == messageID {
			messageIndex = i
			break
		}
	}
	if messageIndex == -1 {
		return nil, fmt.Errorf("message not found")
	}

	conversation.Messages[messageIndex].Content = newContent
	conversation.Messages[messageIndex].CreatedAt = time.Now().UTC().Format(time.RFC3339)
	conversation.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	if err := s.chatHistory.SaveConversation(*conversation); err != nil {
		return nil, err
	}

	return conversation, nil
}

func (s *AppService) DeleteMessage(conversationID, messageID string) (*model.Conversation, error) {
	if s == nil {
		return nil, fmt.Errorf("app service is nil")
	}
	if s.chatHistory == nil {
		return nil, fmt.Errorf("chat history store is not configured")
	}

	conversationID = strings.TrimSpace(conversationID)
	messageID = strings.TrimSpace(messageID)

	if conversationID == "" {
		return nil, fmt.Errorf("conversation id is required")
	}
	if messageID == "" {
		return nil, fmt.Errorf("message id is required")
	}

	conversation, err := s.chatHistory.GetConversation(conversationID)
	if err != nil {
		return nil, err
	}
	if conversation == nil {
		return nil, fmt.Errorf("conversation not found")
	}
	if len(conversation.Messages) <= 1 {
		return nil, fmt.Errorf("cannot delete the last message")
	}

	messageIndex := -1
	for i, msg := range conversation.Messages {
		if msg.ID == messageID {
			messageIndex = i
			break
		}
	}
	if messageIndex == -1 {
		return nil, fmt.Errorf("message not found")
	}

	conversation.Messages = append(
		conversation.Messages[:messageIndex],
		conversation.Messages[messageIndex+1:]...,
	)
	conversation.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	if err := s.chatHistory.SaveConversation(*conversation); err != nil {
		return nil, err
	}

	return conversation, nil
}

func (s *AppService) ExportConversation(conversationID string) (string, error) {
	if s == nil {
		return "", fmt.Errorf("app service is nil")
	}
	if s.chatHistory == nil {
		return "", fmt.Errorf("chat history store is not configured")
	}

	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return "", fmt.Errorf("conversation id is required")
	}

	conversation, err := s.chatHistory.GetConversation(conversationID)
	if err != nil {
		return "", err
	}
	if conversation == nil {
		return "", fmt.Errorf("conversation not found")
	}

	var builder strings.Builder
	builder.WriteString("# ")
	builder.WriteString(conversation.Title)
	builder.WriteString("\n\n")

	if conversation.KnowledgeBaseID != "" || conversation.DocumentID != "" {
		builder.WriteString("**对话信息**\n\n")
		if conversation.KnowledgeBaseID != "" {
			builder.WriteString("- 知识库ID: ")
			builder.WriteString(conversation.KnowledgeBaseID)
			builder.WriteString("\n")
		}
		if conversation.DocumentID != "" {
			builder.WriteString("- 文档ID: ")
			builder.WriteString(conversation.DocumentID)
			builder.WriteString("\n")
		}
		builder.WriteString("- 创建时间: ")
		builder.WriteString(conversation.CreatedAt)
		builder.WriteString("\n")
		builder.WriteString("- 更新时间: ")
		builder.WriteString(conversation.UpdatedAt)
		builder.WriteString("\n\n")
	}

	builder.WriteString("---\n\n")

	for _, msg := range conversation.Messages {
		role := strings.TrimSpace(msg.Role)
		if role == "system" {
			continue
		}

		if role == "user" {
			builder.WriteString("## 用户\n\n")
		} else if role == "assistant" {
			builder.WriteString("## 助手\n\n")
		} else {
			builder.WriteString("## ")
			builder.WriteString(strings.Title(role))
			builder.WriteString("\n\n")
		}

		builder.WriteString(msg.Content)
		builder.WriteString("\n\n")

		if len(msg.Metadata) > 0 {
			if sources, ok := msg.Metadata["sources"].([]interface{}); ok && len(sources) > 0 {
				builder.WriteString("**来源**\n\n")
				for _, source := range sources {
					if sourceMap, ok := source.(map[string]interface{}); ok {
						if docName, ok := sourceMap["documentName"].(string); ok && docName != "" {
							builder.WriteString("- ")
							builder.WriteString(docName)
							builder.WriteString("\n")
						}
					}
				}
				builder.WriteString("\n")
			}
		}

		builder.WriteString("---\n\n")
	}

	return builder.String(), nil
}

func (s *AppService) SetReranker(reranker SemanticReranker) {
	s.reranker = reranker
}

func (s *AppService) SetQueryRewriter(rewriter QueryRewriter) {
	s.queryRewriter = rewriter
	if setter, ok := rewriter.(interface {
		SetChatConfigProvider(func() model.ChatModelConfig)
	}); ok {
		setter.SetChatConfigProvider(s.currentChatConfig)
	}
}

func (s *AppService) SetSemanticCache(cache *SemanticCache) {
	s.semanticCache = cache
}

func (s *AppService) invalidateSemanticCache() {
	if s == nil || s.semanticCache == nil {
		return
	}
	s.semanticCache.Clear()
}

func (s *AppService) SetContextCompressor(compressor ContextCompressor) {
	s.contextCompressor = compressor
	if setter, ok := compressor.(interface {
		SetChatConfigProvider(func() model.ChatModelConfig)
	}); ok {
		setter.SetChatConfigProvider(s.currentChatConfig)
	}
}

func (s *AppService) qdrantVectorSize() int {
	if s.qdrant != nil && s.qdrant.vectorSize > 0 {
		return s.qdrant.vectorSize
	}
	return 768
}

func (s *AppService) upsertDocumentChunks(knowledgeBaseID string, chunks []DocumentChunk, vectors [][]float64) error {
	return s.upsertDocumentChunksWithContext(context.Background(), knowledgeBaseID, chunks, vectors)
}

func (s *AppService) upsertDocumentChunksWithContext(ctx context.Context, knowledgeBaseID string, chunks []DocumentChunk, vectors [][]float64) error {
	return s.upsertDocumentChunksWithContextForOperation(ctx, indexOperation{Managed: false, KnowledgeBaseID: strings.TrimSpace(knowledgeBaseID)}, chunks, vectors)
}

func (s *AppService) upsertDocumentChunksWithContextForOperation(ctx context.Context, operation indexOperation, chunks []DocumentChunk, vectors [][]float64) error {
	ctx = normalizeServiceContext(ctx)
	if err := s.ensureIndexOperationActive(ctx, operation); err != nil {
		return err
	}
	if s == nil || s.qdrant == nil || !s.qdrant.IsEnabled() || len(chunks) == 0 {
		return nil
	}
	knowledgeBaseID := strings.TrimSpace(operation.KnowledgeBaseID)
	points := make([]QdrantPoint, 0, len(chunks))
	for index, chunk := range chunks {
		vector := make([]float64, s.qdrantVectorSize())
		if index < len(vectors) {
			copy(vector, vectors[index])
		}
		points = append(points, QdrantPoint{
			ID:     qdrantPointID(indexedChunkID(chunk)),
			Vector: qdrantPointVectors(vector, BuildSparseVector(chunk.Text)),
			Payload: map[string]any{
				"knowledge_base_id": chunk.KnowledgeBaseID,
				"document_id":       chunk.DocumentID,
				"document_name":     chunk.DocumentName,
				"chunk_id":          chunk.ID,
				"index_fence":       strings.TrimSpace(chunk.IndexFence),
				"evidence_id":       evidenceIDForChunk(chunk),
				"chunk_index":       chunk.Index,
				"chunk_kind":        chunk.Kind,
				"text":              chunk.Text,
				"char_start":        chunk.CharStart,
				"char_end":          chunk.CharEnd,
				"line_start":        chunk.LineStart,
				"line_end":          chunk.LineEnd,
				"table_row":         chunk.TableRow,
				"table_columns":     chunk.TableColumns,
			},
		})
	}

	ctx, cancel := context.WithTimeout(normalizeServiceContext(ctx), 10*time.Minute)
	defer cancel()
	if err := s.ensureIndexOperationActive(ctx, operation); err != nil {
		return err
	}
	if err := s.qdrant.UpsertPoints(ctx, knowledgeBaseID, points); err != nil {
		return fmt.Errorf("upsert qdrant points: %w", err)
	}
	return s.ensureIndexOperationActive(ctx, operation)
}

func (s *AppService) replaceDocumentChunks(knowledgeBaseID, documentID string, chunks []DocumentChunk, vectors [][]float64) error {
	return s.replaceDocumentChunksWithContext(context.Background(), knowledgeBaseID, documentID, chunks, vectors)
}

func (s *AppService) replaceDocumentChunksWithContext(ctx context.Context, knowledgeBaseID, documentID string, chunks []DocumentChunk, vectors [][]float64) error {
	_, err := s.replaceDocumentChunksWithContextReceipt(ctx, indexOperation{
		KnowledgeBaseID: strings.TrimSpace(knowledgeBaseID),
		DocumentID:      strings.TrimSpace(documentID),
		Fence:           strings.TrimSpace(indexFenceForContext(ctx)),
	}, chunks, vectors)
	return err
}

func (s *AppService) replaceDocumentChunksWithContextReceipt(ctx context.Context, operation indexOperation, chunks []DocumentChunk, vectors [][]float64) (indexGenerationReceipt, error) {
	receipt := indexGenerationReceipt{
		KnowledgeBaseID: operation.KnowledgeBaseID,
		DocumentID:      operation.DocumentID,
		Fence:           strings.TrimSpace(operation.Fence),
		PreviousFence:   strings.TrimSpace(operation.PreviousFence),
		SupersededFence: strings.TrimSpace(operation.SupersededFence),
	}
	ctx = normalizeServiceContext(ctx)
	if err := s.ensureIndexOperationActive(ctx, operation); err != nil {
		return receipt, err
	}
	if s == nil || s.qdrant == nil || !s.qdrant.IsEnabled() {
		return receipt, nil
	}

	if err := s.ensureKnowledgeBaseCollectionWithContext(ctx, operation.KnowledgeBaseID); err != nil {
		return receipt, err
	}

	ctx, cancel := context.WithTimeout(normalizeServiceContext(ctx), 10*time.Minute)
	defer cancel()
	indexFence := strings.TrimSpace(operation.Fence)
	if indexFence == "" && len(chunks) > 0 {
		indexFence = strings.TrimSpace(chunks[0].IndexFence)
	}
	receipt.Fence = indexFence
	if err := s.ensureIndexOperationActive(ctx, operation); err != nil {
		return receipt, err
	}
	previousPoints, err := s.qdrant.ScrollPointPayloadsByFilter(ctx, operation.KnowledgeBaseID, documentFilter(operation.DocumentID))
	if err != nil {
		return receipt, fmt.Errorf("inspect existing qdrant points for document %s: %w", operation.DocumentID, err)
	}
	if err := s.ensureIndexOperationActive(ctx, operation); err != nil {
		return receipt, err
	}
	previousPointIDs := make([]any, 0)
	supersededPointIDs := make([]any, 0)
	for _, point := range previousPoints {
		pointFence := strings.TrimSpace(payloadString(point.Payload, "index_fence", ""))
		if pointFence == strings.TrimSpace(operation.SupersededFence) && pointFence != "" && pointFence != indexFence {
			supersededPointIDs = append(supersededPointIDs, point.ID)
		} else if pointFence == strings.TrimSpace(operation.PreviousFence) && pointFence != indexFence {
			previousPointIDs = append(previousPointIDs, point.ID)
		}
	}
	receipt.PreviousPointIDs = uniqueIndexPointIDs(previousPointIDs)
	receipt.SupersededPointIDs = uniqueIndexPointIDs(supersededPointIDs)

	normalizedChunks := cloneDocumentChunks(chunks)
	for index := range normalizedChunks {
		if indexFence != "" {
			normalizedChunks[index].IndexFence = indexFence
		}
		receipt.WrittenPointIDs = append(receipt.WrittenPointIDs, qdrantPointID(indexedChunkID(normalizedChunks[index])))
	}
	if len(normalizedChunks) > 0 {
		if err := s.upsertDocumentChunksWithContextForOperation(ctx, operation, normalizedChunks, vectors); err != nil {
			return receipt, err
		}
	}
	if err := s.ensureIndexOperationActive(ctx, operation); err != nil {
		return receipt, err
	}

	currentIDs := make(map[string]struct{}, len(normalizedChunks))
	for _, chunk := range normalizedChunks {
		currentIDs[fmt.Sprint(qdrantPointID(indexedChunkID(chunk)))] = struct{}{}
	}
	staleIDs := make([]any, 0)
	for _, point := range previousPoints {
		pointFence := strings.TrimSpace(payloadString(point.Payload, "index_fence", ""))
		if pointFence != indexFence {
			continue
		}
		pointID := fmt.Sprint(point.ID)
		if _, exists := currentIDs[pointID]; !exists {
			staleIDs = append(staleIDs, point.ID)
		}
	}
	if err := s.ensureIndexOperationActive(ctx, operation); err != nil {
		return receipt, err
	}
	receipt.WrittenPointIDs = uniqueIndexPointIDs(receipt.WrittenPointIDs, staleIDs)
	if err := s.ensureIndexOperationActive(ctx, operation); err != nil {
		return receipt, err
	}
	if err := s.qdrant.DeletePointsByIDs(ctx, operation.KnowledgeBaseID, staleIDs); err != nil {
		return receipt, fmt.Errorf("delete stale qdrant points for document %s: %w", operation.DocumentID, err)
	}
	return receipt, s.ensureIndexOperationActive(ctx, operation)
}

func cloneDocumentChunks(chunks []DocumentChunk) []DocumentChunk {
	if chunks == nil {
		return nil
	}
	cloned := make([]DocumentChunk, len(chunks))
	for index, chunk := range chunks {
		cloned[index] = chunk
		cloned[index].TableColumns = append([]string(nil), chunk.TableColumns...)
	}
	return cloned
}

func (s *AppService) retrieveRelevantChunks(req model.ChatCompletionRequest, queryVector []float64) ([]RetrievedChunk, error) {
	return s.retrieveRelevantChunksWithContext(context.Background(), req, queryVector)
}

func (s *AppService) retrieveRelevantChunksWithContext(ctx context.Context, req model.ChatCompletionRequest, queryVector []float64) ([]RetrievedChunk, error) {
	if s.qdrant == nil || !s.qdrant.IsEnabled() {
		return nil, nil
	}

	knowledgeBaseIDs, err := s.resolveRetrievalKnowledgeBaseIDs(req)
	if err != nil {
		return nil, err
	}
	if len(knowledgeBaseIDs) == 0 {
		return nil, nil
	}
	req.Embedding = s.resolveEmbeddingConfig(req)
	if err := s.validateEmbeddingCompatibility(req, knowledgeBaseIDs); err != nil {
		return nil, err
	}
	cacheScope := s.retrievalCacheScope(req, knowledgeBaseIDs)

	query := latestUserMessage(req.Messages)
	params := s.resolveRetrievalParams(req)
	autoExpand := s.retrievalAutoExpandEnabled()
	ctx = normalizeServiceContext(ctx)

	var queryEmbedding []float32
	if s.semanticCache != nil {
		if len(queryVector) == 0 {
			embedCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			vectors, err := s.rag.EmbedTexts(embedCtx, s.resolveEmbeddingConfig(req), []string{query}, s.qdrantVectorSize())
			if err == nil && len(vectors) == 0 {
				err = fmt.Errorf("embedding api returned no vectors")
			}
			if err != nil {
				return nil, err
			}
			queryVector = vectors[0]
		}
		queryEmbedding = float64ToFloat32(queryVector)
		if entry, ok := s.semanticCache.Get(cacheScope, queryEmbedding); ok {
			cached := s.filterRetrievedChunksToScope(req, knowledgeBaseIDs, entry.Chunks)
			if len(cached) > 0 || len(entry.Chunks) == 0 {
				return cached, nil
			}
		}
	}

	if s.queryRewriteEnabledForRequest(req) {
		if setter, ok := s.queryRewriter.(interface {
			SetChatConfigProvider(func() model.ChatModelConfig)
		}); ok {
			setter.SetChatConfigProvider(func() model.ChatModelConfig {
				return s.resolveChatConfig(req)
			})
		}
		if setter, ok := s.queryRewriter.(interface {
			SetMaxVariants(int)
		}); ok {
			setter.SetMaxVariants(s.queryRewriteMaxVariantsForRequest(req))
		}
		history := recentConversationHistory(req.Messages, 3)
		rewriteStartedAt := time.Now()
		rewriteResult, err := s.queryRewriter.Rewrite(ctx, query, history)
		if err != nil {
			logRetrievalStageMetrics(req, query, "query_rewrite", rewriteStartedAt, map[string]any{
				"status": "error",
				"error":  err.Error(),
			})
		} else {
			logRetrievalStageMetrics(req, query, "query_rewrite", rewriteStartedAt, map[string]any{
				"status":  "ok",
				"queries": len(rewriteResult.RewrittenQueries),
			})
			queries := limitRetrievalQueries(
				mergeRetrievalQueries([]string{query}, rewriteResult.RewrittenQueries),
				maxMultiQuerySearchQueries,
			)
			embeddingConfig := s.resolveEmbeddingConfig(req)

			candidates := make([]RetrievedChunk, 0)
			seenChunkIDs := make(map[string]struct{})
			for _, knowledgeBaseID := range knowledgeBaseIDs {
				if !s.hasRetrievableDocuments(knowledgeBaseID, req.DocumentID) {
					continue
				}
				filter := map[string]any{}
				if documentID := strings.TrimSpace(req.DocumentID); documentID != "" {
					filter = map[string]any{
						"must": []map[string]any{{
							"key":   "document_id",
							"match": map[string]any{"value": documentID},
						}},
					}
				}
				filter = s.withCurrentIndexFenceFilter(knowledgeBaseID, filter, req.DocumentID)
				results, err := s.rag.MultiQuerySearchWithFilter(ctx, queries, knowledgeBaseID, params.candidateTopK, 0, embeddingConfig, filter)
				if err != nil {
					return nil, fmt.Errorf("multi query search qdrant collection %s: %w", knowledgeBaseID, err)
				}
				for _, item := range results {
					if strings.TrimSpace(req.DocumentID) != "" && item.DocumentID != req.DocumentID {
						continue
					}
					if _, exists := seenChunkIDs[item.ID]; exists {
						continue
					}
					seenChunkIDs[item.ID] = struct{}{}
					candidates = append(candidates, item)
				}
			}
			candidates = s.filterRetrievedChunksToScope(req, knowledgeBaseIDs, candidates)
			selected := s.applySelectionStrategy(req, query, ctx, candidates, params)

			if autoExpand && strings.TrimSpace(req.DocumentID) == "" && isLowConfidenceSelection(query, selected) {
				expandedCandidateTopK := params.candidateTopK * 2
				expandedCandidates := make([]RetrievedChunk, 0)
				seenChunkIDs = make(map[string]struct{})
				for _, knowledgeBaseID := range knowledgeBaseIDs {
					if !s.hasRetrievableDocuments(knowledgeBaseID, req.DocumentID) {
						continue
					}
					filter := map[string]any{}
					if documentID := strings.TrimSpace(req.DocumentID); documentID != "" {
						filter = map[string]any{
							"must": []map[string]any{{
								"key":   "document_id",
								"match": map[string]any{"value": documentID},
							}},
						}
					}
					filter = s.withCurrentIndexFenceFilter(knowledgeBaseID, filter, req.DocumentID)
					results, err := s.rag.MultiQuerySearchWithFilter(ctx, queries, knowledgeBaseID, expandedCandidateTopK, 0, embeddingConfig, filter)
					if err != nil {
						continue
					}
					for _, item := range results {
						if strings.TrimSpace(req.DocumentID) != "" && item.DocumentID != req.DocumentID {
							continue
						}
						if _, exists := seenChunkIDs[item.ID]; exists {
							continue
						}
						seenChunkIDs[item.ID] = struct{}{}
						expandedCandidates = append(expandedCandidates, item)
					}
				}
				expandedCandidates = s.filterRetrievedChunksToScope(req, knowledgeBaseIDs, expandedCandidates)
				if len(expandedCandidates) > 0 {
					expandedParams := params
					expandedParams.perDocumentLimit++
					expandedSelected := s.applySelectionStrategy(req, query, ctx, expandedCandidates, expandedParams)
					if selectionQuality(expandedSelected) > selectionQuality(selected) {
						selected = expandedSelected
					}
				}
			}

			if s.semanticCache != nil && len(queryEmbedding) > 0 {
				s.semanticCache.Set(cacheScope, queryEmbedding, query, selected)
			}
			logRetrievalMetrics(req, query, params, candidates, selected)
			return selected, nil
		}
	}

	useHybrid := s.shouldUseHybridSearch(req)
	var searchQueries []string
	if len(queryVector) == 0 {
		embedCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		vectors, err := s.rag.EmbedTexts(embedCtx, s.resolveEmbeddingConfig(req), []string{query}, s.qdrantVectorSize())
		if err == nil && len(vectors) == 0 {
			err = fmt.Errorf("embedding api returned no vectors")
		}
		if err != nil {
			return nil, err
		}
		queryVector = vectors[0]
		if s.semanticCache != nil {
			queryEmbedding = float64ToFloat32(queryVector)
		}
	}

	candidates, err := s.collectCandidatesForQueries(ctx, knowledgeBaseIDs, req, queryVector, searchQueries, params.candidateTopK, useHybrid, query)
	if err != nil {
		return nil, err
	}
	candidates = s.filterRetrievedChunksToScope(req, knowledgeBaseIDs, candidates)
	selected := s.applySelectionStrategy(req, query, ctx, candidates, params)

	if autoExpand && strings.TrimSpace(req.DocumentID) == "" && isLowConfidenceSelection(query, selected) {
		expandedCandidateTopK := params.candidateTopK * 2
		expandUseHybrid := useHybrid || s.shouldUseHybridFallback(selected)
		logRetrievalStageMetrics(req, query, "hybrid_fallback_decision", time.Now(), map[string]any{
			"status":           "ok",
			"base_search_mode": ternaryString(useHybrid, "hybrid", "dense"),
			"fallback_enabled": expandUseHybrid,
			"low_confidence":   true,
		})
		expandedCandidates, err := s.collectCandidatesForQueries(ctx, knowledgeBaseIDs, req, queryVector, searchQueries, expandedCandidateTopK, expandUseHybrid, query)
		if err == nil {
			expandedCandidates = s.filterRetrievedChunksToScope(req, knowledgeBaseIDs, expandedCandidates)
			expandedParams := params
			expandedParams.perDocumentLimit++
			expandedSelected := s.applySelectionStrategy(req, query, ctx, expandedCandidates, expandedParams)
			if selectionQuality(expandedSelected) > selectionQuality(selected) {
				selected = expandedSelected
			}
		}
	}

	if s.semanticCache != nil && len(queryEmbedding) > 0 {
		s.semanticCache.Set(cacheScope, queryEmbedding, query, selected)
	}
	logRetrievalMetrics(req, query, params, candidates, selected)
	return selected, nil
}

func (s *AppService) retrievalCacheScope(req model.ChatCompletionRequest, knowledgeBaseIDs []string) string {
	ids := append([]string(nil), knowledgeBaseIDs...)
	sort.Strings(ids)
	cfg := s.retrievalConfigForRequest(req)
	embeddingCfg := s.resolveEmbeddingConfig(req)
	knowledgeScope, _ := ResolveKnowledgeScope(req.KnowledgeScope, req.KnowledgeBaseID, req.DocumentID)
	retrievalSignature := retrievalCacheSignature(
		cfg.DefaultSearchMode,
		fmt.Sprintf("%t", cfg.HybridSearchEnabled),
		cfg.RerankStrategy,
		fmt.Sprintf("%t", cfg.EnableQueryRewrite),
		fmt.Sprintf("%d", cfg.QueryRewriteMaxVariants),
		fmt.Sprintf("%d", cfg.TopKDocument),
		fmt.Sprintf("%d", cfg.CandidateTopKDocument),
		fmt.Sprintf("%d", cfg.TopKKnowledgeBase),
		fmt.Sprintf("%d", cfg.CandidateTopKAllDocs),
		fmt.Sprintf("%d", cfg.MaxChunksPerDocument),
		fmt.Sprintf("%d", cfg.MaxContextChars),
		fmt.Sprintf("%t", cfg.EnableLowConfidenceBoost),
	)
	embeddingSignature := retrievalCacheSignature(
		embeddingCfg.Provider,
		embeddingCfg.BaseURL,
		embeddingCfg.Model,
		fmt.Sprintf("%d", s.qdrantVectorSize()),
	)
	indexSignature := s.retrievalIndexSignature(ids)
	return fmt.Sprintf(
		"scope=%s|kb=%s|doc=%s|retrieval=%s|embedding=%s|index=%s",
		knowledgeScope,
		strings.Join(ids, ","),
		strings.TrimSpace(req.DocumentID),
		retrievalSignature,
		embeddingSignature,
		indexSignature,
	)
}

func retrievalCacheSignature(parts ...string) string {
	digest := sha256.New()
	for _, part := range parts {
		_, _ = digest.Write([]byte{0})
		_, _ = digest.Write([]byte(part))
	}
	encoded := digest.Sum(nil)
	return hex.EncodeToString(encoded[:16])
}

func (s *AppService) retrievalIndexSignature(knowledgeBaseIDs []string) string {
	digest := sha256.New()
	if s == nil || s.state == nil {
		encoded := digest.Sum(nil)
		return hex.EncodeToString(encoded[:16])
	}

	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()
	for _, knowledgeBaseID := range knowledgeBaseIDs {
		knowledgeBaseID = strings.TrimSpace(knowledgeBaseID)
		knowledgeBase, ok := s.state.KnowledgeBases[knowledgeBaseID]
		if !ok {
			writeCacheSignaturePart(digest, "missing", knowledgeBaseID)
			continue
		}

		documents := append([]model.Document(nil), knowledgeBase.Documents...)
		sort.Slice(documents, func(i, j int) bool {
			return strings.TrimSpace(documents[i].ID) < strings.TrimSpace(documents[j].ID)
		})
		writeCacheSignaturePart(digest, knowledgeBaseID, knowledgeBase.UpdatedAt, fmt.Sprintf("%d", knowledgeBase.CurrentIndexVersion))
		for _, document := range documents {
			writeCacheSignaturePart(
				digest,
				document.ID,
				document.Status,
				fmt.Sprintf("%d", document.Version),
				document.IndexFence,
				document.IndexOperationFence,
				document.IndexOperationOwner,
				fmt.Sprintf("%d", document.IndexOperationAttempt),
				fmt.Sprintf("%t", document.DeletionPending),
			)
		}
	}
	encoded := digest.Sum(nil)
	return hex.EncodeToString(encoded[:16])
}

func writeCacheSignaturePart(digest interface{ Write([]byte) (int, error) }, parts ...string) {
	for _, part := range parts {
		_, _ = digest.Write([]byte{0})
		_, _ = digest.Write([]byte(part))
	}
}

func (s *AppService) filterRetrievedChunksToScope(req model.ChatCompletionRequest, knowledgeBaseIDs []string, chunks []RetrievedChunk) []RetrievedChunk {
	if s == nil || s.state == nil || len(chunks) == 0 {
		return nil
	}

	allowedKnowledgeBases := make(map[string]map[string]string, len(knowledgeBaseIDs))
	s.state.Mu.RLock()
	for _, knowledgeBaseID := range knowledgeBaseIDs {
		knowledgeBaseID = strings.TrimSpace(knowledgeBaseID)
		kb, ok := s.state.KnowledgeBases[knowledgeBaseID]
		if !ok {
			continue
		}
		documents := make(map[string]string, len(kb.Documents))
		for _, document := range kb.Documents {
			documentID := strings.TrimSpace(document.ID)
			if documentID != "" && isRetrievableDocument(document) {
				documents[documentID] = strings.TrimSpace(document.IndexFence)
			}
		}
		allowedKnowledgeBases[knowledgeBaseID] = documents
	}
	s.state.Mu.RUnlock()

	expectedDocumentID := strings.TrimSpace(req.DocumentID)
	filtered := make([]RetrievedChunk, 0, len(chunks))
	for _, chunk := range chunks {
		knowledgeBaseID := strings.TrimSpace(chunk.KnowledgeBaseID)
		documentID := strings.TrimSpace(chunk.DocumentID)
		documents, allowed := allowedKnowledgeBases[knowledgeBaseID]
		if !allowed || documentID == "" {
			continue
		}
		expectedFence, allowed := documents[documentID]
		if !allowed {
			continue
		}
		if expectedDocumentID != "" && documentID != expectedDocumentID {
			continue
		}
		chunkFence := strings.TrimSpace(chunk.IndexFence)
		if expectedFence != "" && chunkFence != expectedFence {
			continue
		}
		if expectedFence == "" && chunkFence != "" {
			continue
		}
		filtered = append(filtered, chunk)
	}
	if len(filtered) != len(chunks) {
		log.Printf(
			"retrieval scope filter dropped %d/%d chunks for knowledgeBaseId=%q documentId=%q",
			len(chunks)-len(filtered),
			len(chunks),
			strings.TrimSpace(req.KnowledgeBaseID),
			expectedDocumentID,
		)
	}
	return filtered
}

func (s *AppService) resolveRetrievalKnowledgeBaseIDs(req model.ChatCompletionRequest) ([]string, error) {
	knowledgeScope, err := ResolveKnowledgeScope(req.KnowledgeScope, req.KnowledgeBaseID, req.DocumentID)
	if err != nil {
		return nil, err
	}
	if knowledgeScope == KnowledgeScopeNone {
		return nil, nil
	}
	if s == nil || s.state == nil {
		return nil, fmt.Errorf("app service is nil")
	}

	s.state.Mu.RLock()
	defer s.state.Mu.RUnlock()

	if knowledgeScope == KnowledgeScopeSelected && strings.TrimSpace(req.KnowledgeBaseID) != "" {
		kb, ok := s.state.KnowledgeBases[req.KnowledgeBaseID]
		if !ok {
			return nil, fmt.Errorf("knowledge base not found")
		}
		if strings.TrimSpace(req.DocumentID) != "" {
			found := false
			for _, document := range kb.Documents {
				if document.ID == req.DocumentID {
					found = true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("document does not belong to knowledge base")
			}
		}
		return []string{req.KnowledgeBaseID}, nil
	}

	if knowledgeScope == KnowledgeScopeSelected && strings.TrimSpace(req.DocumentID) != "" {
		matchedKnowledgeBaseID := ""
		for _, kb := range s.state.KnowledgeBases {
			for _, document := range kb.Documents {
				if document.ID == req.DocumentID {
					if matchedKnowledgeBaseID != "" {
						return nil, fmt.Errorf("document id is ambiguous; knowledgeBaseId is required")
					}
					matchedKnowledgeBaseID = kb.ID
				}
			}
		}
		if matchedKnowledgeBaseID != "" {
			return []string{matchedKnowledgeBaseID}, nil
		}
		return nil, fmt.Errorf("document not found")
	}

	ids := make([]string, 0, len(s.state.KnowledgeBases))
	for id := range s.state.KnowledgeBases {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

func latestUserMessage(messages []model.ChatMessage) string {
	for index := len(messages) - 1; index >= 0; index-- {
		if strings.EqualFold(strings.TrimSpace(messages[index].Role), "user") {
			return messages[index].Content
		}
	}
	return ""
}

func recentConversationHistory(messages []model.ChatMessage, maxItems int) []string {
	if maxItems <= 0 {
		return nil
	}
	latestUserIndex := len(messages)
	for i := len(messages) - 1; i >= 0; i-- {
		if strings.EqualFold(strings.TrimSpace(messages[i].Role), "user") {
			latestUserIndex = i
			break
		}
	}
	collected := make([]string, 0, maxItems)
	for i := latestUserIndex - 1; i >= 0 && len(collected) < maxItems; i-- {
		content := strings.TrimSpace(messages[i].Content)
		if content == "" || IsLegacyOperationalAssistantContent(content) {
			continue
		}
		collected = append(collected, content)
	}
	if len(collected) == 0 {
		return nil
	}
	for i, j := 0, len(collected)-1; i < j; i, j = i+1, j-1 {
		collected[i], collected[j] = collected[j], collected[i]
	}
	return collected
}

func (s *AppService) TrimChatMessages(messages []model.ChatMessage) []model.ChatMessage {
	if len(messages) == 0 {
		return nil
	}
	limit := s.ContextMessageLimit()
	trimmed := make([]model.ChatMessage, 0, len(messages))
	systemMessages := make([]model.ChatMessage, 0)
	nonSystem := make([]model.ChatMessage, 0, len(messages))
	for _, message := range messages {
		if strings.EqualFold(strings.TrimSpace(message.Role), "system") {
			systemMessages = append(systemMessages, message)
			continue
		}
		nonSystem = append(nonSystem, message)
	}
	if len(nonSystem) > limit {
		nonSystem = nonSystem[len(nonSystem)-limit:]
	}
	trimmed = append(trimmed, systemMessages...)
	trimmed = append(trimmed, nonSystem...)
	return trimmed
}

func chunkTexts(chunks []DocumentChunk) []string {
	texts := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		texts = append(texts, chunk.Text)
	}
	return texts
}

func (s *AppService) deleteDocumentChunks(knowledgeBaseID, documentID string) error {
	return s.deleteDocumentChunksWithContext(context.Background(), knowledgeBaseID, documentID)
}

func (s *AppService) deleteDocumentChunksWithContext(ctx context.Context, knowledgeBaseID, documentID string) error {
	if s == nil || s.qdrant == nil || !s.qdrant.IsEnabled() {
		return nil
	}
	ctx = normalizeServiceContext(ctx)
	if err := s.ensureIndexOperationLease(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(normalizeServiceContext(ctx), 2*time.Minute)
	defer cancel()
	if err := s.ensureIndexOperationLease(ctx); err != nil {
		return err
	}
	if err := s.qdrant.DeletePointsByFilter(ctx, knowledgeBaseID, documentFilter(documentID)); err != nil {
		return fmt.Errorf("delete qdrant points for document %s: %w", documentID, err)
	}
	return s.ensureIndexOperationLease(ctx)
}

func documentFilter(documentID string) map[string]any {
	return map[string]any{
		"must": []map[string]any{
			{
				"key": "document_id",
				"match": map[string]any{
					"value": documentID,
				},
			},
		},
	}
}

func indexedChunkID(chunk DocumentChunk) string {
	chunkID := strings.TrimSpace(chunk.ID)
	if fence := strings.TrimSpace(chunk.IndexFence); fence != "" {
		return fence + "|" + chunkID
	}
	return chunkID
}

func buildDocumentDetailResponse(s *AppService, document model.Document, content, contentSource string, chunks []DocumentChunk, focusChunkID string, options DocumentDetailOptions, vectorHealth documentVectorHealth) model.DocumentDetailResponse {
	document = publicDocument(document)
	rawContent := strings.TrimSpace(content)
	rawContentTruncated := false
	rawContentLimit := documentDetailRawContentLimit
	if options.IncludeFullContent {
		rawContentLimit = 0
	}
	if rawContentLimit > 0 && len([]rune(rawContent)) > rawContentLimit {
		rawContent = truncateRunes(rawContent, rawContentLimit)
		rawContentTruncated = true
	}

	chunkLimit := documentDetailChunkLimit
	if options.IncludeAllChunks {
		chunkLimit = 0
	}
	previewCapacity := len(chunks)
	if chunkLimit > 0 {
		previewCapacity = minInt(len(chunks), chunkLimit)
	}
	chunkPreviews := make([]model.DocumentChunkPreview, 0, previewCapacity)
	summaryParts := make([]string, 0)
	summaryChunkCount := 0
	structuredRowCount := 0
	for index, chunk := range chunks {
		if chunk.Kind == "structured_summary" {
			summaryChunkCount++
			summaryParts = append(summaryParts, chunk.Text)
		}
		if chunk.Kind == "structured_row" {
			structuredRowCount++
		}
		if chunkLimit > 0 && index >= chunkLimit {
			continue
		}
		chunkPreviews = append(chunkPreviews, model.DocumentChunkPreview{
			ID:    chunk.ID,
			Index: chunk.Index,
			Kind:  chunk.Kind,
			Text:  truncateRunes(strings.TrimSpace(chunk.Text), documentDetailChunkTextLimit),
		})
	}
	focusChunkID = strings.TrimSpace(focusChunkID)
	if focusChunkID != "" && !documentChunkPreviewContains(chunkPreviews, focusChunkID) {
		for _, chunk := range chunks {
			if chunk.ID != focusChunkID {
				continue
			}
			chunkPreviews = append(chunkPreviews, model.DocumentChunkPreview{
				ID:    chunk.ID,
				Index: chunk.Index,
				Kind:  chunk.Kind,
				Text:  truncateRunes(strings.TrimSpace(chunk.Text), documentDetailChunkTextLimit),
			})
			break
		}
	}

	summary := strings.TrimSpace(strings.Join(summaryParts, "\n\n"))
	if summary == "" {
		summary = document.ContentPreview
	}

	return model.DocumentDetailResponse{
		KnowledgeBaseID: document.KnowledgeBaseID,
		Document:        document,
		Diagnostics: model.DocumentIndexDiagnostics{
			RawContentChars:       len([]rune(content)),
			ChunkCount:            len(chunks),
			VectorCount:           vectorHealth.Count,
			VectorCountStatus:     vectorHealth.Status,
			VectorCountSource:     vectorHealth.Source,
			VectorCountErrorCode:  vectorHealth.ErrorCode,
			SummaryChunkCount:     summaryChunkCount,
			StructuredRowCount:    structuredRowCount,
			RawContentAvailable:   strings.TrimSpace(content) != "",
			QdrantEnabled:         s != nil && s.qdrant != nil && s.qdrant.IsEnabled(),
			RawContentTruncated:   rawContentTruncated,
			ChunkPreviewTruncated: chunkLimit > 0 && len(chunks) > chunkLimit,
			ContentSource:         contentSource,
		},
		RawContent: rawContent,
		Summary:    summary,
		Chunks:     chunkPreviews,
	}
}

func documentChunkPreviewContains(chunks []model.DocumentChunkPreview, chunkID string) bool {
	for _, chunk := range chunks {
		if chunk.ID == chunkID {
			return true
		}
	}
	return false
}

func documentNeedsReindex(document model.Document, health model.KnowledgeBaseDocumentHealth) bool {
	if documentIndexErrorCode(document) != "" {
		return true
	}
	if document.Status != "indexed" {
		return true
	}
	if health.RawContentAvailable && health.ChunkCount == 0 {
		return true
	}
	if document.Status == "indexed" && health.VectorCountSource == vectorCountSourceActual && health.VectorCount != health.ChunkCount {
		return true
	}
	if !health.RawContentAvailable {
		return true
	}
	if strings.TrimSpace(document.IndexedAt) == "" {
		return true
	}
	if document.IndexVersion != currentIndexVersion {
		return true
	}
	return false
}

func documentHealthRecommendation(document model.Document, health model.KnowledgeBaseDocumentHealth) string {
	switch {
	case documentIndexErrorCode(document) != "":
		return "索引失败，建议查看错误信息后重建索引。"
	case document.Status == "processing":
		return "文档仍在处理中，完成后再观察健康度。"
	case document.Status != "indexed":
		return "文档尚未完成索引，建议重建索引。"
	case !health.RawContentAvailable:
		return "原文不可读或为空，建议重新上传文档。"
	case health.ChunkCount == 0:
		return "未生成 chunk，建议重建索引或检查文件内容。"
	case health.VectorCountStatus == vectorCountStatusCollectionMissing:
		return "Qdrant collection 不存在，无法确认向量索引，建议重建文档索引。"
	case health.VectorCountStatus == vectorCountStatusDimensionMismatch:
		return "Qdrant 向量维度与当前 Embedding 配置不一致，建议更换 collection 前缀后重建索引。"
	case health.VectorCountSource == vectorCountSourceUnknown:
		return "无法确认 Qdrant 向量数量，建议检查 Qdrant 连接、鉴权和 collection 状态。"
	case health.VectorCountSource == vectorCountSourceActual && health.VectorCount != health.ChunkCount:
		return fmt.Sprintf("Qdrant 实际向量点为 %d 个，与当前 %d 个 chunk 不一致，建议重建文档索引。", health.VectorCount, health.ChunkCount)
	case health.SummaryChunkCount == 0 && health.StructuredRowCount > 0:
		return "结构化行已识别但摘要块缺失，建议重建索引。"
	case document.IndexVersion != currentIndexVersion:
		return "索引规则已更新，建议重建索引以启用最新检索能力。"
	default:
		return ""
	}
}

func knowledgeBaseHealthScore(metrics model.KnowledgeBaseHealthMetrics, needsReindexCount int) int {
	if metrics.DocumentCount == 0 {
		return 100
	}
	score := 100
	score -= metrics.FailedCount * 25
	score -= metrics.ProcessingCount * 10
	score -= metrics.EmptyContentCount * 15
	score -= needsReindexCount * 12
	if metrics.ChunkCount == 0 {
		score -= 25
	}
	if metrics.QdrantEnabled && metrics.IndexedCount > 0 {
		switch metrics.VectorCountStatus {
		case vectorCountStatusCollectionMissing, vectorCountStatusDimensionMismatch, vectorCountStatusSparseMismatch, "collection_unhealthy":
			score -= 25
		case vectorCountStatusError:
			score -= 15
		case vectorCountStatusOK:
			if metrics.VectorCount == 0 {
				score -= 20
			}
		}
	}
	if score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return score
}

func knowledgeBaseHealthStatus(metricsScore int, metrics model.KnowledgeBaseHealthMetrics, needsReindexCount int) string {
	switch {
	case metrics.DocumentCount == 0:
		return "empty"
	case metrics.FailedCount > 0 || metricsScore < 60:
		return "attention"
	case metrics.QdrantEnabled && metrics.IndexedCount > 0 && metrics.VectorCountStatus != vectorCountStatusOK:
		return "attention"
	case metrics.ProcessingCount > 0 || needsReindexCount > 0 || metricsScore < 85:
		return "warning"
	default:
		return "healthy"
	}
}

func knowledgeBaseHealthRecommendations(metrics model.KnowledgeBaseHealthMetrics, needsReindexCount int) []string {
	recommendations := make([]string, 0)
	if metrics.DocumentCount == 0 {
		return []string{"当前知识库暂无文档，上传文档后可生成索引健康度。"}
	}
	if metrics.FailedCount > 0 {
		recommendations = append(recommendations, fmt.Sprintf("%d 份文档索引失败，建议查看文档详情并重建索引。", metrics.FailedCount))
	}
	if metrics.ProcessingCount > 0 {
		recommendations = append(recommendations, fmt.Sprintf("%d 份文档仍在处理中，请等待完成后再评估检索效果。", metrics.ProcessingCount))
	}
	if metrics.EmptyContentCount > 0 {
		recommendations = append(recommendations, fmt.Sprintf("%d 份文档原文为空或不可读，建议重新上传。", metrics.EmptyContentCount))
	}
	if needsReindexCount > 0 {
		recommendations = append(recommendations, fmt.Sprintf("%d 份文档建议重建索引。", needsReindexCount))
	}
	if metrics.QdrantEnabled && metrics.IndexedCount > 0 {
		switch metrics.VectorCountStatus {
		case vectorCountStatusCollectionMissing:
			recommendations = append(recommendations, "Qdrant collection 不存在，当前向量数量无法确认，建议重建知识库索引。")
		case vectorCountStatusDimensionMismatch:
			recommendations = append(recommendations, fmt.Sprintf("Qdrant collection 向量维度为 %d，当前配置为 %d，建议更换 collection 前缀后重建索引。", metrics.QdrantVectorSize, metrics.ExpectedVectorSize))
		case vectorCountStatusSparseMismatch:
			recommendations = append(recommendations, "当前启用了混合检索，但 Qdrant collection 缺少 sparse 向量配置，建议重建 collection 后重新索引。")
		case "collection_unhealthy":
			recommendations = append(recommendations, "Qdrant collection 当前状态异常，建议先检查 Qdrant 服务和 collection 状态。")
		case vectorCountStatusError:
			recommendations = append(recommendations, "无法确认 Qdrant 实际向量数量，建议检查 Qdrant 连接、鉴权和 collection 状态。")
		case vectorCountStatusOK:
			if metrics.VectorCount == 0 {
				recommendations = append(recommendations, "Qdrant 已连接但未统计到当前文档的向量点，建议重建知识库索引。")
			} else if metrics.QdrantPointCountKnown && metrics.QdrantPointCount != metrics.VectorCount {
				recommendations = append(recommendations, fmt.Sprintf("Qdrant collection 实际有 %d 个点，当前文档索引包含 %d 个点，可能存在旧代索引，建议检查并重建。", metrics.QdrantPointCount, metrics.VectorCount))
			}
		}
	}
	if len(recommendations) == 0 {
		recommendations = append(recommendations, "知识库索引状态良好，可继续通过检索调试台观察命中质量。")
	}
	return recommendations
}

func isLaterRFC3339(candidate, current string) bool {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return false
	}
	if strings.TrimSpace(current) == "" {
		return true
	}
	candidateTime, candidateErr := time.Parse(time.RFC3339, candidate)
	currentTime, currentErr := time.Parse(time.RFC3339, current)
	if candidateErr != nil || currentErr != nil {
		return candidate > current
	}
	return candidateTime.After(currentTime)
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "..."
}

func previewFromChunks(chunks []DocumentChunk) string {
	if len(chunks) == 0 {
		return "暂未生成摘要"
	}
	return util.BuildContentPreviewFromText(chunks[0].Text)
}

func buildChunkText(chunks []RetrievedChunk) string {
	chunks = deduplicateRetrievedChunks(chunks)
	if len(chunks) == 0 {
		return ""
	}
	lines := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		lines = append(lines, fmt.Sprintf("[%s#%d] %s", chunk.DocumentName, chunk.Index+1, chunk.Text))
	}
	return strings.Join(lines, "\n\n")
}

func buildRetrievalDebugEvalCandidate(req model.ChatCompletionRequest, query string, lowConfidence bool, chunks []RetrievedChunk, contextText string) *model.EvalGroundTruthCase {
	if !lowConfidence || strings.TrimSpace(query) == "" {
		return nil
	}

	sourceDocuments := make([]model.EvalSourceDocument, 0)
	seen := map[string]struct{}{}
	for _, chunk := range chunks {
		if strings.TrimSpace(chunk.DocumentID) == "" {
			continue
		}
		key := chunk.KnowledgeBaseID + "\x00" + chunk.DocumentID + "\x00" + chunk.ID
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		sourceDocuments = append(sourceDocuments, model.EvalSourceDocument{
			KnowledgeBaseID: chunk.KnowledgeBaseID,
			DocumentID:      chunk.DocumentID,
			ChunkID:         chunk.ID,
		})
		if len(sourceDocuments) >= 5 {
			break
		}
	}

	answer := clipEvalRunes(normalizeEvalWhitespace(contextText), 800)
	snippets := make([]string, 0, minInt(3, len(chunks)))
	for _, chunk := range chunks {
		text := clipEvalRunes(normalizeEvalWhitespace(chunk.Text), 120)
		if text == "" {
			continue
		}
		snippets = append(snippets, text)
		if len(snippets) >= 3 {
			break
		}
	}
	if len(snippets) == 0 && answer != "" {
		snippets = []string{clipEvalRunes(answer, 120)}
	}

	scope := strings.TrimSpace(req.DocumentID)
	if scope == "" {
		scope = strings.TrimSpace(req.KnowledgeBaseID)
	}
	if scope == "" {
		scope = "all"
	}

	return &model.EvalGroundTruthCase{
		ID:              fmt.Sprintf("debug-low-confidence-%s-%x", sanitizeEvalIDPart(scope), qdrantPointID(query)),
		Question:        query,
		Answer:          answer,
		AnswerSnippets:  snippets,
		SourceDocuments: sourceDocuments,
		AnswerType:      "retrieval-debug-candidate",
		Difficulty:      "hard",
		ReviewStatus:    evalReviewStatusPending,
		Disabled:        true,
		Notes:           "auto-generated from retrieval debug low-confidence result; please review before using as ground truth",
	}
}

func isListDetailQuery(query string) bool {
	return containsAnyText(strings.TrimSpace(query), []string{
		"全部", "所有", "完整", "有哪些", "名单", "清单", "列出", "逐项", "分别", "多少个", "几个",
	})
}

func containsAnyText(text string, markers []string) bool {
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func deduplicateRetrievedChunks(chunks []RetrievedChunk) []RetrievedChunk {
	if len(chunks) <= 1 {
		return chunks
	}
	seen := make(map[string]struct{}, len(chunks))
	filtered := make([]RetrievedChunk, 0, len(chunks))
	for _, chunk := range chunks {
		textKey := normalizeChunkDedupText(chunk.Text)
		if textKey == "" {
			textKey = strings.ToLower(strings.TrimSpace(chunk.DocumentName))
		}
		key := strings.ToLower(strings.TrimSpace(chunk.DocumentID)) + "|" + textKey
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		filtered = append(filtered, chunk)
	}
	return filtered
}

func normalizeChunkDedupText(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.ReplaceAll(trimmed, "\r\n", "\n")
	trimmed = strings.ReplaceAll(trimmed, "\r", "\n")
	trimmed = strings.Join(strings.Fields(trimmed), " ")
	return strings.ToLower(trimmed)
}

func chunksTotalChars(chunks []RetrievedChunk) int {
	if len(chunks) == 0 {
		return 0
	}
	count := 0
	for _, chunk := range chunks {
		count += len([]rune(chunk.Text))
	}
	return count
}

func logRetrievalStageMetrics(req model.ChatCompletionRequest, query, stage string, startedAt time.Time, fields map[string]any) {
	queryChars := len([]rune(strings.TrimSpace(query)))
	parts := []string{
		fmt.Sprintf("stage=%s", stage),
		fmt.Sprintf("query_chars=%d", queryChars),
		fmt.Sprintf("scope_kb=%q", strings.TrimSpace(req.KnowledgeBaseID)),
		fmt.Sprintf("scope_doc=%q", strings.TrimSpace(req.DocumentID)),
		fmt.Sprintf("elapsed_ms=%d", time.Since(startedAt).Milliseconds()),
	}
	if len(fields) > 0 {
		keys := make([]string, 0, len(fields))
		for key := range fields {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			value := fields[key]
			if key == "error" {
				value = "details_redacted"
			}
			parts = append(parts, fmt.Sprintf("%s=%v", key, value))
		}
	}
	log.Printf("retrieval_stage %s", strings.Join(parts, " "))
}

func retrievalStatus(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

func ternaryString(condition bool, whenTrue, whenFalse string) string {
	if condition {
		return whenTrue
	}
	return whenFalse
}

func splitTerms(text string) []string {
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsNumber(r))
	})
	terms := make([]string, 0, len(fields))
	seen := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		item := strings.TrimSpace(field)
		if len([]rune(item)) < 2 {
			continue
		}
		if _, exists := seen[item]; exists {
			continue
		}
		seen[item] = struct{}{}
		terms = append(terms, item)
	}
	return terms
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func scoreBoost(text string) float64 {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) >= 80 && len(runes) <= 220 {
		return 0.015
	}
	if len(runes) < 20 {
		return -0.02
	}
	return 0
}

func payloadString(payload map[string]any, key, fallback string) string {
	value, ok := payload[key]
	if !ok {
		return fallback
	}
	text := strings.TrimSpace(fmt.Sprint(value))
	if text == "" || text == "<nil>" {
		return fallback
	}
	return text
}

func payloadStringSlice(payload map[string]any, key string) []string {
	value, ok := payload[key]
	if !ok {
		return nil
	}
	switch typed := value.(type) {
	case []string:
		return append([]string(nil), typed...)
	case []any:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			text := strings.TrimSpace(fmt.Sprint(item))
			if text != "" && text != "<nil>" {
				values = append(values, text)
			}
		}
		return values
	default:
		text := strings.TrimSpace(fmt.Sprint(value))
		if text == "" || text == "<nil>" {
			return nil
		}
		return []string{text}
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func qdrantPointID(value string) any {
	h := fnv.New64a()
	_, _ = h.Write([]byte(value))
	return h.Sum64()
}

func payloadInt(payload map[string]any, key string) int {
	value, ok := payload[key]
	if !ok {
		return 0
	}
	switch typed := value.(type) {
	case int:
		return typed
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	default:
		return 0
	}
}
