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
  knowledgeBaseId: string | null
  documentId: string | null
  onAddEvalDatasetCandidate: (
    knowledgeBaseId: string,
    documentId: string | null,
    item: EvalGroundTruthCase,
  ) => Promise<EvalDatasetSummary>
}

interface EvalHistory<T> {
  items: T[]
  loading: boolean
  error: string
}

const emptyHistory = { items: [], loading: false, error: '' }

function useEvalHistory<T>(fetchHistory: (id: string) => Promise<{ items?: T[] }>) {
  const [history, setHistory] = useState<Record<string, EvalHistory<T>>>({})
  const requests = useRef(new Map<string, number>())

  const update = useCallback((id: string, change: (entry: EvalHistory<T>) => EvalHistory<T>) => {
    setHistory((previous) => ({ ...previous, [id]: change(previous[id] ?? emptyHistory) }))
  }, [])

  const load = useCallback(async (id: string) => {
    const request = (requests.current.get(id) ?? 0) + 1
    requests.current.set(id, request)
    update(id, (entry) => ({ ...entry, loading: true, error: '' }))

    try {
      const response = await fetchHistory(id)
      if (requests.current.get(id) === request) {
        update(id, () => ({ items: response.items ?? [], loading: false, error: '' }))
      }
    } catch (error) {
      if (requests.current.get(id) === request) {
        update(id, (entry) => ({ ...entry, error: error instanceof Error ? error.message : '加载失败', loading: false }))
      }
    }
  }, [fetchHistory, update])

  return { history, load, update }
}

const emptyCandidateSave = { saving: false, message: '', error: false }
const candidateSaveScope = (knowledgeBaseId: string, documentId: string | null) => (
  JSON.stringify([knowledgeBaseId, documentId || null])
)

export const EvalDatasetProvider: React.FC<EvalDatasetProviderProps> = ({
  children,
  knowledgeBaseId,
  documentId,
  onAddEvalDatasetCandidate,
}) => {
  // Generate Dataset
  const [generatingKnowledgeBaseId, setGeneratingKnowledgeBaseId] = useState<string | null>(null)

  // Dataset List
  const { history: datasetHistory, load: loadEvalDatasets, update: updateDatasetHistory } = useEvalHistory(listEvalDatasets)
  const datasets = (knowledgeBaseId && datasetHistory[knowledgeBaseId]) || emptyHistory

  // Current Dataset
  const [evalDataset, setEvalDataset] = useState<EvalDatasetDetail | null>(null)
  const [evalDatasetScopeName, setEvalDatasetScopeName] = useState('')
  const [openingEvalDatasetId, setOpeningEvalDatasetId] = useState<string | null>(null)

  // Dataset Operations
  const [deletingEvalDatasetId, setDeletingEvalDatasetId] = useState<string | null>(null)

  // Eval Runs
  const { history: runHistory, load: loadEvalRuns } = useEvalHistory(listEvalRuns)
  const runs = (knowledgeBaseId && runHistory[knowledgeBaseId]) || emptyHistory

  // Eval Candidate
  const [candidateSaves, setCandidateSaves] = useState<Record<string, typeof emptyCandidateSave>>({})
  const candidateSave = (knowledgeBaseId && candidateSaves[candidateSaveScope(knowledgeBaseId, documentId)]) || emptyCandidateSave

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

      if (knowledgeBaseId) {
        updateDatasetHistory(knowledgeBaseId, (entry) => ({
          ...entry,
          items: entry.items.filter((dataset) => dataset.id !== datasetId),
        }))
      }

      // Close if currently open
      if (evalDataset?.id === datasetId) {
        closeEvalDataset()
      }
    } finally {
      setDeletingEvalDatasetId(null)
    }
  }, [evalDataset, closeEvalDataset, knowledgeBaseId, updateDatasetHistory])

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
    const scope = candidateSaveScope(knowledgeBaseId, documentId)
    setCandidateSaves((previous) => ({ ...previous, [scope]: { ...emptyCandidateSave, saving: true } }))

    try {
      await onAddEvalDatasetCandidate(knowledgeBaseId, documentId, item)
      setCandidateSaves((previous) => ({
        ...previous, [scope]: { ...emptyCandidateSave, message: '已保存到待审核评测集' },
      }))
      void loadEvalDatasets(knowledgeBaseId)
    } catch (err) {
      setCandidateSaves((previous) => ({
        ...previous, [scope]: { saving: false, message: err instanceof Error ? err.message : '保存失败', error: true },
      }))
    }
  }, [loadEvalDatasets, onAddEvalDatasetCandidate])

  // Memoize context value
  const value = useMemo<EvalDatasetContextValue>(
    () => ({
      generatingKnowledgeBaseId,
      generateEvalDataset,

      evalDatasetSummaries: datasets.items,
      evalDatasetHistoryLoading: datasets.loading,
      evalDatasetHistoryError: datasets.error,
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

      evalRunSummaries: runs.items,
      evalRunHistoryLoading: runs.loading,
      evalRunHistoryError: runs.error,
      loadEvalRuns,
      runEvalDataset,

      savingEvalCandidate: candidateSave.saving,
      evalCandidateSaveMessage: candidateSave.message,
      evalCandidateSaveError: candidateSave.error,
      saveEvalCandidate,
    }),
    [
      generatingKnowledgeBaseId,
      generateEvalDataset,
      datasets,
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
      runs,
      loadEvalRuns,
      runEvalDataset,
      candidateSave,
      saveEvalCandidate,
    ]
  )

  return <EvalDatasetContext.Provider value={value}>{children}</EvalDatasetContext.Provider>
}
