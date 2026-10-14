import type { DocumentItem } from '../../App'
import type { KnowledgeBaseDocumentHealth } from '../../services/api'

export const documentNeedsAttention = (
  document: DocumentItem,
  health?: KnowledgeBaseDocumentHealth,
) => Boolean(health?.needsReindex)
  || document.status === 'failed'
  || document.status === 'processing'
  || document.status === 'ready'
