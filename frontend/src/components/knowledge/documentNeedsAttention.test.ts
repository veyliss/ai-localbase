import { describe, expect, it } from 'vitest'
import type { DocumentItem } from '../../App'
import type { KnowledgeBaseDocumentHealth } from '../../services/api'
import { documentNeedsAttention } from './documentNeedsAttention'

const createDocument = (status: DocumentItem['status']): DocumentItem => ({
  id: `document-${status}`,
  name: `${status}.md`,
  sizeLabel: '1 KB',
  uploadedAt: '2026-01-01T00:00:00Z',
  status,
})

const createHealth = (needsReindex: boolean): KnowledgeBaseDocumentHealth => ({
  documentId: 'document-indexed',
  documentName: 'indexed.md',
  status: 'indexed',
  chunkCount: 1,
  vectorCount: 1,
  vectorCountStatus: 'ok',
  vectorCountSource: 'actual',
  summaryChunkCount: 0,
  structuredRowCount: 0,
  rawContentChars: 10,
  rawContentAvailable: true,
  needsReindex,
})

describe('documentNeedsAttention', () => {
  it('marks failed, processing and ready documents without health data', () => {
    expect(documentNeedsAttention(createDocument('failed'))).toBe(true)
    expect(documentNeedsAttention(createDocument('processing'))).toBe(true)
    expect(documentNeedsAttention(createDocument('ready'))).toBe(true)
  })

  it('keeps a healthy indexed document out of the attention list', () => {
    expect(documentNeedsAttention(createDocument('indexed'), createHealth(false))).toBe(false)
  })

  it('uses health data to catch an indexed document that needs reindexing', () => {
    expect(documentNeedsAttention(createDocument('indexed'), createHealth(true))).toBe(true)
  })
})
