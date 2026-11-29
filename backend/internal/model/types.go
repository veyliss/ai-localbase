package model

import "sync"

type ServerConfig struct {
	Port                           string
	UploadDir                      string
	IndexedContentDir              string
	StagingDir                     string
	MCPJobStoreFile                string
	MaxUploadBytes                 int64
	MaxJSONBodyBytes               int64
	StateFile                      string
	ChatHistoryFile                string
	QdrantURL                      string
	QdrantAPIKey                   string
	QdrantCollectionPrefix         string
	QdrantVectorSize               int
	QdrantDistance                 string
	QdrantTimeoutSeconds           int
	EnableHybridSearch             bool
	EnableSemanticReranker         bool
	EnableQueryRewrite             bool
	EnableSemanticCache            bool
	EnableContextCompression       bool
	OllamaBaseURL                  string
	EnableMCP                      bool
	EnableMCPLegacyToken           bool
	MCPBasePath                    string
	MCPRequestTimeoutSeconds       int
	MCPRequestsPerMinute           int
	APIRequestsPerMinute           int
	APIMaxConcurrentRequests       int
	ChatMaxConcurrentRequests      int
	IndexMaxConcurrentRequests     int
	EvalMaxConcurrentRequests      int
	UploadMaxConcurrentRequests    int
	ModelTestMaxConcurrentRequests int
	RetrievalTopKDocument          int
	RetrievalCandidateTopKDocument int
	RetrievalTopKKnowledgeBase     int
	RetrievalCandidateTopKAllDocs  int
	RetrievalMaxChunksPerDocument  int
	RetrievalMaxContextChars       int
	RetrievalEnableAutoExpand      bool
	EvalKnowledgeBaseID            string
	EnableAuth                     bool
	AuthUsername                   string
	AuthPassword                   string
	AuthSetupToken                 string
	AuthResetToken                 string
	AuthResetPassword              string
	JWTSecret                      string
}

type AppState struct {
	Mu                sync.RWMutex
	Config            AppConfig
	KnowledgeBases    map[string]KnowledgeBase
	EvalDatasets      map[string]EvalDataset
	EvalRuns          map[string]RunEvalDatasetResponse
	IndexCleanupTasks []IndexCleanupTask
	Auth              AuthState
}

// IndexCleanupTask is an internal, durable outbox entry for external index
// data. It is never returned by an API response.
type IndexCleanupTask struct {
	ID              string   `json:"id"`
	Type            string   `json:"type"`
	KnowledgeBaseID string   `json:"knowledgeBaseId"`
	DocumentID      string   `json:"documentId,omitempty"`
	IndexFence      string   `json:"indexFence,omitempty"`
	DocumentIDs     []string `json:"documentIds,omitempty"`
	PointIDs        []any    `json:"pointIds,omitempty"`
	SourcePaths     []string `json:"sourcePaths,omitempty"`
	Attempts        int      `json:"attempts"`
	CreatedAt       string   `json:"createdAt"`
	UpdatedAt       string   `json:"updatedAt"`
	NextAttemptAt   string   `json:"nextAttemptAt,omitempty"`
	LastError       string   `json:"lastError,omitempty"`
}

type AuthState struct {
	Users                      map[string]AuthUser    `json:"users,omitempty"`
	Sessions                   map[string]AuthSession `json:"sessions,omitempty"`
	APIKeys                    map[string]APIKey      `json:"apiKeys,omitempty"`
	AppliedPasswordResetTokens []string               `json:"appliedPasswordResetTokens,omitempty"`
	SecurityEvents             []SecurityEvent        `json:"securityEvents,omitempty"`
}

type AuthUser struct {
	ID                string `json:"id"`
	Username          string `json:"username"`
	PasswordHash      string `json:"passwordHash"`
	Role              string `json:"role"`
	CreatedAt         string `json:"createdAt"`
	UpdatedAt         string `json:"updatedAt"`
	PasswordChangedAt string `json:"passwordChangedAt"`
}

type AuthSession struct {
	ID         string `json:"id"`
	UserID     string `json:"userId"`
	TokenHash  string `json:"tokenHash"`
	CreatedAt  string `json:"createdAt"`
	ExpiresAt  string `json:"expiresAt"`
	LastSeenAt string `json:"lastSeenAt"`
	RevokedAt  string `json:"revokedAt,omitempty"`
	UserAgent  string `json:"userAgent,omitempty"`
	IP         string `json:"ip,omitempty"`
}

type APIKey struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Prefix     string   `json:"prefix"`
	KeyHash    string   `json:"keyHash"`
	Scopes     []string `json:"scopes"`
	CreatedAt  string   `json:"createdAt"`
	LastUsedAt string   `json:"lastUsedAt,omitempty"`
	RevokedAt  string   `json:"revokedAt,omitempty"`
}

type SecurityEvent struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Username  string `json:"username,omitempty"`
	IP        string `json:"ip,omitempty"`
	UserAgent string `json:"userAgent,omitempty"`
	CreatedAt string `json:"createdAt"`
	Message   string `json:"message,omitempty"`
}

type HealthResponse struct {
	Status string            `json:"status"`
	Name   string            `json:"name"`
	Config map[string]string `json:"config"`
}

