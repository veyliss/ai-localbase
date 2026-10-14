import React, { createContext, useContext, useState, useCallback, useMemo, useRef, type ReactNode } from 'react'
import type {
  EvalDatasetSummary,
  EvalDatasetDetail,
  EvalGroundTruthCase,
  EvalRunSummary,
  EvalRunOptions,
  RetrievalSearchMode,
  GenerateEvalDatasetResponse,
  RunEvalDatasetResponse,
  UpdateEvalDatasetItemResponse,
  DeleteEvalDatasetItemResponse,
} from '../../../services/api'
import {
  generateEvalDataset as apiGenerateEvalDataset,
  listEvalDatasets,
  listEvalRuns,
  getEvalDataset,
  deleteEvalDataset as apiDeleteEvalDataset,
  updateEvalDatasetItem,
  deleteEvalDatasetItem,
  runEvalDataset as apiRunEvalDataset,
} from '../../../services/api'

interface EvalDatasetContextValue {
  // Generate Dataset
  generatingKnowledgeBaseId: string | null
  generateEvalDataset: (knowledgeBaseId: string) => Promise<GenerateEvalDatasetResponse>

  // Dataset List
  evalDatasetSummaries: EvalDatasetSummary[]
  evalDatasetHistoryLoading: boolean
  evalDatasetHistoryError: string
  loadEvalDatasets: (knowledgeBaseId: string) => Promise<void>

  // Current Dataset
  evalDataset: EvalDatasetDetail | null
  evalDatasetScopeName: string
  openingEvalDatasetId: string | null
  openEvalDataset: (datasetId: string) => Promise<void>
  closeEvalDataset: () => void

  // Dataset Operations
  deletingEvalDatasetId: string | null
  deleteEvalDataset: (datasetId: string) => Promise<void>
  updateDatasetItem: (
    datasetId: string,
    itemId: string,
    item: EvalGroundTruthCase
  ) => Promise<UpdateEvalDatasetItemResponse>
  deleteDatasetItem: (
    datasetId: string,
    itemId: string
  ) => Promise<DeleteEvalDatasetItemResponse>

  // Eval Runs
  evalRunSummaries: EvalRunSummary[]
  evalRunHistoryLoading: boolean
  evalRunHistoryError: string
  loadEvalRuns: (knowledgeBaseId: string) => Promise<void>
  runEvalDataset: (
    datasetId: string,
    options?: RetrievalSearchMode | EvalRunOptions
  ) => Promise<RunEvalDatasetResponse>

  // Eval Candidate
  savingEvalCandidate: boolean
  evalCandidateSaveMessage: string
  evalCandidateSaveError: boolean
  saveEvalCandidate: (
    knowledgeBaseId: string,
    documentId: string | null,
    item: EvalGroundTruthCase,
  ) => Promise<void>
}

const EvalDatasetContext = createContext<EvalDatasetContextValue | null>(null)

export const useEvalDataset = () => {
  const context = useContext(EvalDatasetContext)
  if (!context) {
    throw new Error('useEvalDataset must be used within EvalDatasetProvider')
  }
  return context
}

interface EvalDatasetProviderProps {
  children: ReactNode
  onAddEvalDatasetCandidate: (
    knowledgeBaseId: string,
    documentId: string | null,
    item: EvalGroundTruthCase,
  ) => Promise<EvalDatasetSummary>
}

