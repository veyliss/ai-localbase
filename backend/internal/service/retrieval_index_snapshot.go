package service

import (
	"errors"
	"log"
	"strconv"
	"strings"

	"ai-localbase/internal/model"
)

// ErrRetrievalIndexChanged allows clients to retry with the current index generation.
var ErrRetrievalIndexChanged = errors.New("检索期间索引已变化，请重试")

// retrievalIndexSnapshot ties the documents allowed in a query to the same
// generations whose Embedding fingerprints were checked before embedding.
type retrievalIndexSnapshot struct {
	knowledgeBaseIDs []string
	documentID       string
	documents        map[string][]model.Document
	signature        string
}

func (s *AppService) readRetrievalIndex(knowledgeBaseIDs []string, documentID string) retrievalIndexSnapshot {
	index := retrievalIndexSnapshot{
		knowledgeBaseIDs: append([]string(nil), knowledgeBaseIDs...),
		documentID:       strings.TrimSpace(documentID),
		documents:        make(map[string][]model.Document, len(knowledgeBaseIDs)),
	}
	if s != nil && s.state != nil {
		s.state.Mu.RLock()
		for _, id := range knowledgeBaseIDs {
			kb, ok := s.state.KnowledgeBases[id]
			if !ok {
				continue
			}
			var documents []model.Document
			for _, document := range kb.Documents {
				document.ID = strings.TrimSpace(document.ID)
				if document.ID == "" || !isRetrievableDocument(document) || (index.documentID != "" && index.documentID != document.ID) {
					continue
				}
				documents = append(documents, document)
			}
			index.documents[id] = documents
		}
		s.state.Mu.RUnlock()
	}

	parts := []string{index.documentID}
	for _, id := range knowledgeBaseIDs {
		documents, exists := index.documents[id]
		parts = append(parts, id, strconv.FormatBool(exists), strconv.Itoa(len(documents)))
		for _, doc := range documents {
			parts = append(parts, doc.ID, doc.Name, doc.IndexFence, doc.EmbeddingFingerprint,
				doc.Checksum, doc.IndexRunID, strconv.Itoa(doc.Version), strconv.Itoa(doc.IndexVersion), strconv.Itoa(doc.ChunkCount))
		}
	}
	index.signature = retrievalCacheSignature(parts...)
	return index
}

func (s *AppService) confirmRetrievalIndex(index retrievalIndexSnapshot) error {
	if current := s.readRetrievalIndex(index.knowledgeBaseIDs, index.documentID); current.signature != index.signature {
		return ErrRetrievalIndexChanged
	}
	return nil
}

func (index retrievalIndexSnapshot) hasDocuments() bool {
	for _, docs := range index.documents {
		if len(docs) > 0 {
			return true
		}
	}
	return false
}

func (index retrievalIndexSnapshot) queryFilter(knowledgeBaseID, documentID string) (map[string]any, bool) {
	documents := index.documents[knowledgeBaseID]
	if len(documents) == 0 {
		return nil, false
	}
	if documentID == "" {
		return indexFenceFilterForDocuments(nil, documents), true
	}
	for _, doc := range documents {
		if doc.ID == documentID {
			return appendIndexFenceMust(documentFilter(documentID), doc.IndexFence), true
		}
	}
	return nil, false
}

func (index retrievalIndexSnapshot) filterChunks(req model.ChatCompletionRequest, chunks []RetrievedChunk) []RetrievedChunk {
	if len(chunks) == 0 {
		return nil
	}
	allowedKnowledgeBases := make(map[string]map[string]string, len(index.documents))
	for id, docs := range index.documents {
		fences := make(map[string]string, len(docs))
		for _, doc := range docs {
			fences[doc.ID] = strings.TrimSpace(doc.IndexFence)
		}
		allowedKnowledgeBases[id] = fences
	}

	filtered := make([]RetrievedChunk, 0, len(chunks))
	for _, chunk := range chunks {
		documents := allowedKnowledgeBases[strings.TrimSpace(chunk.KnowledgeBaseID)]
		fence, allowed := documents[strings.TrimSpace(chunk.DocumentID)]
		if allowed && strings.TrimSpace(chunk.IndexFence) == fence {
			filtered = append(filtered, chunk)
		}
	}
	if len(filtered) != len(chunks) {
		log.Printf("retrieval scope filter dropped %d/%d chunks for knowledgeBaseId=%q documentId=%q",
			len(chunks)-len(filtered), len(chunks), strings.TrimSpace(req.KnowledgeBaseID), index.documentID)
	}
	return filtered
}