type ChatConfig struct {
	Provider             string  `json:"provider"`
	BaseURL              string  `json:"baseUrl"`
	Model                string  `json:"model"`
	APIKey               string  `json:"apiKey"`
	APIKeyConfigured     bool    `json:"apiKeyConfigured,omitempty"`
	ClearAPIKey          bool    `json:"clearApiKey,omitempty"`
	Temperature          float64 `json:"temperature"`
	KnowledgeTemperature float64 `json:"knowledgeTemperature"`
	ContextMessageLimit  int     `json:"contextMessageLimit"`
}

type EmbeddingConfig struct {
	Provider         string `json:"provider"`
	BaseURL          string `json:"baseUrl"`
	Model            string `json:"model"`
	APIKey           string `json:"apiKey"`
	APIKeyConfigured bool   `json:"apiKeyConfigured,omitempty"`
	ClearAPIKey      bool   `json:"clearApiKey,omitempty"`
}

type MCPConfig struct {
	Enabled                bool     `json:"enabled"`
	BasePath               string   `json:"basePath"`
	Token                  string   `json:"token"`
	TokenConfigured        bool     `json:"tokenConfigured,omitempty"`
	LegacyTokenEnabled     bool     `json:"legacyTokenEnabled,omitempty"`
	DeploymentWarnings     []string `json:"deploymentWarnings,omitempty"`
	RecommendedAuthMode    string   `json:"recommendedAuthMode,omitempty"`
	DangerConfirmationMode string   `json:"dangerConfirmationMode,omitempty"`
}

type MCPDangerConfirmationRequest struct {
	ToolName   string         `json:"toolName"`
	Arguments  map[string]any `json:"arguments,omitempty"`
	ParamHash  string         `json:"paramHash,omitempty"`
	TTLSeconds int            `json:"ttlSeconds,omitempty"`
}

type MCPDangerConfirmationResponse struct {
	ConfirmNonce string `json:"confirmNonce"`
	ExpiresAt    string `json:"expiresAt"`
	ToolName     string `json:"toolName"`
	ParamHash    string `json:"paramHash"`
}

type MCPStartImportJobRequest struct {
	KnowledgeBaseID string `json:"knowledgeBaseId"`
	FileName        string `json:"fileName"`
	Content         string `json:"content,omitempty"`
	UploadID        string `json:"uploadId,omitempty"`
	// ExpectedChecksum is an internal retry guard and is never accepted from
	// or returned to external JSON callers.
	ExpectedChecksum string   `json:"-"`
	JobType          string   `json:"jobType,omitempty"`
	DocumentID       string   `json:"documentId,omitempty"`
	MaxPerDocument   int      `json:"maxPerDocument,omitempty"`
	UploadIDs        []string `json:"uploadIds,omitempty"`
	Concurrency      int      `json:"concurrency,omitempty"`
}

type MCPJob struct {
	ID              string         `json:"jobId"`
	Type            string         `json:"type"`
	Status          string         `json:"status"`
	Progress        int            `json:"progress"`
	Summary         string         `json:"summary"`
	Result          map[string]any `json:"result,omitempty"`
	Error           string         `json:"error,omitempty"`
	Warnings        []string       `json:"warnings,omitempty"`
	Retryable       bool           `json:"retryable"`
	RetryCount      int            `json:"retryCount"`
	ParentJobID     string         `json:"parentJobId,omitempty"`
	ErrorCode       string         `json:"errorCode,omitempty"`
	Resumable       bool           `json:"resumable"`
	RecoveryState   string         `json:"recoveryState,omitempty"`
	Attempt         int            `json:"attempt"`
	LastHeartbeatAt string         `json:"lastHeartbeatAt,omitempty"`
	NextAction      string         `json:"nextAction,omitempty"`
	CreatedAt       string         `json:"createdAt"`
	UpdatedAt       string         `json:"updatedAt"`
	CompletedAt     string         `json:"completedAt,omitempty"`
	OwnerUserID     string         `json:"-"`
	OwnerAPIKeyID   string         `json:"-"`
}

type RetrievalConfig struct {
	DefaultSearchMode        string `json:"defaultSearchMode"`
	HybridSearchEnabled      bool   `json:"hybridSearchEnabled"`
	RerankStrategy           string `json:"rerankStrategy"`
	EnableQueryRewrite       bool   `json:"enableQueryRewrite"`
	QueryRewriteMaxVariants  int    `json:"queryRewriteMaxVariants"`
	TopKDocument             int    `json:"topKDocument"`
	CandidateTopKDocument    int    `json:"candidateTopKDocument"`
	TopKKnowledgeBase        int    `json:"topKKnowledgeBase"`
	CandidateTopKAllDocs     int    `json:"candidateTopKAllDocs"`
	MaxChunksPerDocument     int    `json:"maxChunksPerDocument"`
	MaxContextChars          int    `json:"maxContextChars"`
	EnableLowConfidenceBoost bool   `json:"enableLowConfidenceBoost"`
}

type AppConfig struct {
	Chat      ChatConfig      `json:"chat"`
	Embedding EmbeddingConfig `json:"embedding"`
	MCP       MCPConfig       `json:"mcp"`
	Retrieval RetrievalConfig `json:"retrieval"`
}