export const EvalDatasetProvider: React.FC<EvalDatasetProviderProps> = ({
  children,
  onAddEvalDatasetCandidate,
}) => {
  // Generate Dataset
  const [generatingKnowledgeBaseId, setGeneratingKnowledgeBaseId] = useState<string | null>(null)

  // Dataset List
  const [evalDatasetSummaries, setEvalDatasetSummaries] = useState<EvalDatasetSummary[]>([])
  const [evalDatasetHistoryLoading, setEvalDatasetHistoryLoading] = useState(false)
  const [evalDatasetHistoryError, setEvalDatasetHistoryError] = useState('')
  const evalDatasetLoadSeqRef = useRef(0)

  // Current Dataset
  const [evalDataset, setEvalDataset] = useState<EvalDatasetDetail | null>(null)
  const [evalDatasetScopeName, setEvalDatasetScopeName] = useState('')
  const [openingEvalDatasetId, setOpeningEvalDatasetId] = useState<string | null>(null)

  // Dataset Operations
  const [deletingEvalDatasetId, setDeletingEvalDatasetId] = useState<string | null>(null)

  // Eval Runs
  const [evalRunSummaries, setEvalRunSummaries] = useState<EvalRunSummary[]>([])
  const [evalRunHistoryLoading, setEvalRunHistoryLoading] = useState(false)
  const [evalRunHistoryError, setEvalRunHistoryError] = useState('')
  const evalRunLoadSeqRef = useRef(0)

  // Eval Candidate
  const [savingEvalCandidate, setSavingEvalCandidate] = useState(false)
  const [evalCandidateSaveMessage, setEvalCandidateSaveMessage] = useState('')
  const [evalCandidateSaveError, setEvalCandidateSaveError] = useState(false)

  // Generate Dataset
  const generateEvalDataset = useCallback(async (knowledgeBaseId: string) => {
    setGeneratingKnowledgeBaseId(knowledgeBaseId)
    try {
      const result = await apiGenerateEvalDataset(knowledgeBaseId)
      return result
    } finally {
      setGeneratingKnowledgeBaseId(null)
    }
  }, [])

  // Load Dataset List
  const loadEvalDatasets = useCallback(async (knowledgeBaseId: string) => {
    const currentSeq = ++evalDatasetLoadSeqRef.current
    setEvalDatasetHistoryLoading(true)
    setEvalDatasetHistoryError('')

    try {
      const response = await listEvalDatasets(knowledgeBaseId)

      if (currentSeq === evalDatasetLoadSeqRef.current) {
        setEvalDatasetSummaries(response.items ?? [])
      }
    } catch (err) {
      if (currentSeq === evalDatasetLoadSeqRef.current) {
        setEvalDatasetHistoryError(err instanceof Error ? err.message : '加载失败')
      }
    } finally {
      if (currentSeq === evalDatasetLoadSeqRef.current) {
        setEvalDatasetHistoryLoading(false)
      }
    }
  }, [])

  // Open Dataset
  const openEvalDataset = useCallback(async (datasetId: string) => {
    setOpeningEvalDatasetId(datasetId)
    try {
      const detail = await getEvalDataset(datasetId)
      setEvalDataset(detail)

      // Set scope name based on dataset
      const unsafeDetail = detail as unknown as Record<string, string | undefined>
      const kbName = unsafeDetail.knowledgeBaseName
      const docName = unsafeDetail.documentName
      if (kbName && docName) {
        setEvalDatasetScopeName(`${kbName} > ${docName}`)
      } else if (kbName) {
        setEvalDatasetScopeName(kbName)
      } else {
        setEvalDatasetScopeName(detail.id.slice(0, 8))
      }
    } finally {
      setOpeningEvalDatasetId(null)
    }
  }, [])

  const closeEvalDataset = useCallback(() => {
    setEvalDataset(null)
    setEvalDatasetScopeName('')
  }, [])

  // Delete Dataset
  const deleteEvalDataset = useCallback(async (datasetId: string) => {
    setDeletingEvalDatasetId(datasetId)
    try {
      await apiDeleteEvalDataset(datasetId)

      // Remove from list
      setEvalDatasetSummaries(prev => prev.filter(s => s.id !== datasetId))

      // Close if currently open
      if (evalDataset?.id === datasetId) {
        closeEvalDataset()
      }
    } finally {
      setDeletingEvalDatasetId(null)
    }
  }, [evalDataset, closeEvalDataset])

  // Update Dataset Item
  const updateDatasetItem = useCallback(async (
    datasetId: string,
    itemId: string,
    item: EvalGroundTruthCase
  ) => {
    const result = await updateEvalDatasetItem(datasetId, itemId, item)

    // Update local state
    if (evalDataset?.id === datasetId) {
      setEvalDataset(prev => {
        if (!prev) return prev
        return {
          ...prev,
          items: prev.items.map(c => (c.id === itemId ? { ...c, ...item } : c)),
        } as typeof prev
      })
    }

    return result
  }, [evalDataset])

  // Delete Dataset Item
  const deleteDatasetItem = useCallback(async (datasetId: string, itemId: string) => {
    const result = await deleteEvalDatasetItem(datasetId, itemId)

    // Update local state
    if (evalDataset?.id === datasetId) {
      setEvalDataset(prev => {
        if (!prev) return prev
        return {
          ...prev,
          items: prev.items.filter(c => c.id !== itemId),
        } as typeof prev
      })
    }

    return result
  }, [evalDataset])

  // Load Eval Runs
  const loadEvalRuns = useCallback(async (knowledgeBaseId: string) => {
    const currentSeq = ++evalRunLoadSeqRef.current
    setEvalRunHistoryLoading(true)
    setEvalRunHistoryError('')

    try {
      const response = await listEvalRuns(knowledgeBaseId)

      if (currentSeq === evalRunLoadSeqRef.current) {
        setEvalRunSummaries(response.items ?? [])
      }
    } catch (err) {
      if (currentSeq === evalRunLoadSeqRef.current) {
        setEvalRunHistoryError(err instanceof Error ? err.message : '加载失败')
      }
    } finally {
      if (currentSeq === evalRunLoadSeqRef.current) {
        setEvalRunHistoryLoading(false)
      }
    }
  }, [])

  // Run Eval Dataset
  const runEvalDataset = useCallback(async (
    datasetId: string,
    options?: RetrievalSearchMode | EvalRunOptions
  ) => {
    return await apiRunEvalDataset(datasetId, options)
  }, [])

  // Save Eval Candidate
  const saveEvalCandidate = useCallback(async (
    knowledgeBaseId: string,
    documentId: string | null,
    item: EvalGroundTruthCase,
  ) => {
    setSavingEvalCandidate(true)
    setEvalCandidateSaveMessage('')
    setEvalCandidateSaveError(false)

    try {
      await onAddEvalDatasetCandidate(knowledgeBaseId, documentId, item)
      setEvalCandidateSaveMessage('已保存到待审核评测集')
      void loadEvalDatasets(knowledgeBaseId)
    } catch (err) {
      setEvalCandidateSaveMessage(err instanceof Error ? err.message : '保存失败')
      setEvalCandidateSaveError(true)
    } finally {
      setSavingEvalCandidate(false)
    }
  }, [loadEvalDatasets, onAddEvalDatasetCandidate])

  // Memoize context value
  const value = useMemo<EvalDatasetContextValue>(
    () => ({
      generatingKnowledgeBaseId,
      generateEvalDataset,

      evalDatasetSummaries,
      evalDatasetHistoryLoading,
      evalDatasetHistoryError,
      loadEvalDatasets,

      evalDataset,
      evalDatasetScopeName,
      openingEvalDatasetId,
      openEvalDataset,
      closeEvalDataset,

      deletingEvalDatasetId,
      deleteEvalDataset,
      updateDatasetItem,
      deleteDatasetItem,

      evalRunSummaries,
      evalRunHistoryLoading,
      evalRunHistoryError,
      loadEvalRuns,
      runEvalDataset,

      savingEvalCandidate,
      evalCandidateSaveMessage,
      evalCandidateSaveError,
      saveEvalCandidate,
    }),
    [
      generatingKnowledgeBaseId,
      generateEvalDataset,
      evalDatasetSummaries,
      evalDatasetHistoryLoading,
      evalDatasetHistoryError,
      loadEvalDatasets,
      evalDataset,
      evalDatasetScopeName,
      openingEvalDatasetId,
      openEvalDataset,
      closeEvalDataset,
      deletingEvalDatasetId,
      deleteEvalDataset,
      updateDatasetItem,
      deleteDatasetItem,
      evalRunSummaries,
      evalRunHistoryLoading,
      evalRunHistoryError,
      loadEvalRuns,
      runEvalDataset,
      savingEvalCandidate,
      evalCandidateSaveMessage,
      evalCandidateSaveError,
      saveEvalCandidate,
    ]
  )

  return <EvalDatasetContext.Provider value={value}>{children}</EvalDatasetContext.Provider>
}
