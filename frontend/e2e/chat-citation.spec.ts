import { expect, test, type Page } from '@playwright/test'

const timestamp = '2026-10-01T12:00:00Z'
const sources = [
  {
    knowledgeBaseId: 'kb-source', documentId: 'first-doc', documentName: '历史资料.md',
    chunkId: 'first-chunk', snippet: '回答中保存的历史片段。',
  },
  {
    knowledgeBaseId: 'kb-source', documentId: 'second-doc', documentName: '补充资料.md',
    chunkId: 'second-chunk', citationSnippet: '回答中保存的补充片段。',
  },
]
const details = (index: number, chunkId = sources[index].chunkId) => {
  const source = sources[index]
  return {
    knowledgeBaseId: 'kb-source',
    document: { id: source.documentId, name: source.documentName, indexedAt: timestamp },
    diagnostics: { rawContentChars: 8, chunkCount: 1 },
    rawContent: `第 ${index + 1} 份资料的原文。`,
    chunks: [{ id: chunkId, index: 0, kind: 'text', text: `第 ${index + 1} 份资料的当前索引片段。` }],
  }
}

const installCitationMocks = async (page: Page) => {
  const conversation = {
    id: 'citation-conversation', title: '引用回归会话', knowledgeScope: 'selected',
    knowledgeBaseId: 'kb-chat', documentId: '', scopeVersion: 1, messageCount: 2,
    createdAt: timestamp, updatedAt: timestamp,
  }
  const messages = [
    { id: 'user-message', role: 'user', content: '这份资料写了什么？', createdAt: timestamp },
    {
      id: 'assistant-message', role: 'assistant', content: '回答引用了两份合成资料。',
      createdAt: timestamp, metadata: { sources },
    },
  ]

  await page.route('**/health', (route) => route.fulfill({ json: { status: 'ok' } }))
  await page.route('**/api/**', (route) => {
    switch (new URL(route.request().url()).pathname) {
      case '/api/auth/bootstrap':
        return route.fulfill({ json: { auth_enabled: false, setup_required: false, username: 'root' } })
      case '/api/config':
        return route.fulfill({ json: { chat: {}, embedding: {}, mcp: {}, retrieval: {} } })
      case '/api/knowledge-bases':
        return route.fulfill({ json: { items: [
          { id: 'kb-chat', name: '当前会话的知识库', documents: [], createdAt: timestamp },
          { id: 'kb-source', name: '引用来源的知识库', documents: sources.map((source) => ({
            id: source.documentId, name: source.documentName, status: 'indexed', size: 42, createdAt: timestamp,
          })), createdAt: timestamp },
        ] } })
      case '/api/conversations':
        return route.fulfill({ json: { items: [conversation] } })
      case '/api/conversations/citation-conversation':
        return route.fulfill({ json: { ...conversation, messages } })
      default:
        return route.fulfill({ status: 501, json: {} })
    }
  })
  return conversation
}