type KnowledgeBase struct {
	ID                  string           `json:"id"`
	Name                string           `json:"name"`
	Description         string           `json:"description"`
	Tags                []string         `json:"tags,omitempty"`
	Documents           []Document       `json:"documents"`
	CreatedAt           string           `json:"createdAt"`
	UpdatedAt           string           `json:"updatedAt,omitempty"`
	CurrentIndexVersion int              `json:"currentIndexVersion,omitempty"`
	IndexHistory        []IndexRunRecord `json:"indexHistory,omitempty"`
}

type KnowledgeBaseInput struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags,omitempty"`
}

type IndexRunRecord struct {
	ID              string `json:"id"`
	KnowledgeBaseID string `json:"knowledgeBaseId"`
	DocumentID      string `json:"documentId,omitempty"`
	DocumentName    string `json:"documentName,omitempty"`
	Trigger         string `json:"trigger"`
	Status          string `json:"status"`
	IndexVersion    int    `json:"indexVersion"`
	ChunkCount      int    `json:"chunkCount,omitempty"`
	ErrorCode       string `json:"errorCode,omitempty"`
	Error           string `json:"error,omitempty"`
	StartedAt       string `json:"startedAt"`
	CompletedAt     string `json:"completedAt,omitempty"`
}

type Document struct {
	ID                      string `json:"id"`
	KnowledgeBaseID         string `json:"knowledgeBaseId"`
	Name                    string `json:"name"`
	Size                    int64  `json:"size"`
	SizeLabel               string `json:"sizeLabel"`
	UploadedAt              string `json:"uploadedAt"`
	Status                  string `json:"status"`
	Source                  string `json:"source,omitempty"`
	Version                 int    `json:"version,omitempty"`
	Checksum                string `json:"-"`
	Path                    string `json:"-"`
	ContentPreview          string `json:"contentPreview"`
	ChunkCount              int    `json:"chunkCount,omitempty"`
	IndexedAt               string `json:"indexedAt,omitempty"`
	IndexError              string `json:"indexError,omitempty"`
	IndexErrorCode          string `json:"indexErrorCode,omitempty"`
	IndexRunID              string `json:"indexRunId,omitempty"`
	IndexVersion            int    `json:"indexVersion,omitempty"`
	DeletionPending         bool   `json:"deletionPending,omitempty"`
	IndexedContentAvailable bool   `json:"indexedContentAvailable,omitempty"`
	IndexedContentChars     int    `json:"indexedContentChars,omitempty"`
	IndexedTablesCount      int    `json:"indexedTablesCount,omitempty"`
	EmbeddingFingerprint    string `json:"-"`
	IndexFence              string `json:"-"`
	// IndexOperationFence identifies the generation currently being built.
	// These fields are persisted for recovery but hidden from API callers.
	IndexOperationFence   string `json:"-"`
	IndexOperationOwner   string `json:"-"`
	IndexOperationAttempt int    `json:"-"`
}

type IndexedTable struct {
	FileName string            `json:"fileName"`
	Sheet    string            `json:"sheet,omitempty"`
	Headers  []string          `json:"headers"`
	Rows     []IndexedTableRow `json:"rows"`
}

type IndexedTableRow struct {
	Number int      `json:"number"`
	Values []string `json:"values"`
}

type DocumentChunkPreview struct {
	ID    string `json:"id"`
	Index int    `json:"index"`
	Kind  string `json:"kind"`
	Text  string `json:"text"`
}

type DocumentIndexDiagnostics struct {
	RawContentChars       int    `json:"rawContentChars"`
	ChunkCount            int    `json:"chunkCount"`
	VectorCount           int    `json:"vectorCount"`
	VectorCountStatus     string `json:"vectorCountStatus"`
	VectorCountSource     string `json:"vectorCountSource"`
	VectorCountErrorCode  string `json:"vectorCountErrorCode,omitempty"`
	SummaryChunkCount     int    `json:"summaryChunkCount"`
	StructuredRowCount    int    `json:"structuredRowCount"`
	RawContentAvailable   bool   `json:"rawContentAvailable"`
	QdrantEnabled         bool   `json:"qdrantEnabled"`
	RawContentTruncated   bool   `json:"rawContentTruncated"`
	ChunkPreviewTruncated bool   `json:"chunkPreviewTruncated"`
	ContentSource         string `json:"contentSource"`
}

// IndexedDocumentVerification describes whether persisted index snapshots can
// still provide complete content and trustworthy evidence locations.
type IndexedDocumentVerification struct {
	KnowledgeBaseID      string   `json:"knowledgeBaseId"`
	DocumentID           string   `json:"documentId"`
	DocumentName         string   `json:"documentName"`
	Status               string   `json:"status"`
	Valid                bool     `json:"valid"`
	ContentSource        string   `json:"contentSource"`
	SnapshotAvailable    bool     `json:"snapshotAvailable"`
	SnapshotChars        int      `json:"snapshotChars"`
	SnapshotTables       int      `json:"snapshotTables"`
	ChunkCount           int      `json:"chunkCount"`
	ExpectedChunkCount   int      `json:"expectedChunkCount"`
	StructuredRowCount   int      `json:"structuredRowCount"`
	EvidenceLocatedCount int      `json:"evidenceLocatedCount"`
	EvidenceMissingCount int      `json:"evidenceMissingCount"`
	IndexVersion         int      `json:"indexVersion"`
	CurrentIndexVersion  int      `json:"currentIndexVersion"`
	Issues               []string `json:"issues,omitempty"`
}

