import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { CitationNavigationTarget, DirectoryUploadTask, DocumentItem, KnowledgeBase } from '../../App'
import type {
  DocumentDetailResponse,
  EvalDatasetDetail,
  EvalGroundTruthCase,
  EvalDatasetSummary,
  EvalRunOptions,
  EvalRunSummary,
  GenerateEvalDatasetResponse,
  KnowledgeBaseHealthResponse,
  RetrievalDebugResponse,
  RetrievalSearchMode,
  RunEvalDatasetResponse,
  UpdateEvalDatasetItemResponse,
  DeleteEvalDatasetItemResponse,
} from '../../services/api'
import AppIcon from '../common/AppIcon'
import CreateKnowledgeBaseDialog from './CreateKnowledgeBaseDialog'
import DocumentDetailDialog from './DocumentDetailDialog'
import EvalDatasetDialog from './EvalDatasetDialog'
import KnowledgeIcon from './KnowledgeIcon'
import KnowledgeBaseRail from './KnowledgeBaseRail'
import KnowledgeBaseSwitcher from './KnowledgeBaseSwitcher'
import UploadMenuButton from './UploadMenuButton'
import WorkspaceStatusBand from './WorkspaceStatusBand'
import MainWorkspace from './MainWorkspace'
import ConfirmDialog from '../common/ConfirmDialog'
import UploadDropZone from '../common/UploadDropZone'
import { documentNeedsAttention } from './documentNeedsAttention'
import { useDocument } from './contexts/DocumentContext'
import { useEvalDataset } from './contexts/EvalDatasetContext'
import { useHealth } from './contexts/HealthContext'

interface KnowledgePanelProps {
  open: boolean
  knowledgeBases: KnowledgeBase[]
  collapsedKnowledgeBases: Record<string, boolean>
  onToggleCollapse: (knowledgeBaseId: string) => void
  selectedKnowledgeBaseId: string | null
  selectedDocumentId: string | null
  onSelectKnowledgeBase: (knowledgeBaseId: string) => void
  onSelectDocument: (knowledgeBaseId: string, documentId: string | null) => void
  onCreateKnowledgeBase: (name: string, description: string, tags?: string[]) => void
  onDeleteKnowledgeBase: (knowledgeBaseId: string) => void
  onUploadFiles: (knowledgeBaseId: string, files: FileList | null) => void
  onUploadDirectory: (knowledgeBaseId: string, files: FileList | null) => void
  onGenerateEvalDataset: (knowledgeBaseId: string) => Promise<GenerateEvalDatasetResponse>
  onListEvalDatasets: (knowledgeBaseId: string) => Promise<EvalDatasetSummary[]>
  onListEvalRuns: (knowledgeBaseId: string) => Promise<EvalRunSummary[]>
  onFetchEvalDataset: (datasetId: string) => Promise<EvalDatasetDetail>
  onDeleteEvalDataset: (datasetId: string) => Promise<void>
  onAddEvalDatasetCandidate: (
    knowledgeBaseId: string,
    documentId: string | null,
    item: EvalGroundTruthCase,
  ) => Promise<EvalDatasetSummary>
  onUpdateEvalDatasetItem: (
    datasetId: string,
    itemId: string,
    item: EvalGroundTruthCase,
  ) => Promise<UpdateEvalDatasetItemResponse>
  onDeleteEvalDatasetItem: (
    datasetId: string,
    itemId: string,
  ) => Promise<DeleteEvalDatasetItemResponse>
  onRunEvalDataset: (
    datasetId: string,
    options?: RetrievalSearchMode | EvalRunOptions,
  ) => Promise<RunEvalDatasetResponse>
  directoryUploadTask: DirectoryUploadTask
  onCancelDirectoryUpload: () => void
  onContinueDirectoryUpload: () => void
  onRemoveDocument: (knowledgeBaseId: string, documentId: string) => void
  onFetchKnowledgeBaseHealth: (knowledgeBaseId: string) => Promise<KnowledgeBaseHealthResponse>
  onFetchDocumentDetail: (
    knowledgeBaseId: string,
    documentId: string,
    focusChunkId?: string,
  ) => Promise<DocumentDetailResponse>
  onReindexDocument: (knowledgeBaseId: string, documentId: string) => Promise<DocumentItem>
  onDebugRetrieval: (
    knowledgeBaseId: string,
    query: string,
    documentId: string | null,
    searchMode?: RetrievalSearchMode,
  ) => Promise<RetrievalDebugResponse>
  citationNavigationTarget: CitationNavigationTarget | null
  onCitationNavigationHandled: () => void
  onClose: () => void
}

