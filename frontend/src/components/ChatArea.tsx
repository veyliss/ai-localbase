import React, { useEffect, useMemo, useRef, useState } from 'react'
import type {
  AppConfig,
  ChatMode,
  ChatModeSettings,
  Conversation,
  DocumentItem,
  ChatSourceMetadata,
  KnowledgeBase,
} from '../App'
import MessageCard from './chat/MessageCard'
import ConversationExportDialog from './chat/ConversationExportDialog'
import ConfirmDialog from './common/ConfirmDialog'
import AppIcon, { type AppIconName } from './common/AppIcon'

interface ChatAreaProps {
  sidebarOpen: boolean
  mobileSidebarOpen: boolean
  onOpenMobileSidebar: () => void
  onOpenScope?: () => void
  scopeUnavailable: boolean
  activeConversation: Conversation
  selectedKnowledgeBase: KnowledgeBase | null
  selectedDocument: DocumentItem | null
  config: AppConfig
  chatMode: ChatMode
  chatModeSettings: ChatModeSettings
  isLoading: boolean
  isGlobalGenerating: boolean
  generatingConversationTitle: string
  enforceSingleFlight: boolean
  onChatModeChange: (mode: ChatMode) => void
  inputValue: string
  onInputChange: (value: string) => void
  onSendMessage: (content: string, fromComposer: boolean) => Promise<void>
  onClearConversation: () => void
  onEditMessage?: (messageId: string, newContent: string) => Promise<void>
  onDeleteMessage?: (messageId: string) => Promise<void>
  onRegenerateMessage?: (messageId: string) => Promise<void>
  onExportConversation?: (conversationId: string, format: 'markdown') => Promise<string>
  onOpenCitationSource?: (source: ChatSourceMetadata) => void
}

const suggestedPrompts = [
  '请总结当前知识库的核心观点',
  '请列出这个知识库中最关键的结论',
  '如果基于当前资料开始实现，下一步建议是什么？',
]

type ChatIconName = 'bolt' | 'brain' | 'clock' | 'database' | 'file' | 'message' | 'send' | 'user'

const ChatIcon: React.FC<{ name: ChatIconName }> = ({ name }) => {
  const iconMap: Record<ChatIconName, AppIconName> = {
    bolt: 'zap',
    brain: 'brain',
    clock: 'clock',
    database: 'database',
    file: 'file',
    message: 'message',
    send: 'send',
    user: 'user',
  }
  return <AppIcon name={iconMap[name]} />
}

