import React, { useDeferredValue, useEffect, useMemo, useState } from 'react'
import type { DocumentItem } from '../../App'
import type { KnowledgeBaseDocumentHealth } from '../../services/api'
import AppIcon, { type AppIconName } from '../common/AppIcon'
import { DOCUMENTS_PER_PAGE, getDocumentPage } from './documentListPagination'
import { documentNeedsAttention } from './documentNeedsAttention'
import { documentStatusLabel } from './knowledgeLabels'

interface DocumentListProps {
  documents: DocumentItem[]
  healthDocuments?: KnowledgeBaseDocumentHealth[]
  selectedDocumentId: string | null
  documentDetailLoadingId: string | null
  reindexingDocumentId: string | null
  attentionOnly: boolean
  onOpenDocumentDetail: (documentId: string) => void
  onAskDocument: (documentId: string) => void
  onReindexDocument: (documentId: string) => void
  onRemoveDocument: (documentId: string) => void
}

type SortField = 'name' | 'size' | 'uploadedAt'
type SortOrder = 'asc' | 'desc'

const documentIconName = (name: string): AppIconName => {
  const extension = name.split('.').pop()?.toLowerCase()
  return extension === 'csv' || extension === 'xlsx' ? 'database' : 'file'
}

const documentIconKind = (name: string) => {
  const extension = name.split('.').pop()?.toLowerCase()
  if (extension === 'csv' || extension === 'xlsx') return 'data'
  if (extension === 'pdf') return 'pdf'
  return 'text'
}

const rowDateLabel = (value: string) => {
  const date = new Date(value)
  const month = String(date.getMonth() + 1).padStart(2, '0')
  const day = String(date.getDate()).padStart(2, '0')
  return `${month}-${day}`
}