const KnowledgePanel: React.FC<KnowledgePanelProps> = ({
  open,
  knowledgeBases,
  selectedKnowledgeBaseId,
  selectedDocumentId,
  onSelectKnowledgeBase,
  onSelectDocument,
  onCreateKnowledgeBase,
  onDeleteKnowledgeBase,
  onUploadFiles,
  onUploadDirectory,
  directoryUploadTask,
  onCancelDirectoryUpload,
  onContinueDirectoryUpload,
  onRemoveDocument,
  citationNavigationTarget,
  onCitationNavigationHandled,
  onClose,
}) => {
  // Use Context
  const docContext = useDocument()
  const evalContext = useEvalDataset()
  const healthContext = useHealth()
  const {
    clearRetrievalDebug,
    fetchHealth,
  } = healthContext
  const {
    loadEvalDatasets,
    loadEvalRuns,
  } = evalContext

  // UI state (non-business logic)
  const [showCreateModal, setShowCreateModal] = useState(false)
  const [newName, setNewName] = useState('')
  const [newDescription, setNewDescription] = useState('')
  const [newTags, setNewTags] = useState('')
  const [attentionOnly, setAttentionOnly] = useState(false)
  const [showUploadTaskDetails, setShowUploadTaskDetails] = useState(false)
  const [showFailedItems, setShowFailedItems] = useState(false)
  const [showSkippedItems, setShowSkippedItems] = useState(false)

  // 确认对话框状态
  const [confirmDialog, setConfirmDialog] = useState<{
    open: boolean
    title: string
    message: string
    onConfirm: () => void
  }>({
    open: false,
    title: '',
    message: '',
    onConfirm: () => {},
  })
  const directoryInputRefs = useRef<Record<string, HTMLInputElement | null>>({})

  const selectedKnowledgeBase = useMemo(
    () => knowledgeBases.find((item) => item.id === selectedKnowledgeBaseId) ?? knowledgeBases[0] ?? null,
    [knowledgeBases, selectedKnowledgeBaseId],
  )
  const activeKnowledgeBaseId = selectedKnowledgeBase?.id ?? null

  const attentionCount = useMemo(() => {
    if (!selectedKnowledgeBase) return 0
    const healthByDocumentId = new Map(
      (healthContext.healthByKnowledgeBase[selectedKnowledgeBase.id]?.documents ?? [])
        .map((item) => [item.documentId, item]),
    )
    return selectedKnowledgeBase.documents.filter((document) => (
      documentNeedsAttention(document, healthByDocumentId.get(document.id))
    )).length
  }, [healthContext.healthByKnowledgeBase, selectedKnowledgeBase])
  const attentionActive = attentionOnly && attentionCount > 0

  useEffect(() => {
    if (open && !selectedKnowledgeBaseId && selectedKnowledgeBase) {
      onSelectKnowledgeBase(selectedKnowledgeBase.id)
    }
  }, [open, selectedKnowledgeBaseId, selectedKnowledgeBase, onSelectKnowledgeBase])

  useLayoutEffect(() => {
    clearRetrievalDebug()
  }, [selectedKnowledgeBaseId, selectedDocumentId, clearRetrievalDebug])

  useEffect(() => {
    setAttentionOnly(false)
  }, [activeKnowledgeBaseId])

  useEffect(() => {
    if (attentionCount === 0) setAttentionOnly(false)
  }, [attentionCount])

  useEffect(() => {
    if (!open || !activeKnowledgeBaseId) return
    void loadEvalDatasets(activeKnowledgeBaseId)
    void loadEvalRuns(activeKnowledgeBaseId)
  }, [open, activeKnowledgeBaseId, loadEvalDatasets, loadEvalRuns])

  const selectedKnowledgeBaseHealthKey = useMemo(() => {
    if (!activeKnowledgeBaseId || !selectedKnowledgeBase) return ''
    return selectedKnowledgeBase.documents
      .map((document) => [
        document.id,
        document.status,
        document.chunkCount ?? 0,
        document.indexedAt ?? '',
        document.indexRunId ?? '',
        document.indexVersion ?? 0,
        document.indexError ?? '',
      ].join(':'))
      .join('|')
  }, [activeKnowledgeBaseId, selectedKnowledgeBase])

  useEffect(() => {
    if (!open || !activeKnowledgeBaseId) {
      return
    }

    void fetchHealth(activeKnowledgeBaseId)
  }, [open, activeKnowledgeBaseId, selectedKnowledgeBaseHealthKey, fetchHealth])

  const handleFileChange = (knowledgeBaseId: string, event: React.ChangeEvent<HTMLInputElement>) => {
    onUploadFiles(knowledgeBaseId, event.target.files)
    event.target.value = ''
  }

  const handleDirectoryChange = (knowledgeBaseId: string, event: React.ChangeEvent<HTMLInputElement>) => {
    onUploadDirectory(knowledgeBaseId, event.target.files)
    event.target.value = ''
  }

  const handleGenerateEvalDataset = async (knowledgeBaseId: string) => {
    await evalContext.generateEvalDataset(knowledgeBaseId)
  }

  const handleOpenSavedEvalDataset = async (datasetId: string) => {
    await evalContext.openEvalDataset(datasetId)
  }

  const handleDeleteSavedEvalDataset = async (datasetId: string) => {
    const target = evalContext.evalDatasetSummaries.find((dataset) => dataset.id === datasetId)

    setConfirmDialog({
      open: true,
      title: '删除评估集',
      message: `确认删除「${target?.name || datasetId}」？`,
      onConfirm: async () => {
        setConfirmDialog({ ...confirmDialog, open: false })
        await evalContext.deleteEvalDataset(datasetId)
      }
    })
  }

  const handleUpdateEvalDatasetItem = async (
    datasetId: string,
    itemId: string,
    item: EvalGroundTruthCase,
  ) => {
    const response = await evalContext.updateDatasetItem(datasetId, itemId, item)
    if (activeKnowledgeBaseId) {
      void loadEvalDatasets(activeKnowledgeBaseId)
    }
    return response.item
  }

  const handleDeleteEvalDatasetItem = async (datasetId: string, itemId: string) => {
    await evalContext.deleteDatasetItem(datasetId, itemId)
    if (activeKnowledgeBaseId) {
      void loadEvalDatasets(activeKnowledgeBaseId)
    }
  }

  const handleRunEvalDataset = async (
    datasetId: string,
    options?: RetrievalSearchMode | EvalRunOptions,
  ) => {
    const report = await evalContext.runEvalDataset(datasetId, options)
    if (activeKnowledgeBaseId) {
      void loadEvalRuns(activeKnowledgeBaseId)
    }
    return report
  }

  const handleOpenDocumentDetail = useCallback(async (knowledgeBaseId: string, documentId: string, chunkId?: string) => {
    await docContext.openDocumentDetail(knowledgeBaseId, documentId, chunkId)
  }, [docContext])

  useEffect(() => {
    if (!open || !citationNavigationTarget) {
      return
    }
    const { knowledgeBaseId, documentId, chunkId } = citationNavigationTarget
    onSelectKnowledgeBase(knowledgeBaseId)
    onSelectDocument(knowledgeBaseId, documentId)
    void handleOpenDocumentDetail(knowledgeBaseId, documentId, chunkId)
    onCitationNavigationHandled()
  }, [
    open,
    citationNavigationTarget,
    handleOpenDocumentDetail,
    onCitationNavigationHandled,
    onSelectDocument,
    onSelectKnowledgeBase,
  ])

  const handleReindexDocument = async (knowledgeBaseId: string, documentId: string) => {
    await docContext.reindexDocument(knowledgeBaseId, documentId)
  }

  const handleRunRetrievalDebug = async (knowledgeBaseId: string) => {
    await healthContext.runRetrievalDebug(knowledgeBaseId, selectedDocumentId)
  }

  const handleDownloadRetrievalEvalCandidate = () => {
    if (!healthContext.retrievalDebugResult?.evalCandidate) return
    const blob = new Blob([JSON.stringify([healthContext.retrievalDebugResult.evalCandidate], null, 2)], {
      type: 'application/json;charset=utf-8',
    })
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    const timestamp = new Date().toISOString().slice(0, 19).replace(/[-:T]/g, '')
    const scope = healthContext.retrievalDebugResult.documentId || healthContext.retrievalDebugResult.knowledgeBaseId || 'all'
    link.href = url
    link.download = `retrieval_debug_eval_${scope}_${timestamp}.json`
    document.body.appendChild(link)
    link.click()
    link.remove()
    URL.revokeObjectURL(url)
  }

  const handleAddRetrievalEvalCandidate = async (knowledgeBaseId: string) => {
    const result = healthContext.retrievalDebugResult
    if (!result?.evalCandidate) return
    await evalContext.saveEvalCandidate(
      result.knowledgeBaseId || knowledgeBaseId,
      result.documentId ?? selectedDocumentId,
      result.evalCandidate,
    )
  }

  const registerDirectoryInput = (knowledgeBaseId: string, element: HTMLInputElement | null) => {
    directoryInputRefs.current[knowledgeBaseId] = element
    if (element) {
      element.setAttribute('webkitdirectory', '')
      element.setAttribute('directory', '')
    }
  }

  const handleOpenCreate = () => {
    setNewName('')
    setNewDescription('')
    setNewTags('')
    setShowCreateModal(true)
  }

  const handleConfirmCreate = () => {
    const trimmedName = newName.trim()
    if (!trimmedName) return
    const tags = newTags
      .split(/[,，]/)
      .map((tag) => tag.trim())
      .filter(Boolean)
    onCreateKnowledgeBase(trimmedName, newDescription.trim(), tags)
    setShowCreateModal(false)
    setNewName('')
    setNewDescription('')
    setNewTags('')
  }

  const selectedScopeLabel =
    selectedDocumentId
      ? selectedKnowledgeBase?.documents.find((document) => document.id === selectedDocumentId)?.name ?? '当前文档'
      : '全部文档'

  const uploadProgressPercent =
    directoryUploadTask.eligibleFiles > 0
      ? Math.round((directoryUploadTask.processedFiles / directoryUploadTask.eligibleFiles) * 100)
      : 0

  const isTaskVisible = directoryUploadTask.status !== 'idle'
  const canCancelUpload =
    directoryUploadTask.status === 'scanning' ||
    directoryUploadTask.status === 'uploading' ||
    directoryUploadTask.status === 'indexing' ||
    directoryUploadTask.status === 'polling-index' ||
    directoryUploadTask.status === 'canceling'
  const canContinueUpload =
    (
      directoryUploadTask.status === 'canceled' ||
      directoryUploadTask.status === 'partial-failed' ||
      directoryUploadTask.status === 'failed'
    ) &&
    directoryUploadTask.pendingFiles > 0
  const isTaskActive =
    directoryUploadTask.status === 'scanning' ||
    directoryUploadTask.status === 'uploading' ||
    directoryUploadTask.status === 'indexing' ||
    directoryUploadTask.status === 'polling-index' ||
    directoryUploadTask.status === 'canceling'

  useEffect(() => {
    if (isTaskActive) {
      setShowUploadTaskDetails(true)
    }
  }, [isTaskActive])

  useEffect(() => {
    setShowFailedItems(false)
    setShowSkippedItems(false)
  }, [directoryUploadTask.knowledgeBaseId, directoryUploadTask.status])

  if (!open) return null

  const activeHealth = activeKnowledgeBaseId ? healthContext.healthByKnowledgeBase[activeKnowledgeBaseId] : undefined

  return (
    <>
      {open && (
        <section className="knowledge-workspace-page app-workspace" aria-label="知识库工作区">
          <header className="kb-topbar">
            <KnowledgeBaseSwitcher
              healthByKnowledgeBase={healthContext.healthByKnowledgeBase}
              knowledgeBases={knowledgeBases}
              onCreate={handleOpenCreate}
              onDeleteKnowledgeBase={onDeleteKnowledgeBase}
              onSelectKnowledgeBase={onSelectKnowledgeBase}
              selectedKnowledgeBaseId={activeKnowledgeBaseId}
            />
            <div className="kb-topbar-spacer" />
          </header>

          {knowledgeBases.length === 0 ? (
            <div className="kb-empty">
              <p className="kb-empty-title">暂无知识库</p>
              <p className="kb-empty-sub">创建第一个知识库，开始管理本地文档</p>
              <button
                className="kb-create-btn"
                onClick={handleOpenCreate}
                type="button"
                aria-label="新建知识库"
                title="新建知识库"
              >
                <KnowledgeIcon name="plus" />
                <span>新建知识库</span>
              </button>
            </div>
          ) : (
            <div className="kb-workbench">
              <KnowledgeBaseRail
                healthByKnowledgeBase={healthContext.healthByKnowledgeBase}
                knowledgeBases={knowledgeBases}
                onCreate={handleOpenCreate}
                onDeleteKnowledgeBase={onDeleteKnowledgeBase}
                onSelectKnowledgeBase={onSelectKnowledgeBase}
                selectedKnowledgeBaseId={activeKnowledgeBaseId}
              />

              <main className="kb-workspace">
                <UploadDropZone onFilesSelected={(files) => onUploadFiles(activeKnowledgeBaseId!, files)}>
                {selectedKnowledgeBase && activeKnowledgeBaseId ? (
                  <>
                    <WorkspaceStatusBand
                      attentionActive={attentionActive}
                      attentionCount={attentionCount}
                      health={activeHealth}
                      knowledgeBase={selectedKnowledgeBase}
                      onSelectDocument={(documentId) => onSelectDocument(activeKnowledgeBaseId, documentId)}
                      onToggleAttention={() => setAttentionOnly((current) => !current)}
                      selectedDocumentId={selectedDocumentId}
                      trailing={(
                        <>
                          {activeKnowledgeBaseId && (
                            <UploadMenuButton
                              onUploadDirectory={(event) => handleDirectoryChange(activeKnowledgeBaseId, event)}
                              onUploadFiles={(event) => handleFileChange(activeKnowledgeBaseId, event)}
                              registerDirectoryInput={(element) => registerDirectoryInput(activeKnowledgeBaseId, element)}
                            />
                          )}
                          <button
                            className="workspace-page-back"
                            onClick={onClose}
                            type="button"
                            aria-label="返回聊天"
                            title="返回聊天"
                          >
                            <AppIcon name="chevronLeft" size={20} />
                          </button>
                        </>
                      )}
                    />

                    <MainWorkspace
                      knowledgeBase={selectedKnowledgeBase}
                      knowledgeBaseId={activeKnowledgeBaseId}
                      selectedDocumentId={selectedDocumentId}
                      directoryUploadTask={directoryUploadTask}
                      uploadProgressPercent={uploadProgressPercent}
                      showUploadTaskDetails={showUploadTaskDetails}
                      showFailedItems={showFailedItems}
                      showSkippedItems={showSkippedItems}
                      canCancelUpload={canCancelUpload}
                      canContinueUpload={canContinueUpload}
                      isTaskVisible={isTaskVisible}
                      activeHealth={activeHealth}
                      healthLoadingId={healthContext.healthLoadingId}
                      healthError={healthContext.healthError}
                      indexVerificationByDocument={healthContext.indexVerificationByDocument}
                      indexVerificationLoadingKey={healthContext.indexVerificationLoadingKey}
                      indexVerificationError={healthContext.indexVerificationError}
                      selectedScopeLabel={selectedScopeLabel}
                      retrievalQuery={healthContext.retrievalQuery}
                      retrievalSearchMode={healthContext.retrievalSearchMode}
                      retrievalDebugResult={healthContext.retrievalDebugResult}
                      retrievalDebugError={healthContext.retrievalDebugError}
                      retrievalDebugKnowledgeBaseId={healthContext.retrievalDebugKnowledgeBaseId}
                      generatingEvalDataset={evalContext.generatingKnowledgeBaseId === activeKnowledgeBaseId}
                      attentionOnly={attentionActive}
                      onToggleUploadTaskDetails={() => setShowUploadTaskDetails(prev => !prev)}
                      onToggleFailedItems={() => setShowFailedItems(prev => !prev)}
                      onToggleSkippedItems={() => setShowSkippedItems(prev => !prev)}
                      onCancelDirectoryUpload={onCancelDirectoryUpload}
                      onContinueDirectoryUpload={onContinueDirectoryUpload}
                      onReindexDocument={(documentId) => void handleReindexDocument(activeKnowledgeBaseId, documentId)}
                      onVerifyDocumentIndex={(documentId) => void healthContext.verifyDocumentIndex(activeKnowledgeBaseId, documentId)}
                      onSetRetrievalQuery={healthContext.setRetrievalQuery}
                      onSetRetrievalSearchMode={healthContext.setRetrievalSearchMode}
                      onRunRetrievalDebug={() => void handleRunRetrievalDebug(activeKnowledgeBaseId)}
                      onDownloadRetrievalEvalCandidate={handleDownloadRetrievalEvalCandidate}
                      onAddRetrievalEvalCandidate={() => void handleAddRetrievalEvalCandidate(activeKnowledgeBaseId)}
                      onLoadEvalDatasets={() => void loadEvalDatasets(activeKnowledgeBaseId)}
                      onOpenSavedEvalDataset={(datasetId) => void handleOpenSavedEvalDataset(datasetId)}
                      onDeleteSavedEvalDataset={(datasetId) => void handleDeleteSavedEvalDataset(datasetId)}
                      onLoadEvalRuns={() => void loadEvalRuns(activeKnowledgeBaseId)}
                      onGenerateEvalDataset={() => void handleGenerateEvalDataset(activeKnowledgeBaseId)}
                      onSelectDocument={(documentId) => onSelectDocument(activeKnowledgeBaseId, documentId)}
                      onOpenDocumentDetail={(documentId) => void handleOpenDocumentDetail(activeKnowledgeBaseId, documentId)}
                      onRemoveDocument={(documentId) => onRemoveDocument(activeKnowledgeBaseId, documentId)}
                    />
                  </>
                ) : (
                  <div className="kb-empty kb-empty--workspace">
                    <p className="kb-empty-title">选择一个知识库</p>
                    <p className="kb-empty-sub">查看索引健康度、文档列表和检索调试结果</p>
                  </div>
                )}
                </UploadDropZone>
              </main>
            </div>
          )}
        </section>
      )}

      {showCreateModal && (
        <CreateKnowledgeBaseDialog
          name={newName}
          description={newDescription}
          tags={newTags}
          onNameChange={setNewName}
          onDescriptionChange={setNewDescription}
          onTagsChange={setNewTags}
          onCancel={() => {
            setShowCreateModal(false)
            setNewName('')
            setNewDescription('')
            setNewTags('')
          }}
          onConfirm={handleConfirmCreate}
        />
      )}

      {(docContext.documentDetail || docContext.documentDetailError) && (
        <DocumentDetailDialog
          detail={docContext.documentDetail}
          error={docContext.documentDetailError}
          focusChunkId={docContext.documentDetailFocusChunkId}
          onClose={docContext.closeDocumentDetail}
        />
      )}

      {evalContext.evalDataset && (
        <EvalDatasetDialog
          dataset={evalContext.evalDataset}
          scopeName={evalContext.evalDatasetScopeName}
          onClose={() => evalContext.closeEvalDataset()}
          onUpdateItem={handleUpdateEvalDatasetItem}
          onDeleteItem={handleDeleteEvalDatasetItem}
          onRun={handleRunEvalDataset}
        />
      )}

      <ConfirmDialog
        open={confirmDialog.open}
        title={confirmDialog.title}
        message={confirmDialog.message}
        onConfirm={confirmDialog.onConfirm}
        onCancel={() => setConfirmDialog({ ...confirmDialog, open: false })}
      />
    </>
  )
}

export default KnowledgePanel
