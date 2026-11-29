import React, { useMemo, useRef, useState } from 'react'
import type { Conversation, WorkspaceView } from '../App'
import { useModalFocusTrap } from '../hooks/useModalFocusTrap'
import AppIcon from './common/AppIcon'
import ThemeToggle from './common/ThemeToggle'

interface SidebarProps {
  isOpen: boolean
  mobileDrawerOpen: boolean
  onCloseMobileDrawer: () => void
  onToggle: () => void
  activeWorkspace: WorkspaceView
  onChangeWorkspace: (workspace: WorkspaceView) => void
  conversations: Conversation[]
  activeConversationId: string | null
  onSelectConversation: (conversationId: string) => Promise<boolean>
  onCreateConversation: () => void
  onRenameConversation: (conversationId: string, title: string) => void
  onDeleteConversation: (conversationId: string) => void
}

const formatDateTime = (value: string) =>
  new Date(value).toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  })

const workspaceItems: Array<{
  id: WorkspaceView
  label: string
  icon: 'message' | 'book' | 'settings'
}> = [
  { id: 'chat', label: '聊天', icon: 'message' },
  { id: 'knowledge', label: '知识库', icon: 'book' },
  { id: 'settings', label: '设置', icon: 'settings' },
]

const Sidebar: React.FC<SidebarProps> = ({
  isOpen,
  mobileDrawerOpen,
  onCloseMobileDrawer,
  onToggle,
  activeWorkspace,
  onChangeWorkspace,
  conversations,
  activeConversationId,
  onSelectConversation,
  onCreateConversation,
  onRenameConversation,
  onDeleteConversation,
}) => {
  const [menuConversationId, setMenuConversationId] = useState<string | null>(null)
  const [editingConversationId, setEditingConversationId] = useState<string | null>(null)
  const [editingTitle, setEditingTitle] = useState('')
  const [isComposingTitle, setIsComposingTitle] = useState(false)
  const [conversationFilter, setConversationFilter] = useState('')
  const [emptyGroupOpen, setEmptyGroupOpen] = useState(false)
  const navigationRef = useRef<HTMLElement>(null)
  const closeButtonRef = useRef<HTMLButtonElement>(null)
  useModalFocusTrap(navigationRef, {
    enabled: mobileDrawerOpen,
    initialFocusRef: closeButtonRef,
    onClose: onCloseMobileDrawer,
  })

  const filteredConversations = useMemo(() => {
    const query = conversationFilter.trim().toLowerCase()
    if (!query) return conversations
    return conversations.filter((conversation) => conversation.title.toLowerCase().includes(query))
  }, [conversations, conversationFilter])

  const { visibleConversations, emptyConversations } = useMemo(() => {
    const visible: Conversation[] = []
    const empty: Conversation[] = []
    filteredConversations.forEach((conversation) => {
      if (conversation.messageCount === 0 && conversation.id !== activeConversationId) {
        empty.push(conversation)
      } else {
        visible.push(conversation)
      }
    })
    return { visibleConversations: visible, emptyConversations: empty }
  }, [activeConversationId, filteredConversations])

  const finishRename = (conversation: Conversation) => {
    if (isComposingTitle) return
    const nextTitle = editingTitle.trim()
    setEditingConversationId(null)
    if (nextTitle && nextTitle !== conversation.title.trim()) {
      onRenameConversation(conversation.id, nextTitle)
    }
  }

  const renderConversationRow = (conversation: Conversation) => {
    const isMenuOpen = menuConversationId === conversation.id
    const isEditing = editingConversationId === conversation.id
    const isActive = activeConversationId === conversation.id

    return (
      <div
        key={conversation.id}
        className={`conversation-item-row ${isMenuOpen ? 'menu-open' : ''}`}
      >
        {isEditing ? (
          <div className={`conversation-item conversation-item-editing ${isActive ? 'active' : ''}`}>
            <input
              className="conversation-title-input"
              type="text"
              value={editingTitle}
              autoFocus
              onFocus={(event) => event.currentTarget.select()}
              onClick={(event) => event.stopPropagation()}
              onChange={(event) => setEditingTitle(event.currentTarget.value)}
              onCompositionStart={() => setIsComposingTitle(true)}
              onCompositionEnd={(event) => {
                setIsComposingTitle(false)
                setEditingTitle(event.currentTarget.value)
              }}
              onKeyDown={(event) => {
                event.stopPropagation()
                if (isComposingTitle || event.nativeEvent.isComposing) return
                if (event.key === 'Enter') finishRename(conversation)
                if (event.key === 'Escape') {
                  const menuTrigger = event.currentTarget.closest('.conversation-item-row')
                    ?.querySelector<HTMLButtonElement>('.conversation-menu-trigger')
                  setEditingConversationId(null)
                  setEditingTitle(conversation.title)
                  window.requestAnimationFrame(() => menuTrigger?.focus())
                }
              }}
              onBlur={() => finishRename(conversation)}
            />
            <span className="conversation-meta">
              {conversation.messageCount} 条消息 · {formatDateTime(conversation.updatedAt)}
            </span>
          </div>
        ) : (
          <button
            type="button"
            className={`conversation-item ${isActive ? 'active' : ''}`}
            onClick={async () => {
              setMenuConversationId(null)
              setEditingConversationId(null)
              if (await onSelectConversation(conversation.id) && mobileDrawerOpen) {
                onCloseMobileDrawer()
              }
            }}
          >
            <span className="conversation-title">{conversation.title}</span>
            <span className="conversation-meta">
              {conversation.messageCount} 条消息 · {formatDateTime(conversation.updatedAt)}
            </span>
          </button>
        )}

        <div className="conversation-item-actions">
          <button
            type="button"
            className="conversation-menu-trigger"
            aria-label="打开会话菜单"
            title="会话操作"
            onClick={(event) => {
              event.stopPropagation()
              setEditingConversationId(null)
              setMenuConversationId((current) =>
                current === conversation.id ? null : conversation.id,
              )
            }}
          >
            <AppIcon name="more" size={17} />
          </button>

          {isMenuOpen && (
            <div className="conversation-menu" onClick={(event) => event.stopPropagation()}>
              <button
                type="button"
                className="conversation-menu-item"
                onMouseDown={(event) => event.preventDefault()}
                onClick={() => {
                  setMenuConversationId(null)
                  setEditingConversationId(conversation.id)
                  setEditingTitle(conversation.title)
                  setIsComposingTitle(false)
                }}
              >
                <AppIcon name="pencil" size={15} />
                重命名
              </button>
              <button
                type="button"
                className="conversation-menu-item danger"
                onMouseDown={(event) => event.preventDefault()}
                onClick={() => {
                  const confirmed = window.confirm(`确定删除会话“${conversation.title}”吗？`)
                  setMenuConversationId(null)
                  setEditingConversationId(null)
                  if (confirmed) onDeleteConversation(conversation.id)
                }}
              >
                <AppIcon name="trash" size={15} />
                删除
              </button>
            </div>
          )}
        </div>
      </div>
    )
  }

  return (
    <aside
      className={`app-navigation ${isOpen ? 'context-open' : 'context-closed'} workspace-${activeWorkspace}${mobileDrawerOpen ? ' mobile-conversations-open' : ''}`}
      aria-label="应用导航"
      ref={navigationRef}
    >
      <div className="app-rail" aria-hidden={mobileDrawerOpen || undefined}>
        <div className="app-brand-mark" title="AI LocalBase">
          <AppIcon name="database" size={20} />
          <span className="sr-only">AI LocalBase</span>
        </div>

        <nav className="app-rail-nav" aria-label="工作区">
          {workspaceItems.map((item) => (
            <button
              key={item.id}
              type="button"
              className={`app-rail-button ${activeWorkspace === item.id ? 'active' : ''}`}
              aria-current={activeWorkspace === item.id ? 'page' : undefined}
              aria-label={item.label}
              title={item.label}
              onClick={() => onChangeWorkspace(item.id)}
            >
              <AppIcon name={item.icon} size={20} />
              <span>{item.label}</span>
            </button>
          ))}
        </nav>

        <div className="app-rail-footer">
          <ThemeToggle />
          {activeWorkspace === 'chat' && (
            <button
              type="button"
              className="app-rail-button app-rail-toggle"
              onClick={onToggle}
              aria-label={isOpen ? '收起会话栏' : '展开会话栏'}
              title={isOpen ? '收起会话栏' : '展开会话栏'}
            >
              <AppIcon name={isOpen ? 'panelClose' : 'panelOpen'} size={20} />
              <span>{isOpen ? '收起' : '展开'}</span>
            </button>
          )}
        </div>
      </div>

      {mobileDrawerOpen && (
        <div aria-hidden="true" className="mobile-conversations-backdrop" onClick={onCloseMobileDrawer} />
      )}
      {activeWorkspace === 'chat' && (
        <section
          aria-hidden={!isOpen}
          aria-labelledby="conversation-sidebar-title"
          aria-modal={mobileDrawerOpen || undefined}
          className="conversation-sidebar"
          id="conversation-sidebar"
          role={mobileDrawerOpen ? 'dialog' : undefined}
        >
          <header className="conversation-sidebar-header">
            <div>
              <span className="conversation-sidebar-kicker">AI LocalBase</span>
              <h1 id="conversation-sidebar-title">会话</h1>
            </div>
            <div className="conversation-header-actions">
              <button
                type="button"
                className="conversation-create-button"
                onClick={() => {
                  onCreateConversation()
                  if (mobileDrawerOpen) onCloseMobileDrawer()
                }}
                aria-label="新建会话"
                title="新建会话"
              >
                <AppIcon name="plus" size={18} />
                {mobileDrawerOpen && <span>新建会话</span>}
              </button>
              {mobileDrawerOpen && (
                <button
                  aria-label="关闭会话"
                  className="conversation-drawer-close"
                  onClick={onCloseMobileDrawer}
                  ref={closeButtonRef}
                  type="button"
                >
                  <AppIcon name="x" size={20} />
                </button>
              )}
            </div>
          </header>

          <label className="conversation-search">
            <AppIcon name="search" size={16} />
            <span className="sr-only">搜索会话</span>
            <input
              type="search"
              placeholder="搜索会话"
              value={conversationFilter}
              onChange={(event) => setConversationFilter(event.target.value)}
            />
          </label>

          <div className="conversation-list" aria-label="会话列表">
            {filteredConversations.length === 0 && (
              <p className="conversation-empty">没有匹配的会话</p>
            )}

            {visibleConversations.map(renderConversationRow)}

            {emptyConversations.length > 0 && (
              <div className="conversation-empty-group">
                <div className="conversation-item-row">
                  <button
                    type="button"
                    className="conversation-item conversation-group-toggle"
                    aria-expanded={emptyGroupOpen}
                    onClick={() => setEmptyGroupOpen((current) => !current)}
                  >
                    <span className="conversation-title">空会话</span>
                    <span className="conversation-meta">
                      {emptyConversations.length} 个 · {emptyGroupOpen ? '收起' : '展开查看'}
                    </span>
                  </button>
                </div>
                {emptyGroupOpen && emptyConversations.map(renderConversationRow)}
              </div>
            )}
          </div>
        </section>
      )}
    </aside>
  )
}

export default Sidebar
