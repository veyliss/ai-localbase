import React, { useEffect, useRef, useState } from 'react'
import KnowledgeIcon from './KnowledgeIcon'

interface UploadMenuButtonProps {
  onUploadFiles: (event: React.ChangeEvent<HTMLInputElement>) => void
  onUploadDirectory: (event: React.ChangeEvent<HTMLInputElement>) => void
  registerDirectoryInput: (element: HTMLInputElement | null) => void
}

const UploadMenuButton: React.FC<UploadMenuButtonProps> = ({
  onUploadFiles,
  onUploadDirectory,
  registerDirectoryInput,
}) => {
  const [open, setOpen] = useState(false)
  const rootRef = useRef<HTMLDivElement | null>(null)
  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const directoryInputRef = useRef<HTMLInputElement | null>(null)
  const setDirectoryInputRef = (element: HTMLInputElement | null) => {
    directoryInputRef.current = element
    registerDirectoryInput(element)
  }

  useEffect(() => {
    if (!open) return

    const handlePointerDown = (event: PointerEvent) => {
      if (!rootRef.current?.contains(event.target as Node)) setOpen(false)
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') setOpen(false)
    }

    document.addEventListener('pointerdown', handlePointerDown)
    document.addEventListener('keydown', handleKeyDown)
    return () => {
      document.removeEventListener('pointerdown', handlePointerDown)
      document.removeEventListener('keydown', handleKeyDown)
    }
  }, [open])

  return (
    <div className="kb-upload" ref={rootRef}>
      <button
        aria-expanded={open}
        aria-haspopup="menu"
        className="kb-upload-trigger"
        onClick={() => setOpen((current) => !current)}
        type="button"
      >
        <KnowledgeIcon name="upload" />
        <span>上传</span>
        <KnowledgeIcon name="chevronDown" />
      </button>
      {open && (
        <div className="kb-upload-menu" role="menu">
          <button
            className="kb-upload-menu-item"
            onClick={() => {
              setOpen(false)
              fileInputRef.current?.click()
            }}
            role="menuitem"
            type="button"
          >
            <KnowledgeIcon name="file" />
            <span>
              <strong>上传文件</strong>
              <small>选择 PDF、文本或表格文件</small>
            </span>
          </button>
          <button
            className="kb-upload-menu-item"
            onClick={() => {
              setOpen(false)
              directoryInputRef.current?.click()
            }}
            role="menuitem"
            type="button"
          >
            <KnowledgeIcon name="folderPlus" />
            <span>
              <strong>上传目录</strong>
              <small>批量扫描并导入目录内容</small>
            </span>
          </button>
        </div>
      )}
      <input
        accept=".txt,.md,.pdf,.csv,.xlsx"
        className="hidden-input"
        multiple
        onChange={onUploadFiles}
        ref={fileInputRef}
        type="file"
      />
      <input
        className="hidden-input"
        multiple
        onChange={onUploadDirectory}
        ref={setDirectoryInputRef}
        type="file"
      />
    </div>
  )
}

export default UploadMenuButton