type DocumentDetailResponse struct {
	KnowledgeBaseID string                   `json:"knowledgeBaseId"`
	Document        Document                 `json:"document"`
	Diagnostics     DocumentIndexDiagnostics `json:"diagnostics"`
	RawContent      string                   `json:"rawContent"`
	Summary         string                   `json:"summary"`
	Chunks          []DocumentChunkPreview   `json:"chunks"`
}

type KnowledgeBaseHealthMetrics struct {
	DocumentCount          int    `json:"documentCount"`
	IndexedCount           int    `json:"indexedCount"`
	ProcessingCount        int    `json:"processingCount"`
	FailedCount            int    `json:"failedCount"`
	EmptyContentCount      int    `json:"emptyContentCount"`
	ChunkCount             int    `json:"chunkCount"`
	VectorCount            int    `json:"vectorCount"`
	VectorCountStatus      string `json:"vectorCountStatus"`
	VectorCountSource      string `json:"vectorCountSource"`
	VectorCountErrorCode   string `json:"vectorCountErrorCode,omitempty"`
	SummaryChunkCount      int    `json:"summaryChunkCount"`
	StructuredRowCount     int    `json:"structuredRowCount"`
	RawContentChars        int    `json:"rawContentChars"`
	QdrantEnabled          bool   `json:"qdrantEnabled"`
	QdrantStatus           string `json:"qdrantStatus"`
	QdrantCollectionStatus string `json:"qdrantCollectionStatus,omitempty"`
	QdrantCollectionExists bool   `json:"qdrantCollectionExists"`
	QdrantPointCount       int    `json:"qdrantPointCount"`
	QdrantPointCountKnown  bool   `json:"qdrantPointCountKnown"`
	ExpectedVectorSize     int    `json:"expectedVectorSize,omitempty"`
	QdrantVectorSize       int    `json:"qdrantVectorSize,omitempty"`
	QdrantSparseEnabled    bool   `json:"qdrantSparseEnabled"`
	LastIndexedAt          string `json:"lastIndexedAt,omitempty"`
}

type KnowledgeBaseDocumentHealth struct {
	DocumentID           string `json:"documentId"`
	DocumentName         string `json:"documentName"`
	Status               string `json:"status"`
	IndexedAt            string `json:"indexedAt,omitempty"`
	IndexError           string `json:"indexError,omitempty"`
	IndexErrorCode       string `json:"indexErrorCode,omitempty"`
	IndexVersion         int    `json:"indexVersion,omitempty"`
	ChunkCount           int    `json:"chunkCount"`
	VectorCount          int    `json:"vectorCount"`
	VectorCountStatus    string `json:"vectorCountStatus"`
	VectorCountSource    string `json:"vectorCountSource"`
	VectorCountErrorCode string `json:"vectorCountErrorCode,omitempty"`
	SummaryChunkCount    int    `json:"summaryChunkCount"`
	StructuredRowCount   int    `json:"structuredRowCount"`
	RawContentChars      int    `json:"rawContentChars"`
	RawContentAvailable  bool   `json:"rawContentAvailable"`
	EmbeddingIndexStatus string `json:"embeddingIndexStatus,omitempty"`
	NeedsReindex         bool   `json:"needsReindex"`
	Recommendation       string `json:"recommendation,omitempty"`
}

type KnowledgeBaseHealthResponse struct {
	KnowledgeBaseID     string                        `json:"knowledgeBaseId"`
	Name                string                        `json:"name"`
	Status              string                        `json:"status"`
	Score               int                           `json:"score"`
	CurrentIndexVersion int                           `json:"currentIndexVersion"`
	Metrics             KnowledgeBaseHealthMetrics    `json:"metrics"`
	Recommendations     []string                      `json:"recommendations"`
	Documents           []KnowledgeBaseDocumentHealth `json:"documents"`
	IndexHistory        []IndexRunRecord              `json:"indexHistory,omitempty"`
}

type KnowledgeBaseIndexHistoryResponse struct {
	KnowledgeBaseID     string           `json:"knowledgeBaseId"`
	CurrentIndexVersion int              `json:"currentIndexVersion"`
	Items               []IndexRunRecord `json:"items"`
}

type UploadResponse struct {
	Message       string   `json:"message"`
	KnowledgeBase string   `json:"knowledgeBaseId"`
	Uploaded      Document `json:"uploaded"`
}

type StagedUpload struct {
	ID                   string `json:"id"`
	FileName             string `json:"fileName"`
	Path                 string `json:"-"`
	Size                 int64  `json:"size"`
	SizeLabel            string `json:"sizeLabel"`
	SHA256               string `json:"sha256"`
	CreatedAt            string `json:"createdAt"`
	ExpiresAt            string `json:"expiresAt"`
	Status               string `json:"status"`
	Source               string `json:"source,omitempty"`
	ConsumedAt           string `json:"consumedAt,omitempty"`
	OwnerUserID          string `json:"-"`
	OwnerAPIKeyID        string `json:"-"`
	ProcessingOwner      string `json:"-"`
	ProcessingAttempt    int    `json:"-"`
	ProcessingLeaseUntil string `json:"-"`
}

type StageUploadResponse struct {
	Message  string       `json:"message"`
	Staged   StagedUpload `json:"staged"`
	UploadID string       `json:"uploadId"`
}

