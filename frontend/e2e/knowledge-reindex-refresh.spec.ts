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

const healthyDocuments = [
  { ...documentItem(true), id: 'healthy-a', name: 'healthy-a.md' },
  { ...documentItem(true), id: 'healthy-b', name: 'healthy-b.md' },
]

const respondJson = (route: Route, body: unknown, status = 200) => route.fulfill({
  status,
  contentType: 'application/json',
  body: JSON.stringify(body),
})

const installMocks = async (page: Page, failReindex = false) => {
  let reindexed = false
  let removed = false
  let reindexRequests = 0
  let healthRequests = 0
  const getDocuments = () => removed ? healthyDocuments : [documentItem(reindexed), ...healthyDocuments]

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
          documents: getDocuments(),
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
      const documents = getDocuments()
      const chunkCount = documents.reduce((total, document) => total + document.chunkCount, 0)
      const needsAttention = !reindexed && !removed
      await respondJson(route, {
        knowledgeBaseId: 'kb-reindex',
        name: '重建测试库',
        status: needsAttention ? 'attention' : 'healthy',
        score: needsAttention ? 70 : 100,
        currentIndexVersion: reindexed ? 2 : 1,
        metrics: {
          documentCount: documents.length,
          indexedCount: documents.length,
          processingCount: 0,
          failedCount: 0,
          emptyContentCount: 0,
          chunkCount,
          vectorCount: chunkCount,
          vectorCountStatus: 'ok',
          vectorCountSource: 'actual',
          summaryChunkCount: 0,
          structuredRowCount: 0,
          rawContentChars: 256,
          qdrantEnabled: true,
          qdrantStatus: 'ok',
          qdrantCollectionStatus: 'green',
          qdrantCollectionExists: true,
          qdrantPointCount: chunkCount,
          qdrantPointCountKnown: true,
          expectedVectorSize: 768,
          qdrantVectorSize: 768,
          qdrantSparseEnabled: false,
        },
        recommendations: needsAttention ? ['文档索引需要重建'] : [],
        documents: documents.map((document) => ({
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
          needsReindex: needsAttention && document.id === 'doc-reindex',
          recommendation: needsAttention && document.id === 'doc-reindex' ? '索引规则需要重建' : '',
        })),
        indexHistory: [],
      })
      return
    }
    if (pathname === '/api/knowledge-bases/kb-reindex/documents/doc-reindex' && method === 'DELETE') {
      removed = true
      await respondJson(route, { message: 'deleted' })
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
    await expect(page.getByRole('button', { name: '聊天', exact: true })).toBeVisible()
    await page.locator('.app-rail-nav').getByRole('button', { name: '知识库' }).click()

    const row = page.locator('.kb-doc-item').filter({ hasText: 'rebuild-me.pdf' })
    await expect(row).toBeVisible()
    await expect(row).toHaveClass(/kb-doc-item--attention/)
    await expect(row.locator('.kb-doc-num').first()).toHaveText('2')
    await page.getByRole('button', { name: '1 需要处理', exact: true }).click()
    await expect(page.locator('.kb-doc-item')).toHaveCount(1)
    const healthRequestsBeforeReindex = requests.getHealthRequests()
    await row.getByRole('button', { name: '重新解析并重建 rebuild-me.pdf' }).click()

    await expect(row.locator('.kb-doc-num').first()).toHaveText('7')
    await expect(row).not.toHaveClass(/kb-doc-item--attention/)
    await expect(page.locator('.kb-doc-item')).toHaveCount(3)
    await expect(page.getByRole('button', { name: /取消筛选/ })).toHaveCount(0)
    await expect.poll(requests.getReindexRequests).toBe(1)
    await expect.poll(requests.getHealthRequests).toBe(healthRequestsBeforeReindex + 1)
  })

  test('重建失败时保留旧列表数据且不报告刷新成功', async ({ page }) => {
    const requests = await installMocks(page, true)
    await page.goto('/')
    await expect(page.getByRole('button', { name: '聊天', exact: true })).toBeVisible()
    await page.locator('.app-rail-nav').getByRole('button', { name: '知识库' }).click()

    const row = page.locator('.kb-doc-item').filter({ hasText: 'rebuild-me.pdf' })
    await expect(row).toBeVisible()
    await expect(row).toHaveClass(/kb-doc-item--attention/)
    await expect(row.locator('.kb-doc-num').first()).toHaveText('2')
    await page.getByRole('button', { name: '1 需要处理', exact: true }).click()
    const healthRequestsBeforeReindex = requests.getHealthRequests()
    await row.getByRole('button', { name: '重新解析并重建 rebuild-me.pdf' }).click()

    await expect(page.locator('.kb-inline-error')).toContainText('reindex failed')
    await expect(row.locator('.kb-doc-num').first()).toHaveText('2')
    await expect(page.locator('.kb-doc-item')).toHaveCount(1)
    await page.getByRole('button', { name: '取消筛选（1）' }).click()
    await expect(page.locator('.kb-doc-item')).toHaveCount(3)
    await expect.poll(requests.getReindexRequests).toBe(1)
    await expect.poll(requests.getHealthRequests).toBe(healthRequestsBeforeReindex)
  })

  test('删除最后一个异常文档后立即恢复健康文档', async ({ page }) => {
    await installMocks(page)
    await page.goto('/')
    await page.locator('.app-rail-nav').getByRole('button', { name: '知识库' }).click()
    await page.getByRole('button', { name: '1 需要处理', exact: true }).click()
    await expect(page.locator('.kb-doc-item')).toHaveCount(1)
    await page.getByRole('button', { name: '打开 rebuild-me.pdf 的操作菜单' }).click()
    await page.getByRole('menuitem', { name: '删除文档' }).click()
    await page.getByRole('button', { name: '确认删除', exact: true }).click()

    await expect(page.locator('.kb-doc-item')).toHaveCount(2)
    await expect(page.locator('.kb-doc-item').filter({ hasText: 'healthy-a.md' })).toBeVisible()
    await expect(page.locator('.kb-doc-item').filter({ hasText: 'healthy-b.md' })).toBeVisible()
    await expect(page.getByRole('button', { name: /取消筛选/ })).toHaveCount(0)
  })
})
