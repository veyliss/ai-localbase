import { useEffect, useState } from 'react'
import type { ChatSourceMetadata } from '../../App'
import { fetchKnowledgeBaseDocumentDetail, type DocumentDetailResponse } from '../../services/api'
import DocumentDetailDialog from '../knowledge/DocumentDetailDialog'

interface CitationSourcePreviewProps {
  source: ChatSourceMetadata | null
  onClose: () => void
  onAskDocument: (knowledgeBaseId: string, documentId: string) => void
}

interface CitationResult {
  source: ChatSourceMetadata
  attempt: number
  detail?: DocumentDetailResponse
  error?: string
  retryable?: boolean
}

const SOURCE_NOT_FOUND = '找不到引用所指的知识库或文档，仍可查看回答中保存的片段。'

const ActiveCitationSourcePreview = ({
  source,
  onClose,
  onAskDocument,
}: Omit<CitationSourcePreviewProps, 'source'> & { source: ChatSourceMetadata }) => {
  const [attempt, setAttempt] = useState(0)
  const [result, setResult] = useState<CitationResult | null>(null)
  const { knowledgeBaseId, documentId, chunkId } = source
  const currentResult = result?.source === source && result.attempt === attempt ? result : null

  useEffect(() => {
    let active = true

    const loadDocument = async () => {
      if (!knowledgeBaseId || !documentId) {
        setResult({ source, attempt, error: SOURCE_NOT_FOUND })
        return
      }

      try {
        const detail = await fetchKnowledgeBaseDocumentDetail(knowledgeBaseId, documentId, chunkId)
        if (active) setResult({ source, attempt, detail })
      } catch (error) {
        if (!active) return
        const message = error instanceof Error ? error.message.toLowerCase().trim() : ''
        const missing = message === 'knowledge base not found' || message === 'document not found'
        setResult({
          source,
          attempt,
          error: missing ? SOURCE_NOT_FOUND : '原文加载失败，请重试。',
          retryable: !missing,
        })
      }
    }

    queueMicrotask(() => {
      if (active) void loadDocument()
    })
    return () => { active = false }
  }, [attempt, chunkId, documentId, knowledgeBaseId, source])

  return (
    <DocumentDetailDialog
      citation={{ documentName: source.documentName, excerpt: source.citationSnippet || source.snippet || '' }}
      detail={currentResult?.detail ?? null}
      error={currentResult?.error ?? ''}
      focusChunkId={chunkId}
      loading={!currentResult}
      onAskDocument={knowledgeBaseId && documentId ? () => {
        onClose()
        onAskDocument(knowledgeBaseId, documentId)
      } : undefined}
      onClose={onClose}
      onRetry={currentResult?.retryable ? () => setAttempt((current) => current + 1) : undefined}
    />
  )
}

const CitationSourcePreview = ({ source, ...actions }: CitationSourcePreviewProps) => (
  source ? <ActiveCitationSourcePreview {...actions} source={source} /> : null
)

export default CitationSourcePreview