const DocumentList: React.FC<DocumentListProps> = ({
  documents,
  healthDocuments = [],
  selectedDocumentId,
  documentDetailLoadingId,
  reindexingDocumentId,
  attentionOnly,
  onOpenDocumentDetail,
  onAskDocument,
  onReindexDocument,
  onRemoveDocument,
}) => {
  const [sortField, setSortField] = useState<SortField>('uploadedAt')
  const [sortOrder, setSortOrder] = useState<SortOrder>('desc')
  const [searchQuery, setSearchQuery] = useState('')
  const deferredSearchQuery = useDeferredValue(searchQuery)
  const [currentPage, setCurrentPage] = useState(1)
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set())
  const [showBulkConfirm, setShowBulkConfirm] = useState(false)
  const [actionMenuId, setActionMenuId] = useState<string | null>(null)
  const [deleteConfirmId, setDeleteConfirmId] = useState<string | null>(null)
  const documentIdsKey = useMemo(
    () => documents.map((document) => document.id).join('|'),
    [documents],
  )

  const healthByDocumentId = useMemo(
    () => new Map(healthDocuments.map((item) => [item.documentId, item])),
    [healthDocuments],
  )

  useEffect(() => {
    setSelectedIds(new Set())
    setShowBulkConfirm(false)
    setActionMenuId(null)
    setDeleteConfirmId(null)
  }, [documentIdsKey])

  useEffect(() => {
    if (!actionMenuId) return

    const handlePointerDown = (event: PointerEvent) => {
      const target = event.target
      if (target instanceof Element && target.closest(`[data-document-actions="${actionMenuId}"]`)) {
        return
      }
      setActionMenuId(null)
      setDeleteConfirmId(null)
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') setActionMenuId(null)
    }

    document.addEventListener('pointerdown', handlePointerDown)
    document.addEventListener('keydown', handleKeyDown)
    return () => {
      document.removeEventListener('pointerdown', handlePointerDown)
      document.removeEventListener('keydown', handleKeyDown)
    }
  }, [actionMenuId])

  const filteredAndSortedDocuments = useMemo(() => {
    const query = deferredSearchQuery.trim().toLowerCase()
    const filtered = documents.filter((document) => {
      if (attentionOnly && !documentNeedsAttention(document, healthByDocumentId.get(document.id))) {
        return false
      }
      if (!query) return true
      return document.name.toLowerCase().includes(query)
        || Boolean(document.contentPreview?.toLowerCase().includes(query))
    })

    return [...filtered].sort((a, b) => {
      let comparison = 0
      if (sortField === 'name') comparison = a.name.localeCompare(b.name)
      if (sortField === 'size') comparison = (a.size || 0) - (b.size || 0)
      if (sortField === 'uploadedAt') {
        comparison = new Date(a.uploadedAt).getTime() - new Date(b.uploadedAt).getTime()
      }
      return sortOrder === 'asc' ? comparison : -comparison
    })
  }, [attentionOnly, deferredSearchQuery, documents, healthByDocumentId, sortField, sortOrder])

  const documentPage = useMemo(
    () => getDocumentPage(filteredAndSortedDocuments, currentPage),
    [currentPage, filteredAndSortedDocuments],
  )
  const pageCount = documentPage.pageCount
  const visiblePage = documentPage.page
  const pageDocuments = documentPage.items

  useEffect(() => {
    setCurrentPage(1)
  }, [attentionOnly, deferredSearchQuery, documentIdsKey, sortField, sortOrder])

  useEffect(() => {
    if (currentPage > pageCount) setCurrentPage(pageCount)
  }, [currentPage, pageCount])

  const handleSortChange = (value: string) => {
    const [field, order] = value.split(':') as [SortField, SortOrder]
    setSortField(field)
    setSortOrder(order)
  }

  const handleToggleSelectAll = () => {
    const pageIds = pageDocuments.map((document) => document.id)
    const allPageSelected = pageIds.every((documentId) => selectedIds.has(documentId))
    setSelectedIds((current) => {
      const next = new Set(current)
      pageIds.forEach((documentId) => {
        if (allPageSelected) next.delete(documentId)
        else next.add(documentId)
      })
      return next
    })
  }

  const handleToggleSelect = (documentId: string) => {
    setSelectedIds((current) => {
      const next = new Set(current)
      if (next.has(documentId)) next.delete(documentId)
      else next.add(documentId)
      return next
    })
    setShowBulkConfirm(false)
  }

  const handleBulkDelete = () => {
    selectedIds.forEach(onRemoveDocument)
    setSelectedIds(new Set())
    setShowBulkConfirm(false)
  }

  const allSelected = pageDocuments.length > 0 && pageDocuments.every((document) => selectedIds.has(document.id))

  const closeActionMenu = (event: React.MouseEvent<HTMLButtonElement>) => {
    event.currentTarget.closest('[data-document-actions]')?.querySelector<HTMLButtonElement>('.kb-doc-more')?.focus()
    setActionMenuId(null)
  }

  return (
    <section className="kb-docs-panel">
      <div className="kb-document-controls">
        <div className="kb-docs-search-wrapper">
          <AppIcon name="search" size={16} />
          <input
            aria-label="搜索文档"
            className="kb-docs-search"
            onChange={(event) => setSearchQuery(event.target.value)}
            placeholder="搜索文档名称或摘要"
            type="search"
            value={searchQuery}
          />
        </div>

        <label className="kb-document-select kb-document-select--sort">
          <select
            aria-label="文档排序"
            onChange={(event) => handleSortChange(event.target.value)}
            value={`${sortField}:${sortOrder}`}
          >
            <option value="uploadedAt:desc">最近上传</option>
            <option value="uploadedAt:asc">最早上传</option>
            <option value="name:asc">名称升序</option>
            <option value="name:desc">名称降序</option>
            <option value="size:desc">文件较大</option>
            <option value="size:asc">文件较小</option>
          </select>
        </label>

        {filteredAndSortedDocuments.length > 0 && (
          <label className="kb-bulk-checkbox">
            <input checked={allSelected} onChange={handleToggleSelectAll} type="checkbox" />
            <span>{pageCount > 1 ? '全选本页' : '全选'}</span>
          </label>
        )}
      </div>

      {selectedIds.size > 0 && (
        <div className="kb-bulk-selection-bar">
          <span>已选择 <strong>{selectedIds.size}</strong> 份文档</span>
          {!showBulkConfirm ? (
            <button onClick={() => setShowBulkConfirm(true)} type="button">
              <AppIcon name="trash" size={15} />
              删除
            </button>
          ) : (
            <div className="kb-bulk-confirm">
              <span>确认删除所选文档？</span>
              <button className="kb-bulk-yes" onClick={handleBulkDelete} type="button">确认</button>
              <button className="kb-bulk-no" onClick={() => setShowBulkConfirm(false)} type="button">取消</button>
            </div>
          )}
        </div>
      )}

      <div className="kb-docs">
        {filteredAndSortedDocuments.length > 0 && (
          <div aria-hidden="true" className="kb-doc-head">
            <span />
            <span />
            <span>名称</span>
            <span>索引</span>
            <span>片段</span>
            <span>大小</span>
            <span>更新</span>
            <span />
          </div>
        )}
        {filteredAndSortedDocuments.length === 0 ? (
          <div className="kb-docs-empty">
            <AppIcon name={searchQuery ? 'search' : 'file'} size={22} />
            <strong>{searchQuery ? '没有匹配的文档' : '还没有文档'}</strong>
            <span>{searchQuery ? '尝试调整搜索关键词' : '使用右上角上传入口添加资料'}</span>
          </div>
        ) : pageDocuments.map((document) => {
          const badge = documentStatusLabel(document.status)
          const health = healthByDocumentId.get(document.id)
          const needsReindex = documentNeedsAttention(document, health)
          const issue = document.indexError ? `索引失败：${document.indexError}` : health?.recommendation ?? ''
          const canReindex = needsReindex && document.status !== 'processing'
          const statusText = document.status === 'processing' || document.status === 'failed'
            ? badge.text
            : needsReindex
              ? '需重建'
              : badge.text
          const isSelected = selectedIds.has(document.id)
          const menuOpen = actionMenuId === document.id
          const confirmingDelete = deleteConfirmId === document.id

          return (
            <article
              className={`kb-doc-item${selectedDocumentId === document.id ? ' kb-doc-item--active' : ''}${needsReindex ? ' kb-doc-item--attention' : ''}${isSelected ? ' kb-doc-item--selected' : ''}`}
              key={document.id}
            >
              <label className="kb-doc-checkbox-wrapper" title={`选择 ${document.name}`}>
                <input
                  checked={isSelected}
                  className="kb-doc-checkbox"
                  onChange={() => handleToggleSelect(document.id)}
                  type="checkbox"
                />
              </label>

              <span className="kb-doc-file-icon" data-kind={documentIconKind(document.name)}>
                <AppIcon name={documentIconName(document.name)} size={17} />
              </span>

              <button
                aria-busy={documentDetailLoadingId === document.id}
                aria-disabled={documentDetailLoadingId === document.id}
                className="kb-doc-main"
                onClick={() => onOpenDocumentDetail(document.id)}
                title={document.name}
                type="button"
              >
                <span className="kb-doc-name">{document.name}</span>
                {issue && <span className="kb-doc-issue">{issue}</span>}
              </button>

              <span className="kb-doc-status" title={issue || badge.text}>
                <span
                  aria-hidden="true"
                  className="kb-health-dot"
                  style={{ background: canReindex ? 'var(--color-warning)' : badge.color }}
                />
                {statusText}
              </span>

              <span className="kb-doc-num">{document.chunkCount ?? 0}</span>
              <span className="kb-doc-num">{document.sizeLabel}</span>
              <span className="kb-doc-num kb-doc-num--date" title={new Date(document.uploadedAt).toLocaleString('zh-CN')}>
                {rowDateLabel(document.uploadedAt)}
              </span>

              <div className="kb-doc-actions" data-document-actions={document.id}>
                {canReindex && (
                  <button
                    aria-label={`重新解析并重建 ${document.name}`}
                    className="kb-doc-attention-action"
                    disabled={reindexingDocumentId === document.id}
                    onClick={() => onReindexDocument(document.id)}
                    title="重新解析并重建索引"
                    type="button"
                  >
                    <AppIcon className={reindexingDocumentId === document.id ? 'spin' : undefined} name="refresh" size={16} />
                  </button>
                )}
                <button
                  aria-expanded={menuOpen}
                  aria-haspopup="menu"
                  aria-label={`打开 ${document.name} 的操作菜单`}
                  className="kb-doc-more"
                  onClick={() => setActionMenuId((current) => current === document.id ? null : document.id)}
                  title="更多操作"
                  type="button"
                >
                  <AppIcon name="more" size={17} />
                </button>
                {menuOpen && (
                  <div
                    aria-label={confirmingDelete ? '确认删除文档' : undefined}
                    className="kb-doc-menu"
                    role={confirmingDelete ? 'alertdialog' : 'menu'}
                  >
                    {confirmingDelete ? (
                      <div className="kb-doc-menu-confirm">
                        <strong>删除这份文档？</strong>
                        <span>该操作会移除文档及其索引。</span>
                        <div>
                          <button
                            className="kb-doc-menu-confirm-delete"
                            onClick={() => {
                              setActionMenuId(null)
                              setDeleteConfirmId(null)
                              onRemoveDocument(document.id)
                            }}
                            type="button"
                          >
                            确认删除
                          </button>
                          <button onClick={() => setDeleteConfirmId(null)} type="button">取消</button>
                        </div>
                      </div>
                    ) : (
                      <>
                        <button
                          disabled={documentDetailLoadingId === document.id}
                          onClick={(event) => {
                            closeActionMenu(event)
                            onOpenDocumentDetail(document.id)
                          }}
                          role="menuitem"
                          type="button"
                        >
                          <AppIcon name="eye" size={16} />
                          <span>{documentDetailLoadingId === document.id ? '加载中' : '查看详情'}</span>
                        </button>
                        <button
                          onClick={(event) => {
                            closeActionMenu(event)
                            onAskDocument(document.id)
                          }}
                          role="menuitem"
                          type="button"
                        >
                          <AppIcon name="message" size={16} />
                          <span>用此文档问答</span>
                        </button>
                        <button
                          disabled={reindexingDocumentId === document.id}
                          onClick={() => {
                            setActionMenuId(null)
                            onReindexDocument(document.id)
                          }}
                          role="menuitem"
                          type="button"
                        >
                          <AppIcon className={reindexingDocumentId === document.id ? 'spin' : undefined} name="refresh" size={16} />
                          <span>{reindexingDocumentId === document.id ? '重建中' : '重新建立索引'}</span>
                        </button>
                        <button
                          className="kb-doc-menu-danger"
                          onClick={() => setDeleteConfirmId(document.id)}
                          role="menuitem"
                          type="button"
                        >
                          <AppIcon name="trash" size={16} />
                          <span>删除文档</span>
                        </button>
                      </>
                    )}
                  </div>
                )}
              </div>
            </article>
          )
        })}
      </div>

      {filteredAndSortedDocuments.length > DOCUMENTS_PER_PAGE && (
        <div className="kb-document-pagination" aria-label="文档分页">
          <span>共 {filteredAndSortedDocuments.length} 份文档</span>
          <div>
            <button
              aria-label="上一页"
              disabled={visiblePage === 1}
              onClick={() => setCurrentPage((page) => Math.max(1, page - 1))}
              title="上一页"
              type="button"
            >
              <AppIcon name="chevronLeft" size={15} />
            </button>
            <strong>第 {visiblePage} / {pageCount} 页</strong>
            <button
              aria-label="下一页"
              disabled={visiblePage === pageCount}
              onClick={() => setCurrentPage((page) => Math.min(pageCount, page + 1))}
              title="下一页"
              type="button"
            >
              <AppIcon name="chevronRight" size={15} />
            </button>
          </div>
        </div>
      )}
    </section>
  )
}

export default DocumentList
