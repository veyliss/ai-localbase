import { test, expect, type Page, type Route } from '@playwright/test'

const timestamp = '2026-10-01T12:00:00Z'

const documents = {
  alpha: {
    id: 'doc-alpha',
    name: 'alpha.pdf',
    size: 2048,
    sizeLabel: '2 KB',
    uploadedAt: timestamp,
    status: 'indexed',
    chunkCount: 4,
  },
  beta: {
    id: 'doc-beta',
    name: 'notes.md',
    size: 1024,
    sizeLabel: '1 KB',
    uploadedAt: timestamp,
    status: 'indexed',
    chunkCount: 2,
  },
}

const respondJson = (route: Route, body: unknown) => route.fulfill({
  status: 200,
  contentType: 'application/json',
  body: JSON.stringify(body),
})

const installKnowledgeApiMocks = async (page: Page) => {
  const unexpectedRequests: string[] = []
  await page.route('**/health', (route) => respondJson(route, { status: 'ok' }))
  await page.route('**/api/**', async (route) => {
    const { pathname } = new URL(route.request().url())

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
        items: [
          { id: 'kb-alpha', name: '资料库 A', description: '第一份资料', documents: [documents.alpha], createdAt: timestamp },
          { id: 'kb-beta', name: '资料库 B', description: '第二份资料', documents: [documents.beta], createdAt: timestamp },
        ],
      })
      return
    }
    if (pathname === '/api/config') {
      await respondJson(route, {
        chat: {},
        embedding: {},
        mcp: { enabled: false },
        retrieval: {},
      })
      return
    }
    if (pathname === '/api/conversations') {
      await respondJson(route, { items: [] })
      return
    }
    if (/^\/api\/knowledge-bases\/[^/]+\/health$/.test(pathname)) {
      const knowledgeBaseId = pathname.split('/')[3]
      const name = knowledgeBaseId === 'kb-alpha' ? '资料库 A' : '资料库 B'
      const document = knowledgeBaseId === 'kb-alpha' ? documents.alpha : documents.beta
      await respondJson(route, {
        knowledgeBaseId,
        name,
        status: knowledgeBaseId === 'kb-alpha' ? 'attention' : 'healthy',
        score: knowledgeBaseId === 'kb-alpha' ? 70 : 100,
        currentIndexVersion: 1,
        metrics: {
          documentCount: 1,
          indexedCount: 1,
          processingCount: 0,
          failedCount: 0,
          emptyContentCount: 0,
          chunkCount: document.chunkCount,
          vectorCount: 0,
          vectorCountStatus: knowledgeBaseId === 'kb-alpha' ? 'dimension_mismatch' : 'ok',
          vectorCountSource: 'unknown',
          summaryChunkCount: 0,
          structuredRowCount: 0,
          rawContentChars: 128,
          qdrantEnabled: true,
          qdrantStatus: knowledgeBaseId === 'kb-alpha' ? 'dimension_mismatch' : 'ok',
          qdrantCollectionStatus: 'green',
          qdrantCollectionExists: true,
          qdrantPointCount: 1,
          qdrantPointCountKnown: true,
          expectedVectorSize: 768,
          qdrantVectorSize: knowledgeBaseId === 'kb-alpha' ? 1024 : 768,
          qdrantSparseEnabled: false,
        },
        recommendations: knowledgeBaseId === 'kb-alpha'
          ? ['Qdrant collection 向量维度为 1024，当前配置为 768，建议更换 collection 前缀后重建索引。']
          : [],
        documents: [{
          documentId: document.id,
          documentName: document.name,
          status: 'indexed',
          chunkCount: document.chunkCount,
          vectorCount: 0,
          vectorCountStatus: knowledgeBaseId === 'kb-alpha' ? 'dimension_mismatch' : 'ok',
          vectorCountSource: 'unknown',
          summaryChunkCount: 0,
          structuredRowCount: 0,
          rawContentChars: 128,
          rawContentAvailable: true,
          needsReindex: knowledgeBaseId === 'kb-alpha',
          recommendation: knowledgeBaseId === 'kb-alpha' ? '向量维度不一致' : '',
        }],
        indexHistory: [],
      })
      return
    }
    if (pathname === '/api/eval/datasets' || pathname === '/api/eval/runs') {
      await respondJson(route, { items: [] })
      return
    }

    unexpectedRequests.push(`${route.request().method()} ${pathname}`)
    await route.fulfill({ status: 501, contentType: 'application/json', body: '{}' })
  })

  return unexpectedRequests
}

test.describe('隔离知识库工作区回归', () => {
  test('上传目录菜单会打开带目录选择属性的文件选择器', async ({ page }) => {
    const unexpectedRequests = await installKnowledgeApiMocks(page)
    await page.goto('/')
    await expect(page.getByRole('button', { name: '聊天' })).toBeVisible()
    await page.locator('.app-rail-nav').getByRole('button', { name: '知识库' }).click()
    await expect(page.locator('.knowledge-workspace-page')).toBeVisible()

    await page.getByRole('button', { name: '上传' }).click()
    const chooserPromise = page.waitForEvent('filechooser')
    await page.getByRole('menuitem', { name: '上传目录' }).click()
    const chooser = await chooserPromise

    expect(await chooser.element().getAttribute('webkitdirectory')).not.toBeNull()
    expect(unexpectedRequests).toEqual([])
  })

  test('知识库切换保持文档作用域，健康视图展示维度诊断', async ({ page }) => {
    const unexpectedRequests = await installKnowledgeApiMocks(page)
    await page.goto('/')
    await expect(page.getByRole('button', { name: '聊天' })).toBeVisible()

    await page.locator('.app-rail-nav').getByRole('button', { name: '知识库' }).click()
    await expect(page.locator('.knowledge-workspace-page')).toBeVisible()
    await expect(page.locator('.kb-doc-item').filter({ hasText: 'alpha.pdf' })).toBeVisible()

    await page.getByRole('tab', { name: '检索测试' }).click()
    await page.getByRole('tab', { name: '索引健康' }).click()
    await expect(page.locator('.kb-health-index-meta')).toContainText('1024 / 768')
    await expect(page.locator('.kb-health-recommendations'))
      .toContainText('向量维度为 1024，当前配置为 768')
    await page.getByRole('tab', { name: '文档' }).click()

    const secondKnowledgeBase = page.locator('.kb-rail-item').filter({ hasText: '资料库 B' })
    await secondKnowledgeBase.click()
    const secondDocument = page.locator('.kb-doc-item').filter({ hasText: 'notes.md' })
    await expect(secondDocument).toBeVisible()
    await expect(page.locator('.kb-doc-item').filter({ hasText: 'alpha.pdf' })).toHaveCount(0)
    await secondDocument.locator('.kb-doc-main').click()
    await expect(secondDocument).toHaveClass(/kb-doc-item--active/)

    expect(unexpectedRequests).toEqual([])
  })
})
