import { describe, expect, it } from 'vitest'
import type { EvalRunSummary } from '../../services/api'
import { areEvalRunsComparable, getComparableEvalRuns } from './evalRunComparison'

const run = (overrides: Partial<EvalRunSummary> = {}): EvalRunSummary => ({
  runId: 'run-1',
  datasetId: 'eval-1',
  datasetName: '公开评测集',
  knowledgeBaseId: 'kb-1',
  searchMode: 'dense',
  rerankStrategy: 'keyword',
  queryRewriteUsed: false,
  comparisonFingerprint: 'web-retrieval-v1:snapshot-1',
  startedAt: '2026-11-16T00:00:00Z',
  elapsedMs: 100,
  metrics: {
    totalCases: 10, hitCount: 8, missCount: 2, hitRate: 0.8, mrr: 0.7,
    latencyP50Ms: 10, latencyP95Ms: 20, lowConfidence: 0, errorCount: 0,
    skippedDisabled: 0, evidenceSupportedCount: 8, evidenceSupportRate: 0.8,
    citationMismatchCount: 0, directEvidenceHitCount: 8, directEvidenceHitRate: 0.8,
    evidenceGateDroppedCount: 0, evidenceGateAffectedCases: 0, evidenceGateEmptyResults: 0,
  },
  ...overrides,
})

describe('评测运行可比性', () => {
  it('允许固定资源快照下比较不同检索策略', () => {
    expect(areEvalRunsComparable(run(), run({ searchMode: 'hybrid', rerankStrategy: 'semantic', queryRewriteUsed: true, topK: 5 }))).toBe(true)
  })

  it.each([
    { datasetId: 'eval-other' },
    { knowledgeBaseId: 'kb-other' },
    { documentId: 'doc-other' },
    { comparisonFingerprint: 'web-retrieval-v1:changed' },
    { comparisonFingerprint: undefined },
    { comparisonFingerprint: '' },
    { comparisonUnavailableReason: '评测前后索引发生变化' },
    { metrics: { ...run().metrics, totalCases: 9 } },
  ])('拒绝不可比运行 %j', (overrides) => {
    expect(areEvalRunsComparable(run(), run(overrides))).toBe(false)
  })

  it('空样本或两个旧记录也不能形成有效对比', () => {
    const empty = run({ metrics: { ...run().metrics, totalCases: 0 } })
    expect(areEvalRunsComparable(empty, empty)).toBe(false)
    const legacy = run({ comparisonFingerprint: undefined })
    expect(areEvalRunsComparable(legacy, legacy)).toBe(false)
  })

  it('仅保留与最新运行可比的历史，保留时间顺序', () => {
    const latest = run({ runId: 'latest' })
    const other = run({ runId: 'other', datasetId: 'eval-other' })
    const previous = run({ runId: 'previous' })
    expect(getComparableEvalRuns([latest, other, previous])).toEqual([latest, previous])
    expect(getComparableEvalRuns([])).toEqual([])
    expect(getComparableEvalRuns([run({ comparisonFingerprint: undefined })])).toEqual([])
  })

  it('排除检索故障，保留含正常未命中的可比运行', () => {
    const latest = run({ runId: 'latest' })
    const failed = run({ runId: 'failed', comparisonUnavailableReason: '评测存在检索运行错误，不能验证可比性。' })
    const normalMiss = run({ runId: 'miss', metrics: { ...latest.metrics, errorCount: 1 } })
    expect(getComparableEvalRuns([latest, failed, normalMiss])).toEqual([latest, normalMiss])
    expect(getComparableEvalRuns([failed, latest, normalMiss])).toEqual([])
  })
})
