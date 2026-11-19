import React from 'react'
import type { KnowledgeBase } from '../../App'
import type { KnowledgeBaseHealthResponse } from '../../services/api'
import DocumentScopePicker from './DocumentScopePicker'

interface WorkspaceStatusBandProps {
  knowledgeBase: KnowledgeBase
  health: KnowledgeBaseHealthResponse | undefined
  selectedDocumentId: string | null
  attentionCount: number
  attentionActive: boolean
  onSelectDocument: (documentId: string | null) => void
  onToggleAttention: () => void
  trailing?: React.ReactNode
}

const WorkspaceStatusBand: React.FC<WorkspaceStatusBandProps> = ({
  knowledgeBase,
  health,
  selectedDocumentId,
  attentionCount,
  attentionActive,
  onSelectDocument,
  onToggleAttention,
  trailing,
}) => {
  const metrics = health?.metrics
  const indexedCount = metrics?.indexedCount
    ?? knowledgeBase.documents.filter((document) => document.status === 'indexed').length

  return (
    <section className="kb-status-band">
      <h3 className="kb-band-name" id="knowledge-panel-title" title={knowledgeBase.name}>
        {knowledgeBase.name}
      </h3>
      <p className="kb-band-desc" title={knowledgeBase.description}>
        {knowledgeBase.description || '未填写描述'}
        {(knowledgeBase.tags?.length ?? 0) > 0 && (
          <span className="kb-band-tags">
            {knowledgeBase.tags?.map((tag) => `#${tag}`).join(' ')}
          </span>
        )}
      </p>

      <span aria-hidden="true" className="kb-band-sep" />

      <div aria-label="知识库索引概览" className="kb-band-facts">
        <span>文档 <b>{metrics?.documentCount ?? knowledgeBase.documents.length}</b></span>
        <span>已索引 <b>{indexedCount}</b></span>
        <span>片段 <b>{metrics?.chunkCount ?? '-'}</b></span>
      </div>

      <DocumentScopePicker
        documents={knowledgeBase.documents}
        onSelectDocument={onSelectDocument}
        selectedDocumentId={selectedDocumentId}
      />

      {attentionCount > 0 && (
        <button
          aria-pressed={attentionActive}
          className="kb-band-attention"
          onClick={onToggleAttention}
          title="只看索引异常或失败的文档"
          type="button"
        >
          {attentionActive ? `取消筛选（${attentionCount}）` : `${attentionCount} 需要处理`}
        </button>
      )}

      {trailing && <div className="kb-band-trailing">{trailing}</div>}
    </section>
  )
}

export default WorkspaceStatusBand
