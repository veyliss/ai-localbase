import React, { useCallback, useEffect, useRef, useState } from 'react'
import type { KnowledgeBase } from '../../App'
import type { KnowledgeBaseHealthResponse } from '../../services/api'
import AppIcon from '../common/AppIcon'
import { healthStatusLabel } from './knowledgeLabels'

interface KnowledgeBaseSwitcherProps {
  knowledgeBases: KnowledgeBase[]
  healthByKnowledgeBase: Record<string, KnowledgeBaseHealthResponse>
  selectedKnowledgeBaseId: string | null
  onSelectKnowledgeBase: (knowledgeBaseId: string) => void
  onDeleteKnowledgeBase: (knowledgeBaseId: string) => void
  onCreate: () => void
}

const KnowledgeBaseSwitcher: React.FC<KnowledgeBaseSwitcherProps> = ({
  knowledgeBases,
  healthByKnowledgeBase,
  selectedKnowledgeBaseId,
  onSelectKnowledgeBase,
  onDeleteKnowledgeBase,
  onCreate,
}) => {
  const [open, setOpen] = useState(false)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const rootRef = useRef<HTMLDivElement | null>(null)
  const triggerRef = useRef<HTMLButtonElement | null>(null)
  const itemRefs = useRef<Array<HTMLButtonElement | null>>([])
  const deleteRef = useRef<HTMLButtonElement | null>(null)

  const current = knowledgeBases.find((item) => item.id === selectedKnowledgeBaseId) ?? knowledgeBases[0] ?? null
  const currentBadge = current ? healthByKnowledgeBase[current.id] : undefined
  const currentTone = currentBadge ? healthStatusLabel(currentBadge.status) : null

  const close = useCallback((refocusTrigger = false) => {
    setOpen(false)
    setConfirmDelete(false)
    if (refocusTrigger) triggerRef.current?.focus()
  }, [])

  useEffect(() => {
    if (!open) return

    const handlePointerDown = (event: PointerEvent) => {
      if (!rootRef.current?.contains(event.target as Node)) close()
    }
    document.addEventListener('pointerdown', handlePointerDown)
    return () => document.removeEventListener('pointerdown', handlePointerDown)
  }, [open, close])

  useEffect(() => {
    if (!open) {
      itemRefs.current = []
      return
    }
    const focusTarget = confirmDelete ? deleteRef.current : itemRefs.current.find(Boolean) ?? null
    focusTarget?.focus()
  }, [open, confirmDelete])

  const handleKeyDown = (event: React.KeyboardEvent<HTMLDivElement>) => {
    if (event.key === 'Escape') {
      event.stopPropagation()
      close(true)
      return
    }
    if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return

    const items = itemRefs.current.filter(Boolean) as HTMLButtonElement[]
    if (items.length === 0) return
    event.preventDefault()
    const currentIndex = items.findIndex((item) => item === document.activeElement)
    const step = event.key === 'ArrowDown' ? 1 : -1
    const nextIndex = (currentIndex + step + items.length) % items.length
    items[nextIndex]?.focus()
  }

  return (
    <div className="kb-switcher" ref={rootRef} onKeyDown={handleKeyDown}>
      <button
        aria-expanded={open}
        aria-haspopup="menu"
        className="kb-switcher-trigger"
        onClick={() => setOpen((value) => !value)}
        ref={triggerRef}
        title={current?.description || current?.name}
        type="button"
      >
        <span className="kb-switcher-icon" aria-hidden="true">
          <AppIcon name="database" size={15} />
        </span>
        <span className="kb-switcher-name">{current?.name ?? '选择知识库'}</span>
        {currentTone && (
          <span
            aria-label={`索引健康：${currentTone.text}`}
            className="kb-health-dot"
            style={{ background: currentTone.color }}
          />
        )}
        <span className="kb-switcher-count">{knowledgeBases.length} 个库</span>
        <span aria-hidden="true" className="kb-switcher-caret">
          <AppIcon name="chevronDown" size={14} />
        </span>
      </button>

      {open && (
        <div aria-label="知识库列表" className="kb-switcher-panel" role="menu">
          {knowledgeBases.map((knowledgeBase, index) => {
            const badge = healthByKnowledgeBase[knowledgeBase.id]
            const tone = badge ? healthStatusLabel(badge.status) : null
            const isActive = knowledgeBase.id === current?.id
            return (
              <button
                aria-checked={isActive}
                className="kb-switcher-option"
                key={knowledgeBase.id}
                onClick={() => {
                  onSelectKnowledgeBase(knowledgeBase.id)
                  close(true)
                }}
                ref={(element) => {
                  itemRefs.current[index] = element
                }}
                role="menuitemradio"
                type="button"
              >
                <span
                  aria-hidden="true"
                  className="kb-health-dot"
                  style={{ background: tone?.color ?? 'var(--text-tertiary)' }}
                />
                <span className="kb-switcher-option-name">{knowledgeBase.name}</span>
                {isActive && (
                  <span aria-hidden="true" className="kb-switcher-check">
                    <AppIcon name="check" size={14} />
                  </span>
                )}
                <span className="kb-switcher-option-count">{knowledgeBase.documents.length}</span>
              </button>
            )
          })}

          <div className="kb-switcher-divider" />

          <button
            className="kb-switcher-footer"
            onClick={() => {
              close()
              onCreate()
            }}
            role="menuitem"
            type="button"
          >
            <AppIcon name="plus" size={15} />
            <span>新建知识库</span>
          </button>

          {current && (
            confirmDelete ? (
              <div className="kb-switcher-delete-confirm" role="group">
                <span>删除「{current.name}」及其全部文档？</span>
                <div>
                  <button
                    className="kb-switcher-delete-yes"
                    onClick={() => {
                      onDeleteKnowledgeBase(current.id)
                      close(true)
                    }}
                    ref={deleteRef}
                    type="button"
                  >
                    确认删除
                  </button>
                  <button onClick={() => setConfirmDelete(false)} type="button">取消</button>
                </div>
              </div>
            ) : (
              <button
                className="kb-switcher-footer kb-switcher-footer--danger"
                onClick={() => setConfirmDelete(true)}
                role="menuitem"
                type="button"
              >
                <AppIcon name="trash" size={15} />
                <span>删除当前知识库</span>
              </button>
            )
          )}
        </div>
      )}
    </div>
  )
}

export default KnowledgeBaseSwitcher
