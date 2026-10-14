import { test, expect, type Page, type Route } from '@playwright/test'

const timestamp = '2026-10-01T12:00:00Z'

const documentItem = (reindexed: boolean) => ({
  id: 'doc-reindex',
  name: 'rebuild-me.pdf',
  size: 2048,
  sizeLabel: '2 KB',
  uploadedAt: timestamp,
  status: 'indexed',
  chunkCount: reindexed ? 7 : 2,
  indexedAt: reindexed ? '2026-10-02T12:00:00Z' : timestamp,
  indexRunId: reindexed ? 'run-reindexed' : 'run-old',
  indexVersion: reindexed ? 2 : 1,
})

const respondJson = (route: Route, body: unknown, status = 200) => route.fulfill({
  status,
  contentType: 'application/json',
  body: JSON.stringify(body),
})

const installMocks = async (page: Page, failReindex = false) => {
  let reindexed = false
  let reindexRequests = 0
  let healthRequests = 0

  await page.route('**/health', (route) => respondJson(route, { status: 'ok' }))
  await page.route('**/api/**', async (route) => {
    const { pathname } = new URL(route.request().url())
    const method = route.request().method()

    if (pathname === '/api/auth/bootstrap') {
      await respondJson(route, {
        auth_enabled: false,
        setup_required: false,
        setup_token_required: false,
        username: 'root',
      })
      return
    }
    if (pathname === '/api/knowledge-bases') {
      await respondJson(route, {
        items: [{
          id: 'kb-reindex',
          name: '重建测试库',
          description: '',
          documents: [documentItem(reindexed)],
          createdAt: timestamp,
        }],
      })
      return
    }
    if (pathname === '/api/config') {
      await respondJson(route, { chat: {}, embedding: {}, mcp: { enabled: false }, retrieval: {} })
      return
    }
    if (pathname === '/api/conversations') {
      await respondJson(route, { items: [] })
      return
    }
    if (pathname === '/api/eval/datasets' || pathname === '/api/eval/runs') {
      await respondJson(route, { items: [] })
      return
    }
    if (pathname === '/api/knowledge-bases/kb-reindex/health') {
      healthRequests += 1
      const document = documentItem(reindexed)
      await respondJson(route, {
        knowledgeBaseId: 'kb-reindex',
        name: '重建测试库',
        status: reindexed ? 'healthy' : 'attention',
        score: reindexed ? 100 : 70,
        currentIndexVersion: reindexed ? 2 : 1,
        metrics: {
          documentCount: 1,
          indexedCount: 1,
          processingCount: 0,
          failedCount: 0,
          emptyContentCount: 0,
          chunkCount: document.chunkCount,
          vectorCount: document.chunkCount,
          vectorCountStatus: 'ok',
          vectorCountSource: 'actual',
          summaryChunkCount: 0,
          structuredRowCount: 0,
          rawContentChars: 256,
          qdrantEnabled: true,
          qdrantStatus: 'ok',
          qdrantCollectionStatus: 'green',
          qdrantCollectionExists: true,
          qdrantPointCount: document.chunkCount,
          qdrantPointCountKnown: true,
          expectedVectorSize: 768,
          qdrantVectorSize: 768,
          qdrantSparseEnabled: false,
        },
        recommendations: reindexed ? [] : ['文档索引需要重建'],
        documents: [{
          documentId: document.id,
          documentName: document.name,
          status: 'indexed',
          chunkCount: document.chunkCount,
          vectorCount: document.chunkCount,
          vectorCountStatus: 'ok',
          vectorCountSource: 'actual',
          summaryChunkCount: 0,
          structuredRowCount: 0,
          rawContentChars: 256,
          rawContentAvailable: true,
          needsReindex: !reindexed,
          recommendation: reindexed ? '' : '索引规则需要重建',
        }],
        indexHistory: [],
      })
      return
    }
    if (pathname === '/api/knowledge-bases/kb-reindex/documents/doc-reindex/reindex' && method === 'POST') {
      reindexRequests += 1
      if (failReindex) {
        await respondJson(route, { error: 'reindex failed' }, 500)
      } else {
        reindexed = true
        await respondJson(route, {
          message: 'reindexed',
          knowledgeBaseId: 'kb-reindex',
          document: documentItem(true),
        })
      }
      return
    }

    await respondJson(route, { error: `unexpected request: ${method} ${pathname}` }, 501)
  })

  return {
    getHealthRequests: () => healthRequests,
    getReindexRequests: () => reindexRequests,
  }
}

test.describe('知识库文档重建流程', () => {
  test('重建成功后立即更新文档和索引健康状态', async ({ page }) => {
    const requests = await installMocks(page)
    await page.goto('/')
    await expect(page.getByRole('button', { name: '聊天' })).toBeVisible()
    await page.locator('.app-rail-nav').getByRole('button', { name: '知识库' }).click()

    const row = page.locator('.kb-doc-item').filter({ hasText: 'rebuild-me.pdf' })
    await expect(row).toBeVisible()
    await expect(row).toHaveClass(/kb-doc-item--attention/)
    await expect(row.locator('.kb-doc-num').first()).toHaveText('2')
    const healthRequestsBeforeReindex = requests.getHealthRequests()
    await row.getByRole('button', { name: '重新解析并重建 rebuild-me.pdf' }).click()

    await expect(row.locator('.kb-doc-num').first()).toHaveText('7')
    await expect(row).not.toHaveClass(/kb-doc-item--attention/)
    await expect.poll(requests.getReindexRequests).toBe(1)
    await expect.poll(requests.getHealthRequests).toBe(healthRequestsBeforeReindex + 1)
  })

  test('重建失败时保留旧列表数据且不报告刷新成功', async ({ page }) => {
    const requests = await installMocks(page, true)
    await page.goto('/')
    await expect(page.getByRole('button', { name: '聊天' })).toBeVisible()
    await page.locator('.app-rail-nav').getByRole('button', { name: '知识库' }).click()

    const row = page.locator('.kb-doc-item').filter({ hasText: 'rebuild-me.pdf' })
    await expect(row).toBeVisible()
    await expect(row).toHaveClass(/kb-doc-item--attention/)
    await expect(row.locator('.kb-doc-num').first()).toHaveText('2')
    const healthRequestsBeforeReindex = requests.getHealthRequests()
    await row.getByRole('button', { name: '重新解析并重建 rebuild-me.pdf' }).click()

    await expect(page.locator('.kb-inline-error')).toContainText('reindex failed')
    await expect(row.locator('.kb-doc-num').first()).toHaveText('2')
    await expect.poll(requests.getReindexRequests).toBe(1)
    await expect.poll(requests.getHealthRequests).toBe(healthRequestsBeforeReindex)
  })
})
