import { useRef, useState } from 'react'
import type { Conversation, KnowledgeBase } from '../../App'
import { inferKnowledgeScope } from '../../app/appHelpers'
import { useModalFocusTrap } from '../../hooks/useModalFocusTrap'
import { getDocumentScopeMatches } from '../knowledge/documentScopeOptions'

export interface ChatScopeTarget {
  knowledgeBaseId: string
  documentId: string
}

type ScopeMode = 'none' | 'knowledge' | 'document'

interface ChatScopeDialogProps {
  knowledgeBases: KnowledgeBase[]
  conversation: Conversation
  resolvedKnowledgeBaseId?: string
  documentTarget?: ChatScopeTarget
  onApply: (scope: ChatScopeTarget) => void
  onClose: () => void
}

export default function ChatScopeDialog({
  knowledgeBases,
  conversation,
  resolvedKnowledgeBaseId,
  documentTarget,
  onApply,
  onClose,
}: ChatScopeDialogProps) {
  const initialScope = documentTarget ?? conversation
  const [mode, setMode] = useState<ScopeMode | null>(
    !documentTarget && conversation.knowledgeScope === 'all'
      ? null
      : initialScope.documentId ? 'document' : initialScope.knowledgeBaseId ? 'knowledge' : 'none',
  )
  const [knowledgeBaseId, setKnowledgeBaseId] = useState(
    initialScope.knowledgeBaseId || resolvedKnowledgeBaseId || '',
  )
  const [documentId, setDocumentId] = useState(initialScope.documentId)
  const [documentQuery, setDocumentQuery] = useState('')
  const backdropRef = useRef<HTMLDivElement>(null)
  const cancelRef = useRef<HTMLButtonElement>(null)
  useModalFocusTrap(backdropRef, { initialFocusRef: cancelRef, onClose })

  const knowledgeBase = knowledgeBases.find((item) => item.id === knowledgeBaseId)
  const documents = knowledgeBase?.documents ?? []
  const selectedDocument = documents.find((item) => item.id === documentId)
  const matches = getDocumentScopeMatches(documents, documentQuery, documentId)
  const documentOptions = selectedDocument && !matches.visible.some((item) => item.id === documentId)
    ? [selectedDocument, ...matches.visible]
    : matches.visible
  const scope = {
    knowledgeBaseId: mode === 'none' ? '' : knowledgeBaseId,
    documentId: mode === 'document' ? documentId : '',
  }
  const canApply = mode === 'none' || (
    mode !== null && Boolean(knowledgeBase && (mode === 'knowledge' || selectedDocument))
  )
  const sameScope = scope.knowledgeBaseId === conversation.knowledgeBaseId &&
    scope.documentId === conversation.documentId &&
    inferKnowledgeScope(scope.knowledgeBaseId, scope.documentId) === conversation.knowledgeScope
  const createsConversation = !sameScope && (!conversation.localOnly || conversation.messages.length > 0)

  return (
    <div className="confirm-backdrop" onClick={onClose} ref={backdropRef}>
      <div
        aria-labelledby="chat-scope-title"
        aria-modal="true"
        className="confirm-dialog chat-scope-dialog"
        onClick={(event) => event.stopPropagation()}
        role="dialog"
      >
        <h2 className="confirm-header" id="chat-scope-title">
          {documentTarget ? '用此文档问答' : '选择检索范围'}
        </h2>
        <div className="confirm-body chat-scope-fields">
          {documentTarget ? (
            <p>{selectedDocument ? `${knowledgeBase?.name} / ${selectedDocument.name}` : '该文档已不可用。'}</p>
          ) : (
            <>
              {conversation.knowledgeScope === 'all' && <p>当前范围为全部知识库。</p>}
              <fieldset className="chat-scope-modes">
                <legend className="sr-only">检索范围类型</legend>
                {([
                  ['none', '普通聊天'],
                  ['knowledge', '整个知识库'],
                  ['document', '单个文档'],
                ] as const).map(([value, label]) => (
                  <label key={value}>
                    <input
                      checked={mode === value}
                      name="chat-scope-mode"
                      onChange={() => setMode(value)}
                      type="radio"
                      value={value}
                    />
                    {label}
                  </label>
                ))}
              </fieldset>
              {(mode === 'knowledge' || mode === 'document') && (
                <label className="chat-scope-field">
                  知识库
                  <select
                    onChange={(event) => {
                      setKnowledgeBaseId(event.target.value)
                      setDocumentId('')
                      setDocumentQuery('')
                    }}
                    value={knowledgeBase?.id ?? ''}
                  >
                    <option value="">{knowledgeBases.length ? '请选择知识库' : '暂无知识库'}</option>
                    {knowledgeBases.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}
                  </select>
                </label>
              )}
              {mode === 'document' && knowledgeBase && (
                <>
                  {documents.length > 10 && (
                    <label className="chat-scope-field">
                      搜索文档
                      <input
                        onChange={(event) => setDocumentQuery(event.target.value)}
                        type="search"
                        value={documentQuery}
                      />
                    </label>
                  )}
                  <label className="chat-scope-field">
                    文档
                    <select onChange={(event) => setDocumentId(event.target.value)} value={selectedDocument?.id ?? ''}>
                      <option value="">{matches.total ? '请选择文档' : '没有匹配的文档'}</option>
                      {documentOptions.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}
                    </select>
                  </label>
                  {matches.total > matches.visible.length && (
                    <p>还有更多文档，可通过搜索缩小范围。</p>
                  )}
                </>
              )}
            </>
          )}
          {createsConversation && canApply && <p>应用后会开启新会话，当前消息和草稿会保留在原会话。</p>}
        </div>
        <div className="confirm-footer">
          <button className="confirm-btn confirm-btn--cancel" onClick={onClose} ref={cancelRef} type="button">
            取消
          </button>
          <button
            className="confirm-btn chat-scope-apply"
            disabled={!canApply}
            onClick={() => onApply(scope)}
            type="button"
          >
            {createsConversation ? '在新会话中使用' : documentTarget ? '使用此文档' : '应用范围'}
          </button>
        </div>
      </div>
    </div>
  )
}