type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ChatModelConfig struct {
	Provider            string  `json:"provider"`
	BaseURL             string  `json:"baseUrl"`
	Model               string  `json:"model"`
	APIKey              string  `json:"apiKey"`
	Temperature         float64 `json:"temperature"`
	ContextMessageLimit int     `json:"contextMessageLimit"`
}

type EmbeddingModelConfig struct {
	Provider string `json:"provider"`
	BaseURL  string `json:"baseUrl"`
	Model    string `json:"model"`
	APIKey   string `json:"apiKey"`
}

type ModelConfigSnapshot struct {
	Chat      ChatModelConfig
	Embedding EmbeddingModelConfig
}

type ChatCompletionRequest struct {
	ConversationID          string               `json:"conversationId"`
	Model                   string               `json:"model"`
	Think                   *bool                `json:"think,omitempty"`
	Messages                []ChatMessage        `json:"messages"`
	KnowledgeBaseID         string               `json:"knowledgeBaseId"`
	DocumentID              string               `json:"documentId"`
	KnowledgeScope          string               `json:"knowledgeScope,omitempty"`
	RetrievalMode           string               `json:"retrievalMode,omitempty"`
	RerankStrategy          string               `json:"rerankStrategy,omitempty"`
	EnableQueryRewrite      *bool                `json:"enableQueryRewrite,omitempty"`
	QueryRewriteMaxVariants int                  `json:"queryRewriteMaxVariants,omitempty"`
	Config                  ChatModelConfig      `json:"config"`
	Embedding               EmbeddingModelConfig `json:"embedding"`
	ModelConfigSnapshot     *ModelConfigSnapshot `json:"-"`
	RetrievalConfigSnapshot *RetrievalConfig     `json:"-"`
	// EmbeddingIndexBaseURL is the original Ollama endpoint when the eval CLI
	// connects to that same service from outside Docker.
	EmbeddingIndexBaseURL string `json:"-"`
}

type ChatCompletionChoice struct {
	Index   int         `json:"index"`
	Message ChatMessage `json:"message"`
}

type ChatCompletionResponse struct {
	ID       string                 `json:"id"`
	Object   string                 `json:"object"`
	Created  int64                  `json:"created"`
	Model    string                 `json:"model"`
	Choices  []ChatCompletionChoice `json:"choices"`
	Metadata map[string]any         `json:"metadata"`
}

type ToolUseMetadata struct {
	ToolName        string         `json:"toolName"`
	Reason          string         `json:"reason"`
	PermissionLevel string         `json:"permissionLevel"`
	Arguments       map[string]any `json:"arguments,omitempty"`
	Data            map[string]any `json:"data,omitempty"`
	IsError         bool           `json:"isError,omitempty"`
	Error           string         `json:"error,omitempty"`
}

type ConfigUpdateRequest struct {
	Chat      ChatConfig      `json:"chat"`
	Embedding EmbeddingConfig `json:"embedding"`
	MCP       MCPConfig       `json:"mcp"`
	Retrieval RetrievalConfig `json:"retrieval"`
}

type Conversation struct {
	ID              string              `json:"id"`
	Title           string              `json:"title"`
	KnowledgeBaseID string              `json:"knowledgeBaseId"`
	DocumentID      string              `json:"documentId"`
	KnowledgeScope  string              `json:"knowledgeScope"`
	ScopeVersion    int                 `json:"scopeVersion"`
	CreatedAt       string              `json:"createdAt"`
	UpdatedAt       string              `json:"updatedAt"`
	Messages        []StoredChatMessage `json:"messages"`
}

type StoredChatMessage struct {
	ID        string         `json:"id"`
	Role      string         `json:"role"`
	Content   string         `json:"content"`
	CreatedAt string         `json:"createdAt"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

type ConversationListItem struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	KnowledgeBaseID string `json:"knowledgeBaseId"`
	DocumentID      string `json:"documentId"`
	KnowledgeScope  string `json:"knowledgeScope"`
	ScopeVersion    int    `json:"scopeVersion"`
	CreatedAt       string `json:"createdAt"`
	UpdatedAt       string `json:"updatedAt"`
	MessageCount    int    `json:"messageCount"`
}

type SaveConversationRequest struct {
	ID              string              `json:"id"`
	Title           string              `json:"title"`
	KnowledgeBaseID string              `json:"knowledgeBaseId"`
	DocumentID      string              `json:"documentId"`
	KnowledgeScope  string              `json:"knowledgeScope,omitempty"`
	Messages        []StoredChatMessage `json:"messages"`
}

type EditMessageRequest struct {
	Content string `json:"content"`
}

type ErrorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"requestId,omitempty"`
}

type APIError struct {
	Error ErrorDetail `json:"error"`
}

type EvalSourceDocument struct {
	KnowledgeBaseID string   `json:"knowledge_base_id"`
	DocumentID      string   `json:"document_id"`
	ChunkID         string   `json:"chunk_id"`
	EvidenceID      string   `json:"evidence_id,omitempty"`
	CharStart       int      `json:"char_start,omitempty"`
	CharEnd         int      `json:"char_end,omitempty"`
	LineStart       int      `json:"line_start,omitempty"`
	LineEnd         int      `json:"line_end,omitempty"`
	TableRow        int      `json:"table_row,omitempty"`
	TableColumns    []string `json:"table_columns,omitempty"`
}

