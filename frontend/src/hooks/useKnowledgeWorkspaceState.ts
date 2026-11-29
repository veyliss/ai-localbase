import { useCallback, useMemo, useState } from 'react'
import type { DocumentItem, KnowledgeBase } from '../App'

export const useKnowledgeWorkspaceState = () => {
  const [knowledgeBases, setKnowledgeBases] = useState<KnowledgeBase[]>([])
  const [selectedKnowledgeBaseId, setSelectedKnowledgeBaseId] = useState<string | null>(null)
  const [selectedDocumentId, setSelectedDocumentId] = useState<string | null>(null)
  const [collapsedKnowledgeBases, setCollapsedKnowledgeBases] = useState<Record<string, boolean>>({})

  const selectedKnowledgeBase = useMemo(() => {
    if (selectedKnowledgeBaseId) {
      return knowledgeBases.find((knowledgeBase) => knowledgeBase.id === selectedKnowledgeBaseId) ?? null
    }
    if (!selectedDocumentId) return null

    // Older conversations can store a document ID without its knowledge base.
    const matchingBases = knowledgeBases.filter((knowledgeBase) => (
      knowledgeBase.documents.some((document) => document.id === selectedDocumentId)
    ))
    return matchingBases.length === 1 ? matchingBases[0] : null
  }, [knowledgeBases, selectedKnowledgeBaseId, selectedDocumentId])

  const selectedDocument = useMemo<DocumentItem | null>(() => {
    if (!selectedKnowledgeBase || !selectedDocumentId) {
      return null
    }
    return selectedKnowledgeBase.documents.find((document) => document.id === selectedDocumentId) ?? null
  }, [selectedDocumentId, selectedKnowledgeBase])

  const toggleKnowledgeBaseCollapse = useCallback((knowledgeBaseId: string) => {
    setCollapsedKnowledgeBases((current) => ({
      ...current,
      [knowledgeBaseId]: !current[knowledgeBaseId],
    }))
  }, [])

  return {
    knowledgeBases,
    setKnowledgeBases,
    selectedKnowledgeBaseId,
    setSelectedKnowledgeBaseId,
    selectedDocumentId,
    setSelectedDocumentId,
    collapsedKnowledgeBases,
    setCollapsedKnowledgeBases,
    selectedKnowledgeBase,
    selectedDocument,
    toggleKnowledgeBaseCollapse,
  }
}
