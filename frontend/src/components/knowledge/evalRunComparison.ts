import type { EvalRunSummary } from '../../services/api'

export const areEvalRunsComparable = (latest: EvalRunSummary, previous: EvalRunSummary) => (
  Boolean(latest.comparisonFingerprint)
  && !latest.comparisonUnavailableReason
  && !previous.comparisonUnavailableReason
  && latest.comparisonFingerprint === previous.comparisonFingerprint
  && latest.datasetId === previous.datasetId
  && latest.knowledgeBaseId === previous.knowledgeBaseId
  && latest.documentId === previous.documentId
  && latest.metrics.totalCases > 0
  && latest.metrics.totalCases === previous.metrics.totalCases
)

export const getComparableEvalRuns = (runs: EvalRunSummary[]) => {
  const latest = runs[0]
  return latest ? runs.filter((run) => areEvalRunsComparable(latest, run)) : []
}