type EvalGroundTruthCase struct {
	ID              string               `json:"id"`
	Question        string               `json:"question"`
	Answer          string               `json:"answer"`
	AnswerSnippets  []string             `json:"answer_snippets"`
	SourceDocuments []EvalSourceDocument `json:"source_documents"`
	AnswerType      string               `json:"answer_type"`
	Difficulty      string               `json:"difficulty"`
	ReviewStatus    string               `json:"review_status,omitempty"`
	Disabled        bool                 `json:"disabled,omitempty"`
	Notes           string               `json:"notes,omitempty"`
}

type EvalDataset struct {
	ID              string                `json:"id"`
	Name            string                `json:"name"`
	Kind            string                `json:"kind,omitempty"`
	KnowledgeBaseID string                `json:"knowledgeBaseId,omitempty"`
	DocumentID      string                `json:"documentId,omitempty"`
	Count           int                   `json:"count"`
	DocumentCount   int                   `json:"documentCount"`
	CreatedAt       string                `json:"createdAt"`
	UpdatedAt       string                `json:"updatedAt,omitempty"`
	Items           []EvalGroundTruthCase `json:"items"`
}

type EvalDatasetSummary struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Kind            string `json:"kind,omitempty"`
	KnowledgeBaseID string `json:"knowledgeBaseId,omitempty"`
	DocumentID      string `json:"documentId,omitempty"`
	Count           int    `json:"count"`
	DocumentCount   int    `json:"documentCount"`
	CreatedAt       string `json:"createdAt"`
	UpdatedAt       string `json:"updatedAt,omitempty"`
}

type GenerateEvalDatasetRequest struct {
	KnowledgeBaseID string `json:"knowledgeBaseId"`
	DocumentID      string `json:"documentId"`
	MaxPerDocument  int    `json:"maxPerDocument"`
}

type GenerateEvalDatasetResponse struct {
	DatasetID       string                `json:"datasetId,omitempty"`
	KnowledgeBaseID string                `json:"knowledgeBaseId,omitempty"`
	DocumentID      string                `json:"documentId,omitempty"`
	Count           int                   `json:"count"`
	DocumentCount   int                   `json:"documentCount"`
	CreatedAt       string                `json:"createdAt,omitempty"`
	Items           []EvalGroundTruthCase `json:"items"`
}

type AddEvalDatasetCandidateRequest struct {
	KnowledgeBaseID string              `json:"knowledgeBaseId"`
	DocumentID      string              `json:"documentId"`
	Item            EvalGroundTruthCase `json:"item"`
}

type AddEvalDatasetCandidateResponse struct {
	Dataset EvalDatasetSummary  `json:"dataset"`
	Item    EvalGroundTruthCase `json:"item"`
	Created bool                `json:"created"`
}

type UpdateEvalDatasetItemRequest struct {
	Item EvalGroundTruthCase `json:"item"`
}

type UpdateEvalDatasetItemResponse struct {
	Dataset EvalDatasetSummary  `json:"dataset"`
	Item    EvalGroundTruthCase `json:"item"`
}

type DeleteEvalDatasetItemResponse struct {
	Dataset EvalDatasetSummary `json:"dataset"`
	Deleted string             `json:"deleted"`
}

type RunEvalDatasetRequest struct {
	IncludeDisabled         bool   `json:"includeDisabled,omitempty"`
	TopK                    int    `json:"topK,omitempty"`
	SearchMode              string `json:"searchMode,omitempty"`
	RerankStrategy          string `json:"rerankStrategy,omitempty"`
	EnableQueryRewrite      *bool  `json:"enableQueryRewrite,omitempty"`
	QueryRewriteMaxVariants int    `json:"queryRewriteMaxVariants,omitempty"`
}

type EvalRunMetrics struct {
	TotalCases                  int     `json:"totalCases"`
	HitCount                    int     `json:"hitCount"`
	MissCount                   int     `json:"missCount"`
	HitRate                     float64 `json:"hitRate"`
	MRR                         float64 `json:"mrr"`
	LatencyP50Ms                int64   `json:"latencyP50Ms"`
	LatencyP95Ms                int64   `json:"latencyP95Ms"`
	LowConfidence               int     `json:"lowConfidence"`
	ErrorCount                  int     `json:"errorCount"`
	SkippedDisabled             int     `json:"skippedDisabled"`
	EvidenceSupportedCount      int     `json:"evidenceSupportedCount"`
	EvidenceSupportRate         float64 `json:"evidenceSupportRate"`
	CitationMismatchCount       int     `json:"citationMismatchCount"`
	DirectEvidenceHitCount      int     `json:"directEvidenceHitCount"`
	DirectEvidenceHitRate       float64 `json:"directEvidenceHitRate"`
	EvidenceGateDroppedCount    int     `json:"evidenceGateDroppedCount"`
	EvidenceGateAffectedCases   int     `json:"evidenceGateAffectedCases"`
	EvidenceGateEmptyResults    int     `json:"evidenceGateEmptyResults"`
	CitationPrecision           float64 `json:"citationPrecision"`
	EvidenceCoverage            float64 `json:"evidenceCoverage"`
	IrrelevantEvidenceRate      float64 `json:"irrelevantEvidenceRate"`
	CitationLocationMissingRate float64 `json:"citationLocationMissingRate"`
}