const ChatArea: React.FC<ChatAreaProps> = ({
  sidebarOpen,
  mobileSidebarOpen,
  onOpenMobileSidebar,
  onOpenScope,
  scopeUnavailable,
  activeConversation,
  selectedKnowledgeBase,
  selectedDocument,
  config,
  chatMode,
  chatModeSettings,
  isLoading,
  isGlobalGenerating,
  generatingConversationTitle,
  enforceSingleFlight,
  onChatModeChange,
  inputValue,
  onInputChange,
  onSendMessage,
  onClearConversation,
  onEditMessage,
  onDeleteMessage,
  onRegenerateMessage,
  onExportConversation,
  onOpenCitationSource,
}) => {
  const [copiedMessageId, setCopiedMessageId] = useState<string | null>(null)
  const [showModeMenu, setShowModeMenu] = useState(false)
  const [showClearConfirm, setShowClearConfirm] = useState(false)
  const [showExportDialog, setShowExportDialog] = useState(false)
  const [editingTitle, setEditingTitle] = useState(false)
  const [titleDraft, setTitleDraft] = useState(activeConversation.title)
  const messagesEndRef = useRef<HTMLDivElement | null>(null)
  const textareaRef = useRef<HTMLTextAreaElement | null>(null)

  const canSend = inputValue.trim().length > 0 && !scopeUnavailable && !(enforceSingleFlight && isGlobalGenerating)

  const hasMessages = activeConversation.messages.length > 0

  // Auto-resize textarea
  useEffect(() => {
    const textarea = textareaRef.current
    if (!textarea) return
    textarea.style.height = 'auto'
    const lineHeight = 22
    const maxHeight = lineHeight * 6
    textarea.style.height = `${Math.min(textarea.scrollHeight, maxHeight)}px`
  }, [inputValue])

  useEffect(() => {
    messagesEndRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [activeConversation.messages, isLoading])

  const conversationStats = useMemo(() => {
    const userCount = activeConversation.messages.filter(
      (message) => message.role === 'user',
    ).length

    return {
      userCount,
      totalCount: activeConversation.messages.length,
    }
  }, [activeConversation.messages])

  const hasUserMessages = conversationStats.userCount > 0
  const canUseMessageActions = !isGlobalGenerating
  const canExportConversation = Boolean(onExportConversation) && hasUserMessages && !isGlobalGenerating

  const legacyScope = activeConversation.scopeVersion < 1
  const searchesAll = activeConversation.knowledgeScope === 'all'
  const sourceScopeText = selectedDocument
    ? `文档问答：${selectedDocument.name}`
    : selectedKnowledgeBase ? `知识库问答：${selectedKnowledgeBase.name}` : '普通聊天'
  const scopeText = scopeUnavailable
    ? '资料已不可用，请重新选择'
    : legacyScope
      ? '历史会话 · 检索范围未记录'
      : searchesAll ? '全部知识库' : sourceScopeText
  const retrievalScopeTitle = legacyScope
    ? '历史会话仅供查看：生成时的检索范围未记录，当前选择不适用于这些消息'
    : `当前检索范围：${scopeText}`

  const activeModeModel =
    chatMode === 'think'
      ? chatModeSettings.thinkModel || config.chat.model
      : chatModeSettings.fastModel || config.chat.model

  const handleSubmit = async () => {
    const content = inputValue.trim()
    if (!content || isLoading || scopeUnavailable) {
      return
    }

    await onSendMessage(content, true)
  }

  const handleKeyDown = async (event: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (event.key === 'Enter' && !event.shiftKey) {
      event.preventDefault()
      await handleSubmit()
    }
  }

  const handleModeMenuKeyDown = (event: React.KeyboardEvent<HTMLDivElement>) => {
    const menuItems = Array.from(
      event.currentTarget.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]'),
    )

    if (event.key === 'Escape') {
      event.preventDefault()
      setShowModeMenu(false)
      return
    }

    if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key) || menuItems.length === 0) {
      return
    }

    event.preventDefault()
    const activeIndex = Math.max(0, menuItems.indexOf(document.activeElement as HTMLButtonElement))
    const nextIndex =
      event.key === 'Home'
        ? 0
        : event.key === 'End'
          ? menuItems.length - 1
          : event.key === 'ArrowUp'
            ? (activeIndex - 1 + menuItems.length) % menuItems.length
            : (activeIndex + 1) % menuItems.length

    menuItems[nextIndex]?.focus()
  }

  const handleCopyMessage = async (messageId: string, content: string) => {
    try {
      await navigator.clipboard.writeText(content)
      setCopiedMessageId(messageId)
      window.setTimeout(() => {
        setCopiedMessageId((prev) => (prev === messageId ? null : prev))
      }, 1500)
    } catch {
      // 忽略复制异常，避免影响主流程
    }
  }

  const handleConfirmClearConversation = () => {
    setShowClearConfirm(false)
    onClearConversation()
  }

  return (
    <main className={`chat-area ${sidebarOpen ? 'sidebar-open' : 'sidebar-closed'}`}>
      <div className="chat-topbar">
        <div className="chat-topbar-main">
          <div className="chat-topbar-left">
            <button
              aria-controls="conversation-sidebar"
              aria-expanded={mobileSidebarOpen}
              aria-haspopup="dialog"
              className="chat-mobile-sessions"
              onClick={onOpenMobileSidebar}
              type="button"
            >
              <AppIcon name="panelOpen" size={17} />
              会话
            </button>
            {editingTitle ? (
              <input
                className="chat-topbar-title-input"
                value={titleDraft}
                onChange={(e) => setTitleDraft(e.target.value)}
                onBlur={() => setEditingTitle(false)}
                onKeyDown={(e) => { if (e.key === 'Enter') setEditingTitle(false) }}
                autoFocus
              />
            ) : (
              <span
                className="chat-topbar-title"
                onDoubleClick={() => { setTitleDraft(activeConversation.title); setEditingTitle(true) }}
                title="双击编辑标题"
              >
                {activeConversation.title}
              </span>
            )}
          </div>

          <div className="chat-context-summary" title={retrievalScopeTitle}>
            <ChatIcon name="database" />
            <span>{scopeText}</span>
          </div>

          <div className="chat-topbar-right">
            {enforceSingleFlight && isGlobalGenerating && (
              <span className="chat-topbar-hint" aria-live="polite">
                生成中：{generatingConversationTitle}
              </span>
            )}
            <span
              className="chat-model-status"
              title={`${chatMode === 'think' ? '思考模式' : '快速模式'} · ${activeModeModel}`}
            >
              <ChatIcon name={chatMode === 'think' ? 'brain' : 'bolt'} />
              <span>{activeModeModel}</span>
            </span>
            <div className="chat-topbar-actions" aria-label="对话操作">
              <button
                type="button"
                className="chat-topbar-action-btn chat-topbar-export-btn"
                onClick={() => setShowExportDialog(true)}
                disabled={!canExportConversation}
                title={canExportConversation ? '导出对话' : '暂无可导出的对话'}
                aria-label="导出对话"
              >
                <AppIcon name="download" size={17} />
              </button>
              <button
                type="button"
                className="chat-topbar-action-btn chat-topbar-clear-btn"
                onClick={() => setShowClearConfirm(true)}
                disabled={isLoading}
                title="清空对话"
                aria-label="清空对话"
              >
                <AppIcon name="trash" size={17} />
              </button>
            </div>
          </div>
        </div>
      </div>

      <div className="messages-container">
        {!hasMessages ? (
          <div className="welcome-message">
            <span className="welcome-mark"><AppIcon name="sparkles" size={22} /></span>
            <h2>开始本地对话</h2>
            <p>{selectedKnowledgeBase || searchesAll
              ? '回答与引用会保留在当前会话中。'
              : '直接输入问题，或选择知识库后针对资料提问。'}</p>
            {(selectedKnowledgeBase || searchesAll) && <div className="prompt-list">
              {suggestedPrompts.map((prompt) => (
                <button
                  key={prompt}
                  type="button"
                  className="prompt-chip"
                  disabled={scopeUnavailable || (enforceSingleFlight && isGlobalGenerating)}
                  onClick={() => { void onSendMessage(prompt, false) }}
                >
                  {prompt}
                </button>
              ))}
            </div>}
          </div>
        ) : (
          activeConversation.messages.map((message, index) => {
            const isStreamingPlaceholder =
              isLoading &&
              message.role === 'assistant' &&
              message.id === activeConversation.messages.at(-1)?.id &&
              !message.content.trim()
            const previousMessage = activeConversation.messages[index - 1]
            const canDeleteMessage =
              canUseMessageActions && activeConversation.messages.length > 1
            const canRegenerateMessage =
              canUseMessageActions &&
              !scopeUnavailable &&
              message.role === 'assistant' &&
              previousMessage?.role === 'user'

            return (
              <MessageCard
                key={message.id}
                message={message}
                isLoading={isLoading}
                isStreamingPlaceholder={isStreamingPlaceholder}
                onCopyMessage={handleCopyMessage}
                onEditMessage={canUseMessageActions ? onEditMessage : undefined}
                onDeleteMessage={canDeleteMessage ? onDeleteMessage : undefined}
                onRegenerateMessage={
                  canRegenerateMessage ? onRegenerateMessage : undefined
                }
                onOpenCitationSource={onOpenCitationSource}
                copiedMessageId={copiedMessageId}
              />
            )
          })
        )}

        {isLoading && activeConversation.messages.at(-1)?.role !== 'assistant' && (
          <div className="message assistant loading">
            <div className="message-content">AI 正在生成回答...</div>
          </div>
        )}

        <div ref={messagesEndRef} />
      </div>

      <div className="input-area">
        <div className="input-context-row">
          <button
            aria-haspopup="dialog"
            aria-label={`选择检索范围，当前：${scopeText}`}
            className={`chat-scope-trigger${scopeUnavailable ? ' chat-scope-trigger--unavailable' : ''}`}
            disabled={!onOpenScope}
            onClick={onOpenScope}
            title={onOpenScope ? scopeText : '正在加载检索范围'}
            type="button"
          >
            <span className="input-context-icon"><ChatIcon name="database" /></span>
            <span className="input-context-text">{scopeText}</span>
            <AppIcon name="chevronDown" size={14} />
          </button>
        </div>
        <div className="input-container">
          <div className="input-mode-compact">
            <button
              type="button"
              className="input-mode-toggle"
              onClick={() => setShowModeMenu((prev) => !prev)}
              title={`${chatMode === 'think' ? '思考模式' : '快速模式'} · ${activeModeModel}`}
              aria-label={`切换输入模式，当前为${chatMode === 'think' ? '思考模式' : '快速模式'}，模型 ${activeModeModel}`}
              aria-controls="input-mode-menu"
              aria-expanded={showModeMenu}
              aria-haspopup="menu"
            >
              <ChatIcon name={chatMode === 'think' ? 'brain' : 'bolt'} />
            </button>
            {showModeMenu && (
              <div
                className="input-mode-dropdown"
                id="input-mode-menu"
                role="menu"
                aria-label="输入模式选项"
                onKeyDown={handleModeMenuKeyDown}
              >
                <button
                  type="button"
                  className={`input-mode-dropdown-item ${chatMode === 'fast' ? 'active' : ''}`}
                  onClick={() => { onChatModeChange('fast'); setShowModeMenu(false) }}
                  role="menuitemradio"
                  aria-checked={chatMode === 'fast'}
                  tabIndex={chatMode === 'fast' ? 0 : -1}
                >
                  <span className="input-mode-dropdown-icon">
                    <ChatIcon name="bolt" />
                  </span>
                  <span className="input-mode-dropdown-label">
                    <strong>快速模式</strong>
                    <small>速度优先，日常问答</small>
                  </span>
                </button>
                <button
                  type="button"
                  className={`input-mode-dropdown-item ${chatMode === 'think' ? 'active' : ''}`}
                  onClick={() => { onChatModeChange('think'); setShowModeMenu(false) }}
                  role="menuitemradio"
                  aria-checked={chatMode === 'think'}
                  tabIndex={chatMode === 'think' ? 0 : -1}
                >
                  <span className="input-mode-dropdown-icon">
                    <ChatIcon name="brain" />
                  </span>
                  <span className="input-mode-dropdown-label">
                    <strong>思考模式</strong>
                    <small>质量优先，复杂分析</small>
                  </span>
                </button>
                <div className="input-mode-dropdown-model" role="presentation">
                  模型：{activeModeModel}
                </div>
              </div>
            )}
          </div>
          <textarea
            ref={textareaRef}
            value={inputValue}
            onChange={(event) => onInputChange(event.target.value)}
            onKeyDown={handleKeyDown}
            placeholder={
              enforceSingleFlight && isGlobalGenerating
                ? `当前正在后台生成「${generatingConversationTitle}」，请等待完成后再发送`
                : '输入您的问题，Enter 发送，Shift + Enter 换行'
            }
            rows={1}
          />
          <button
            type="button"
            onClick={() => {
              void handleSubmit()
            }}
            disabled={!canSend}
            className={`send-btn ${canSend ? 'send-btn-active' : ''}`}
            aria-label="发送消息"
          >
            {isLoading ? <span className="send-loading-dot" /> : <AppIcon name="send" size={18} />}
          </button>
        </div>
      </div>

      <ConfirmDialog
        open={showClearConfirm}
        title="清空对话"
        message="确认清空当前对话的全部消息吗？此操作不可撤销。"
        confirmText="清空"
        cancelText="取消"
        onConfirm={handleConfirmClearConversation}
        onCancel={() => setShowClearConfirm(false)}
      />

      {onExportConversation && (
        <ConversationExportDialog
          conversation={activeConversation}
          isOpen={showExportDialog}
          onClose={() => setShowExportDialog(false)}
          onExport={onExportConversation}
        />
      )}
    </main>
  )
}

export default ChatArea
