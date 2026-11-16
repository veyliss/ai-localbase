import { test, expect, type Page, type Route } from '@playwright/test'
import type { EvalRunSummary } from '../src/services/api'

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

const evalRun = (runId: string, overrides: Partial<EvalRunSummary> = {}): EvalRunSummary => ({
  runId,
  datasetId: 'eval-alpha',
  datasetName: '公开合成评测集',
  knowledgeBaseId: 'kb-alpha',
  searchMode: 'dense',
  rerankStrategy: 'keyword',
  queryRewriteUsed: false,
  topK: 12,
  comparisonFingerprint: 'web-retrieval-v1:snapshot-alpha',
  startedAt: timestamp,
  elapsedMs: 500,
  metrics: {
    totalCases: 10, hitCount: 9, missCount: 1, hitRate: 0.9, mrr: 0.6,
    latencyP50Ms: 20, latencyP95Ms: 50, lowConfidence: 0, errorCount: 0,
    skippedDisabled: 0, evidenceSupportedCount: 9, evidenceSupportRate: 0.9,
    citationMismatchCount: 0, directEvidenceHitCount: 9, directEvidenceHitRate: 0.9,
    evidenceGateDroppedCount: 0, evidenceGateAffectedCases: 0, evidenceGateEmptyResults: 0,
  },
  ...overrides,
})

const openEvalTrend = async (page: Page) => {
  await page.goto('/')
  await expect(page.getByRole('button', { name: '聊天' })).toBeVisible()
  await page.locator('.app-rail-nav').getByRole('button', { name: '知识库' }).click()
  await page.getByRole('tab', { name: '质量评估' }).click()
  await page.getByRole('tab', { name: '质量趋势' }).click()
  await expect(page.locator('.kb-eval-trend-panel')).toBeVisible()
}

const respondJson = (route: Route, body: unknown) => route.fulfill({
  status: 200,
  contentType: 'application/json',
  body: JSON.stringify(body),
})

const installKnowledgeApiMocks = async (page: Page, evalRuns: EvalRunSummary[] = []) => {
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
      await respondJson(route, { items: pathname === '/api/eval/runs' ? evalRuns : [] })
      return
    }

    unexpectedRequests.push(`${route.request().method()} ${pathname}`)
    await route.fulfill({ status: 501, contentType: 'application/json', body: '{}' })
  })

  return unexpectedRequests
}

test.describe('检索评测趋势可比性', () => {
  test('仅对同条件快照显示涨跌和曲线，刷新失败保留旧记录', async ({ page }, testInfo) => {
    const pageErrors: string[] = []
    page.on('pageerror', (error) => pageErrors.push(error.message))
    const latest = evalRun('latest')
    const unrelated = evalRun('other', { comparisonFingerprint: 'web-retrieval-v1:other-index' })
    const previous = evalRun('previous', {
      searchMode: 'hybrid',
      startedAt: '2026-09-30T12:00:00Z',
      metrics: { ...latest.metrics, hitRate: 0.7, mrr: 0.3 },
    })
    const unexpectedRequests = await installKnowledgeApiMocks(page, [latest, unrelated, previous])
    await openEvalTrend(page)
    await page.setViewportSize({ width: 1280, height: 1200 })

    const panel = page.locator('.kb-eval-trend-panel')
    await expect(panel.getByLabel('评测可比性说明')).toContainText('1 次不同条件运行')
    await expect(panel.locator('.kb-eval-trend-summary')).toContainText('+20.0%')
    await expect(panel.locator('.kb-eval-trend-summary')).toContainText('+0.300')
    await expect(panel.locator('.kb-eval-chart-head')).toContainText('最近 2 次运行')
    await expect(panel.locator('.kb-eval-run-table tbody tr')).toHaveCount(3)
    await expect(panel).toContainText('不代表生成答案正确率')
    await expect(panel).toContainText('Top K 12')
    await page.screenshot({ path: testInfo.outputPath('evaluation-trend-comparable.png'), fullPage: true })
    await page.setViewportSize({ width: 390, height: 844 })
    await expect(panel.getByLabel('评测可比性说明')).toBeVisible()
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true)
    await page.screenshot({ path: testInfo.outputPath('evaluation-trend-narrow.png'), fullPage: true })
    await page.setViewportSize({ width: 1280, height: 1200 })

    await page.route('**/api/eval/runs**', (route) => route.fulfill({ status: 500, contentType: 'application/json', body: '{"error":"合成刷新失败"}' }))
    await panel.getByRole('button', { name: '刷新质量趋势' }).click()
    await expect(panel.locator('.kb-eval-history-error')).toBeVisible()
    await expect(panel.locator('.kb-eval-run-table tbody tr')).toHaveCount(3)

    await page.route('**/api/eval/runs**', (route) => respondJson(route, { items: [] }))
    await panel.getByRole('button', { name: '刷新质量趋势' }).click()
    await expect(panel).toContainText('暂无运行记录')
    await expect(panel.locator('.kb-eval-history-error')).toHaveCount(0)
    await expect(panel.locator('.kb-eval-chart')).toHaveCount(0)
    expect(pageErrors).toEqual([])
    expect(unexpectedRequests).toEqual([])
  })

  for (const scenario of ['不同评测集', '不同样本数', '不同索引快照', '缺少旧快照', '运行中资源变更'] as const) {
    test(`${scenario}不显示涨跌或策略改进结论`, async ({ page }) => {
      const latest = evalRun('latest', scenario === '缺少旧快照' ? { comparisonFingerprint: undefined }
        : scenario === '运行中资源变更' ? { comparisonFingerprint: undefined, comparisonUnavailableReason: '评测前后索引或模型配置发生变化，不能验证可比性。' } : {})
      const previous = evalRun('previous', {
        datasetId: scenario === '不同评测集' ? 'eval-beta' : latest.datasetId,
        comparisonFingerprint: scenario === '不同索引快照' ? 'web-retrieval-v1:rebuilt' : latest.comparisonFingerprint,
        metrics: { ...latest.metrics, totalCases: scenario === '不同样本数' ? 9 : 10, hitRate: 0.1, mrr: 0.1 },
      })
      const unexpectedRequests = await installKnowledgeApiMocks(page, [latest, previous])
      await openEvalTrend(page)
      const panel = page.locator('.kb-eval-trend-panel')
      await expect(panel.getByLabel('评测可比性说明')).toContainText(scenario === '缺少旧快照' ? '无法验证可比性'
        : scenario === '运行中资源变更' ? '配置发生变化' : '暂无同条件历史运行')
      await expect(panel.locator('.kb-eval-trend-summary [data-direction]')).toHaveCount(0)
      await expect(panel.locator('.kb-eval-chart')).toHaveCount(0)
      await expect(panel).not.toContainText('当前排序策略较上一轮更有效')
      await expect(panel.locator('.kb-eval-run-table tbody tr')).toHaveCount(2)
      expect(unexpectedRequests).toEqual([])
    })
  }
})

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