type EvalRunCaseResult struct {
	CaseID                      string                   `json:"caseId"`
	Question                    string                   `json:"question"`
	ExpectedAnswer              string                   `json:"expectedAnswer"`
	Hit                         bool                     `json:"hit"`
	HitRank                     int                      `json:"hitRank"`
	ReciprocalRank              float64                  `json:"reciprocalRank"`
	MatchedBy                   string                   `json:"matchedBy,omitempty"`
	ElapsedMs                   int64                    `json:"elapsedMs"`
	LowConfidence               bool                     `json:"lowConfidence"`
	Confidence                  RetrievalDebugConfidence `json:"confidence,omitempty"`
	EvidenceSupport             bool                     `json:"evidenceSupport"`
	EvidenceIssue               string                   `json:"evidenceIssue,omitempty"`
	DirectEvidence              bool                     `json:"directEvidence"`
	EvidenceGateInputCount      int                      `json:"evidenceGateInputCount"`
	EvidenceGateOutputCount     int                      `json:"evidenceGateOutputCount"`
	EvidenceGateDroppedCount    int                      `json:"evidenceGateDroppedCount"`
	CitationPrecision           float64                  `json:"citationPrecision"`
	EvidenceCoverage            float64                  `json:"evidenceCoverage"`
	IrrelevantEvidenceRate      float64                  `json:"irrelevantEvidenceRate"`
	CitationLocationMissingRate float64                  `json:"citationLocationMissingRate"`
	Error                       string                   `json:"error,omitempty"`
	Retrieved                   []RetrievalDebugChunk    `json:"retrieved"`
}

type RunEvalDatasetResponse struct {
	RunID                       string              `json:"runId"`
	DatasetID                   string              `json:"datasetId"`
	DatasetName                 string              `json:"datasetName"`
	KnowledgeBaseID             string              `json:"knowledgeBaseId,omitempty"`
	DocumentID                  string              `json:"documentId,omitempty"`
	SearchMode                  string              `json:"searchMode"`
	RerankStrategy              string              `json:"rerankStrategy"`
	QueryRewriteUsed            bool                `json:"queryRewriteUsed"`
	TopK                        int                 `json:"topK,omitempty"`
	QueryRewriteMaxVariants     int                 `json:"queryRewriteMaxVariants,omitempty"`
	ComparisonFingerprint       string              `json:"comparisonFingerprint,omitempty"`
	ComparisonUnavailableReason string              `json:"comparisonUnavailableReason,omitempty"`
	StartedAt                   string              `json:"startedAt"`
	ElapsedMs                   int64               `json:"elapsedMs"`
	Metrics                     EvalRunMetrics      `json:"metrics"`
	Cases                       []EvalRunCaseResult `json:"cases"`
}

type EvalRunSummary struct {
	RunID                       string         `json:"runId"`
	DatasetID                   string         `json:"datasetId"`
	DatasetName                 string         `json:"datasetName"`
	KnowledgeBaseID             string         `json:"knowledgeBaseId,omitempty"`
	DocumentID                  string         `json:"documentId,omitempty"`
	SearchMode                  string         `json:"searchMode"`
	RerankStrategy              string         `json:"rerankStrategy"`
	QueryRewriteUsed            bool           `json:"queryRewriteUsed"`
	TopK                        int            `json:"topK,omitempty"`
	QueryRewriteMaxVariants     int            `json:"queryRewriteMaxVariants,omitempty"`
	ComparisonFingerprint       string         `json:"comparisonFingerprint,omitempty"`
	ComparisonUnavailableReason string         `json:"comparisonUnavailableReason,omitempty"`
	StartedAt                   string         `json:"startedAt"`
	ElapsedMs                   int64          `json:"elapsedMs"`
	Metrics                     EvalRunMetrics `json:"metrics"`
}

type EvalRunListResponse struct {
	Items []EvalRunSummary `json:"items"`
}

type RetrievalDebugRequest struct {
	Query                   string `json:"query"`
	KnowledgeBaseID         string `json:"knowledgeBaseId"`
	DocumentID              string `json:"documentId"`
	TopK                    int    `json:"topK"`
	SearchMode              string `json:"searchMode,omitempty"`
	RerankStrategy          string `json:"rerankStrategy,omitempty"`
	EnableQueryRewrite      *bool  `json:"enableQueryRewrite,omitempty"`
	QueryRewriteMaxVariants int    `json:"queryRewriteMaxVariants,omitempty"`
	Verbose                 bool   `json:"verbose,omitempty"`
}

type RetrievalDebugChunk struct {
	ID                string   `json:"id"`
	EvidenceID        string   `json:"evidenceId,omitempty"`
	KnowledgeBaseID   string   `json:"knowledgeBaseId"`
	DocumentID        string   `json:"documentId"`
	DocumentName      string   `json:"documentName"`
	Index             int      `json:"index"`
	Kind              string   `json:"kind"`
	Score             float64  `json:"score"`
	Text              string   `json:"text"`
	CharStart         int      `json:"charStart,omitempty"`
	CharEnd           int      `json:"charEnd,omitempty"`
	LineStart         int      `json:"lineStart,omitempty"`
	LineEnd           int      `json:"lineEnd,omitempty"`
	TableRow          int      `json:"tableRow,omitempty"`
	TableColumns      []string `json:"tableColumns,omitempty"`
	MatchReasons      []string `json:"matchReasons,omitempty"`
	RetrievalChannels []string `json:"retrievalChannels,omitempty"`
	DenseRank         int      `json:"denseRank,omitempty"`
	SparseRank        int      `json:"sparseRank,omitempty"`
}

