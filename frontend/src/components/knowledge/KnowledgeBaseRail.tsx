import React, { useState } from 'react'
import type { KnowledgeBase } from '../../App'
import type { KnowledgeBaseHealthResponse } from '../../services/api'
import AppIcon from '../common/AppIcon'
import { healthStatusLabel } from './knowledgeLabels'

interface KnowledgeBaseRailProps {
  knowledgeBases: KnowledgeBase[]
  selectedKnowledgeBaseId: string | null
  healthByKnowledgeBase: Record<string, KnowledgeBaseHealthResponse>
  onSelectKnowledgeBase: (knowledgeBaseId: string) => void
  onCreate: () => void
  onDeleteKnowledgeBase: (knowledgeBaseId: string) => void
}

const KnowledgeBaseRail: React.FC<KnowledgeBaseRailProps> = ({
  knowledgeBases,
  selectedKnowledgeBaseId,
  healthByKnowledgeBase,
  onSelectKnowledgeBase,
  onCreate,
  onDeleteKnowledgeBase,
}) => (
  <KnowledgeBaseRailContent
    healthByKnowledgeBase={healthByKnowledgeBase}
    knowledgeBases={knowledgeBases}
    onCreate={onCreate}
    onDeleteKnowledgeBase={onDeleteKnowledgeBase}
    onSelectKnowledgeBase={onSelectKnowledgeBase}
    selectedKnowledgeBaseId={selectedKnowledgeBaseId}
  />
)

const KnowledgeBaseRailContent: React.FC<KnowledgeBaseRailProps> = ({
  knowledgeBases,
  selectedKnowledgeBaseId,
  healthByKnowledgeBase,
  onSelectKnowledgeBase,
  onCreate,
  onDeleteKnowledgeBase,
}) => {
  const [deleteConfirmId, setDeleteConfirmId] = useState<string | null>(null)
  const selectedKnowledgeBase = knowledgeBases.find((knowledgeBase) => knowledgeBase.id === selectedKnowledgeBaseId)

  return (
    <aside className="kb-rail" aria-label="知识库导航">
      <div className="kb-rail-toolbar">
        <h4 className="kb-rail-label">知识库</h4>
        <button
          aria-label="新建知识库"
          className="kb-rail-tool"
          onClick={onCreate}
          title="新建知识库"
          type="button"
        >
          <AppIcon name="plus" size={15} />
        </button>
        {selectedKnowledgeBase && (
          <button
            aria-label="删除当前知识库"
            className="kb-rail-tool kb-rail-tool--danger"
            onClick={() => setDeleteConfirmId(selectedKnowledgeBase.id)}
            title="删除当前知识库"
            type="button"
          >
            <AppIcon name="trash" size={15} />
          </button>
        )}
      </div>

      {selectedKnowledgeBase && deleteConfirmId === selectedKnowledgeBase.id && (
        <div className="kb-rail-delete-confirm" role="group">
          <span>删除「{selectedKnowledgeBase.name}」及其全部文档？</span>
          <div>
            <button
              className="kb-rail-delete-yes"
              onClick={() => {
                onDeleteKnowledgeBase(selectedKnowledgeBase.id)
                setDeleteConfirmId(null)
              }}
              type="button"
            >
              确认删除
            </button>
            <button onClick={() => setDeleteConfirmId(null)} type="button">取消</button>
          </div>
        </div>
      )}

      <div className="kb-rail-list">
        {knowledgeBases.map((knowledgeBase) => {
          const health = healthByKnowledgeBase[knowledgeBase.id]
          const tone = health ? healthStatusLabel(health.status) : null
          const isSelected = selectedKnowledgeBaseId === knowledgeBase.id
          return (
            <button
              aria-current={isSelected ? 'true' : undefined}
              className={`kb-rail-item${isSelected ? ' kb-rail-item--active' : ''}`}
              key={knowledgeBase.id}
              onClick={() => {
                setDeleteConfirmId(null)
                onSelectKnowledgeBase(knowledgeBase.id)
              }}
              title={knowledgeBase.description || knowledgeBase.name}
              type="button"
            >
              <span
                aria-hidden="true"
                className="kb-health-dot"
                style={{ background: tone?.color ?? 'var(--text-tertiary)' }}
              />
              <span className="kb-rail-name">{knowledgeBase.name}</span>
              <span className="kb-rail-count">{knowledgeBase.documents.length}</span>
            </button>
          )
        })}
      </div>
    </aside>
  )
}

export default KnowledgeBaseRail