test.describe('聊天引用抽屉', () => {
  test('按保存的来源定位，并在原会话中继续使用草稿', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    const conversation = await installCitationMocks(page)
    await page.route('**/api/knowledge-bases/kb-source/documents/first-doc?*', (route) => {
      expect(new URL(route.request().url()).searchParams.get('focusChunkId')).toBe('first-chunk')
      return route.fulfill({ json: details(0) })
    })
    await page.route(/\/v1\/chat\/completions(?:\/stream)?$/, (route) => route.fulfill({
      contentType: 'text/event-stream',
      body: 'event: done\ndata: {"content":"继续原会话。"}\n\n',
    }))
    await page.goto('/')

    const locate = page.getByRole('button', { name: '定位', exact: true }).first()
    const input = page.getByPlaceholder('输入您的问题', { exact: false })
    const messages = page.locator('.messages-container')
    const draft = '尚未发送的追问'
    await expect(locate).toBeVisible()
    await input.fill(draft)
    await locate.scrollIntoViewIfNeeded()
    const scrollTop = await messages.evaluate((element) => element.scrollTop)
    await locate.click()

    const dialog = page.getByRole('dialog', { name: '历史资料.md' })
    await expect(dialog.getByRole('region', { name: '回答中的引用片段' })).toHaveText(/回答中保存的历史片段/)
    await expect(dialog.locator('.kb-detail-chunk--focused')).toHaveText(/当前索引片段/)
    await dialog.getByRole('tab', { name: /^Chunks/ }).press('ArrowLeft')
    await expect(dialog.getByRole('tab', { name: '原文', exact: true })).toBeFocused()
    await expect(dialog.locator('.kb-detail-pre')).toHaveText(/第 1 份资料的原文/)
    await page.keyboard.press('Escape')
    await expect(dialog).toHaveCount(0)
    await expect(locate).toBeFocused()
    await expect(input).toHaveValue(draft)
    expect(await messages.evaluate((element) => element.scrollTop)).toBe(scrollTop)

    await locate.click()
    await dialog.getByRole('button', { name: '用此文档问答' }).click()
    const ask = page.getByRole('dialog', { name: '用此文档问答' })
    await expect(ask).toContainText('引用来源的知识库 / 历史资料.md')
    await expect(ask.getByRole('button', { name: '在新会话中使用' })).toBeEnabled()
    await ask.getByRole('button', { name: '取消' }).click()
    await expect(ask).toHaveCount(0)
    await expect(locate).toBeFocused()
    await expect(input).toHaveValue(draft)

    const chatRequest = page.waitForRequest((request) => request.url().includes('/v1/chat/completions'))
    await page.getByRole('button', { name: '发送消息' }).click()
    expect((await chatRequest).postDataJSON()).toMatchObject({
      conversationId: conversation.id,
      knowledgeBaseId: conversation.knowledgeBaseId,
      documentId: '',
    })
  })

  test('找不到已删除的引用时保留片段，临时错误可重试并查看更新后的全文', async ({ page }) => {
    await installCitationMocks(page)
    let attempts = 0
    await page.route('**/api/knowledge-bases/kb-source/documents/first-doc?*', (route) => route.fulfill({
      status: 404, json: { error: 'knowledge base not found' },
    }))
    await page.route('**/api/knowledge-bases/kb-source/documents/second-doc?*', (route) => {
      attempts++
      return attempts === 1
        ? route.fulfill({ status: 503, json: { error: 'backend offline' } })
        : route.fulfill({ json: details(1, 'rebuilt-chunk') })
    })
    await page.goto('/')

    const locate = page.getByRole('button', { name: '定位', exact: true })
    await locate.first().click()
    const missing = page.getByRole('dialog', { name: '历史资料.md' })
    await expect(missing.getByRole('alert')).toHaveText(/找不到引用所指的知识库或文档/)
    await expect(missing.getByRole('region')).toHaveText(/回答中保存的历史片段/)
    await expect(missing.getByRole('button', { name: '用此文档问答' })).toHaveCount(0)
    await missing.getByRole('button', { name: '关闭文档详情' }).click()

    await locate.last().click()
    const recovered = page.getByRole('dialog', { name: '补充资料.md' })
    await expect(recovered.getByRole('alert')).toHaveText(/原文加载失败/)
    await expect(recovered.getByRole('region')).toHaveText(/回答中保存的补充片段/)
    await recovered.getByRole('button', { name: '重试' }).click()
    await expect(recovered.getByRole('tab', { name: '原文', exact: true })).toHaveAttribute('aria-selected', 'true')
    await expect(recovered.locator('.kb-detail-pre')).toHaveText('第 2 份资料的原文。')
    await expect(recovered.getByRole('status')).toHaveText(/当前索引中找不到原引用位置/)
    expect(attempts).toBe(2)
  })

  test('关闭后快速打开另一条引用，迟到的详情不会覆盖当前来源', async ({ page }) => {
    await installCitationMocks(page)
    let releaseFirst!: () => void
    const waitForRelease = new Promise<void>((resolve) => { releaseFirst = resolve })
    await page.route('**/api/knowledge-bases/kb-source/documents/first-doc?*', async (route) => {
      await waitForRelease
      await route.fulfill({ json: details(0) })
    })
    await page.route('**/api/knowledge-bases/kb-source/documents/second-doc?*', (route) => route.fulfill({ json: details(1) }))
    await page.goto('/')

    const locate = page.getByRole('button', { name: '定位', exact: true })
    await locate.first().click()
    const first = page.getByRole('dialog', { name: '历史资料.md' })
    await expect(first.getByRole('status')).toHaveText('正在加载原文…')
    await expect(first.getByRole('region')).toHaveText(/回答中保存的历史片段/)
    await first.getByRole('button', { name: '关闭文档详情' }).click()

    await locate.last().click()
    const second = page.getByRole('dialog', { name: '补充资料.md' })
    await expect(second.locator('.kb-detail-chunk--focused')).toHaveText(/第 2 份资料/)
    const firstResponse = page.waitForResponse((response) => response.url().includes('/documents/first-doc'))
    releaseFirst()
    await (await firstResponse).finished()
    await expect(second.locator('.kb-detail-chunk--focused')).toHaveText(/第 2 份资料/)
    await expect(first).toHaveCount(0)
  })
})