type RetrievalDebugTraceStep struct {
	Stage       string         `json:"stage"`
	Status      string         `json:"status"`
	Reason      string         `json:"reason,omitempty"`
	InputCount  int            `json:"inputCount,omitempty"`
	OutputCount int            `json:"outputCount,omitempty"`
	ElapsedMs   int64          `json:"elapsedMs,omitempty"`
	Details     map[string]any `json:"details,omitempty"`
}

type RetrievalDebugConfidence struct {
	Status           string   `json:"status"`
	Summary          string   `json:"summary"`
	Reasons          []string `json:"reasons,omitempty"`
	Suggestions      []string `json:"suggestions,omitempty"`
	TopScore         float64  `json:"topScore"`
	AverageScore     float64  `json:"averageScore"`
	EvidenceCoverage float64  `json:"evidenceCoverage"`
}

type RetrievalDebugResponse struct {
	Query                    string                        `json:"query"`
	KnowledgeBaseID          string                        `json:"knowledgeBaseId,omitempty"`
	DocumentID               string                        `json:"documentId,omitempty"`
	SearchMode               string                        `json:"searchMode"`
	RerankStrategy           string                        `json:"rerankStrategy"`
	QueryRewriteUsed         bool                          `json:"queryRewriteUsed"`
	QueryVariants            []string                      `json:"queryVariants,omitempty"`
	ElapsedMs                int64                         `json:"elapsedMs"`
	Count                    int                           `json:"count"`
	LowConfidence            bool                          `json:"lowConfidence"`
	Confidence               RetrievalDebugConfidence      `json:"confidence"`
	EvidenceGateInputCount   int                           `json:"evidenceGateInputCount"`
	EvidenceGateOutputCount  int                           `json:"evidenceGateOutputCount"`
	EvidenceGateDroppedCount int                           `json:"evidenceGateDroppedCount"`
	ContextPreview           string                        `json:"contextPreview"`
	Sources                  []map[string]string           `json:"sources"`
	EvalCandidate            *EvalGroundTruthCase          `json:"evalCandidate,omitempty"`
	Trace                    []RetrievalDebugTraceStep     `json:"trace,omitempty"`
	Items                    []RetrievalDebugChunk         `json:"items"`
	VerboseDetails           *RetrievalDebugVerboseDetails `json:"verboseDetails,omitempty"`
}

type RetrievalDebugVerboseDetails struct {
	QueryEmbeddingMs       int64                     `json:"queryEmbeddingMs,omitempty"`
	VectorSearchMs         int64                     `json:"vectorSearchMs,omitempty"`
	RerankMs               int64                     `json:"rerankMs,omitempty"`
	MMRMs                  int64                     `json:"mmrMs,omitempty"`
	CandidatesCount        int                       `json:"candidatesCount"`
	AfterRerankCount       int                       `json:"afterRerankCount"`
	AfterMMRCount          int                       `json:"afterMMRCount"`
	AfterEvidenceGateCount int                       `json:"afterEvidenceGateCount"`
	TopCandidates          []RetrievalDebugChunk     `json:"topCandidates,omitempty"`
	TopAfterRerank         []RetrievalDebugChunk     `json:"topAfterRerank,omitempty"`
	TopAfterMMR            []RetrievalDebugChunk     `json:"topAfterMMR,omitempty"`
	TopAfterEvidenceGate   []RetrievalDebugChunk     `json:"topAfterEvidenceGate,omitempty"`
	MMREffect              *MMREffectAnalysis        `json:"mmrEffect,omitempty"`
	QueryRewriteDetails    *QueryRewriteDebugDetails `json:"queryRewriteDetails,omitempty"`
}

type MMREffectAnalysis struct {
	RemovedDuplicates int                   `json:"removedDuplicates"`
	ReorderedItems    int                   `json:"reorderedItems"`
	DiversityScore    float64               `json:"diversityScore"`
	BeforeMMR         []RetrievalDebugChunk `json:"beforeMMR,omitempty"`
	AfterMMR          []RetrievalDebugChunk `json:"afterMMR,omitempty"`
	RankingChanges    []RankingChange       `json:"rankingChanges,omitempty"`
}

type RankingChange struct {
	ChunkID      string  `json:"chunkId"`
	DocumentName string  `json:"documentName"`
	BeforeRank   int     `json:"beforeRank"`
	AfterRank    int     `json:"afterRank"`
	ScoreBefore  float64 `json:"scoreBefore"`
	ScoreAfter   float64 `json:"scoreAfter"`
}

type QueryRewriteDebugDetails struct {
	OriginalQuery    string   `json:"originalQuery"`
	RewrittenQueries []string `json:"rewrittenQueries"`
	RewriteMs        int64    `json:"rewriteMs"`
	TotalQueries     int      `json:"totalQueries"`
	HitsPerQuery     []int    `json:"hitsPerQuery,omitempty"`
}
