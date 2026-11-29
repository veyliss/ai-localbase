import { test, expect, type Locator, type Page, type Route } from '@playwright/test'

const timestamp = '2026-10-01T12:00:00Z'
const draft = '合成检索问题'
const scopeNotice = '知识库范围已更新，已切换到新会话。'

const waitForToast = async (toast: Locator) => {
  await expect(toast).toBeVisible()
  await toast.evaluate(async (element) => {
    await Promise.all(element.getAnimations().map((animation) => animation.finished))
  })
}

const installChatMocks = async (page: Page, messageCount: number, failSecondSend = false) => {
  const conversation = {
    id: 'original-conversation', title: '原会话', knowledgeBaseId: 'kb-test', documentId: '',
    knowledgeScope: 'selected', scopeVersion: 1, createdAt: timestamp, updatedAt: timestamp, messageCount,
  }
  const messages = Array.from({ length: messageCount }, (_, index) => ({
    id: `old-${index}`, role: index % 2 === 0 ? 'user' : 'assistant',
    content: `原消息 ${index + 1}`, createdAt: timestamp,
  }))
  const requests: Array<{ conversationId: string; knowledgeBaseId: string; messages: Array<{ content: string }> }> = []
  const respond = (route: Route, body: unknown, status = 200) => route.fulfill({ status, json: body })

  await page.route('**/health', (route) => respond(route, { status: 'ok' }))
  await page.route('**/api/**', (route) => {
    const { pathname } = new URL(route.request().url())
    switch (pathname) {
      case '/api/auth/bootstrap':
        return respond(route, { auth_enabled: false, setup_required: false, setup_token_required: false, username: 'root' })
      case '/api/knowledge-bases':
        return respond(route, { items: [{ id: 'kb-test', name: '合成知识库', documents: [], createdAt: timestamp }] })
      case '/api/config':
        return respond(route, { chat: {}, embedding: {}, mcp: { enabled: false }, retrieval: {} })
      case '/api/conversations':
        return respond(route, { items: [conversation, { ...conversation, id: 'other-conversation', title: '其他会话', messageCount: 6 }] })
      case '/api/conversations/original-conversation':
        return respond(route, { ...conversation, messages })
      default:
        return respond(route, {}, 501)
    }
  })
  await page.route(/\/v1\/chat\/completions(?:\/stream)?$/, (route) => {
    requests.push(route.request().postDataJSON())
    if (requests.length === 1) return respond(route, { error: '合成范围冲突' }, 409)
    if (requests.length === 2 && failSecondSend) return respond(route, { error: '合成调用失败' }, 500)

    if (!route.request().url().endsWith('/stream')) {
      return respond(route, { choices: [{ message: { role: 'assistant', content: '合成重试成功' } }] })
    }
    return route.fulfill({
      contentType: 'text/event-stream',
      body: 'event: done\ndata: {"content":"合成重试成功"}\n\n',
    })
  })
  return { conversation, requests }
}

interface ScopeRequest {
  conversationId: string
  knowledgeBaseId: string
  documentId: string
  knowledgeScope: string
}

const installSuccessfulChatRequests = async (page: Page) => {
  const requests: ScopeRequest[] = []
  await page.route(/\/v1\/chat\/completions(?:\/stream)?$/, (route) => {
    const { conversationId, knowledgeBaseId, documentId, knowledgeScope } = route.request().postDataJSON() as ScopeRequest
    requests.push({ conversationId, knowledgeBaseId, documentId, knowledgeScope })
    if (route.request().url().endsWith('/stream')) {
      return route.fulfill({ contentType: 'text/event-stream', body: 'event: done\ndata: {"content":"收到测试问题"}\n\n' })
    }
    return route.fulfill({ json: { choices: [{ message: { role: 'assistant', content: '收到测试问题' } }] } })
  })
  return requests
}

test.describe('聊天工作区回归', () => {
  test('迟到的历史详情不会切换到已删除的会话', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    const { conversation } = await installChatMocks(page, 2)
    let releaseHistory!: () => void
    const pendingHistory = new Promise<void>((resolve) => { releaseHistory = resolve })
    const otherUrl = '**/api/conversations/other-conversation'
    await page.route(otherUrl, async (route) => {
      if (route.request().method() === 'DELETE') {
        await route.fulfill({ json: {} })
        return
      }
      await pendingHistory
      await route.fulfill({ json: {
        ...conversation, id: 'other-conversation', title: '其他会话',
        knowledgeBaseId: '', knowledgeScope: 'none',
        messages: [{ id: 'other-message', role: 'assistant', content: '已删除的历史消息', createdAt: timestamp }],
      } })
    })
    await page.goto('/')
    await expect(page.getByText('原消息 2', { exact: true })).toBeVisible()
    const drawer = page.getByRole('dialog', { name: '会话', exact: true })
    const toggle = page.getByRole('button', { name: '会话', exact: true })
    await toggle.click()
    const row = drawer.locator('.conversation-item-row').filter({ hasText: '其他会话' })
    const request = page.waitForRequest((entry) => entry.url().endsWith('/other-conversation') && entry.method() === 'GET')
    await row.getByRole('button', { name: /其他会话/ }).click()
    await request

    page.once('dialog', (dialog) => dialog.accept())
    await row.getByRole('button', { name: '打开会话菜单' }).click()
    await row.getByRole('button', { name: '删除', exact: true }).click()
    await expect(row).toHaveCount(0)

    const response = page.waitForResponse((entry) => entry.url().endsWith('/other-conversation') && entry.request().method() === 'GET')
    releaseHistory()
    await (await response).finished()
    await drawer.getByRole('button', { name: '关闭会话' }).click()
    await expect(page.locator('.chat-topbar-title')).toHaveText('原会话')
    await expect(page.locator('.chat-context-summary')).toHaveAttribute('title', /合成知识库/)
  })

  test('迟到的会话删除保留期间新建的会话和草稿', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    await installChatMocks(page, 2)
    let releaseDeletion!: () => void
    const pendingDeletion = new Promise<void>((resolve) => { releaseDeletion = resolve })
    await page.route('**/api/conversations/other-conversation', async (route) => {
      await pendingDeletion
      await route.fulfill({ json: {} })
    })
    await page.goto('/')
    await expect(page.getByText('原消息 2', { exact: true })).toBeVisible()
    const toggle = page.getByRole('button', { name: '会话', exact: true })
    const drawer = page.getByRole('dialog', { name: '会话', exact: true })
    await toggle.click()
    const row = drawer.locator('.conversation-item-row').filter({ hasText: '其他会话' })
    const request = page.waitForRequest((entry) => entry.url().endsWith('/other-conversation') && entry.method() === 'DELETE')
    page.once('dialog', (dialog) => dialog.accept())
    await row.getByRole('button', { name: '打开会话菜单' }).click()
    await row.getByRole('button', { name: '删除', exact: true }).click()
    await request
    await drawer.getByRole('button', { name: '新建会话' }).click()
    const input = page.getByPlaceholder('输入您的问题', { exact: false })
    await input.fill('删除等待期间的草稿')
    await toggle.click()
    releaseDeletion()
    await expect(row).toHaveCount(0)
    await expect(drawer.locator('.conversation-item.active')).toContainText('新的对话')
    await drawer.getByRole('button', { name: '关闭会话' }).click()
    await expect(input).toHaveValue('删除等待期间的草稿')
  })

  test('手机会话抽屉保留草稿，加载成功后关闭并跨断点复位', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    const { conversation } = await installChatMocks(page, 2)
    let failHistory = true
    await page.route('**/api/conversations/other-conversation', (route) => failHistory
      ? route.fulfill({ status: 500, json: { error: '合成历史错误' } })
      : route.fulfill({ json: {
          ...conversation,
          id: 'other-conversation',
          title: '其他会话',
          messageCount: 1,
          messages: [{ id: 'other-message', role: 'assistant', content: '其他历史消息', createdAt: timestamp }],
        } }))
    await page.goto('/')
    await expect(page.getByText('原消息 2', { exact: true })).toBeVisible()
    const input = page.getByPlaceholder('输入您的问题', { exact: false })
    await input.fill('留在原会话的草稿')
    const toggle = page.getByRole('button', { name: '会话', exact: true })
    const drawer = page.getByRole('dialog', { name: '会话', exact: true })

    await toggle.click()
    await expect(drawer.getByRole('button', { name: '关闭会话' })).toBeFocused()
    await page.keyboard.press('Escape')
    await expect(drawer).toHaveCount(0)
    await expect(toggle).toBeFocused()

    await toggle.click()
    const other = drawer.getByRole('button', { name: /其他会话.*条消息/ })
    await other.click()
    await expect(page.getByText(/加载会话失败.*合成历史错误/)).toBeVisible()
    await expect(drawer).toBeVisible()
    failHistory = false
    await other.click()
    await expect(drawer).toHaveCount(0)
    await expect(page.getByText('其他历史消息')).toBeVisible()

    await toggle.click()
    await drawer.getByRole('button', { name: /原会话.*2 条消息/ }).click()
    await expect(input).toHaveValue('留在原会话的草稿')
    await toggle.click()
    await drawer.getByRole('button', { name: '新建会话' }).click()
    await expect(drawer).toHaveCount(0)
    await expect(input).toHaveValue('')
    await expect(page.locator('.chat-topbar-title')).toHaveText('新的对话')

    await toggle.click()
    await expect(drawer).toBeVisible()
    await page.setViewportSize({ width: 900, height: 844 })
    await expect(drawer).toHaveCount(0)
    await expect(page.locator('.mobile-conversations-backdrop')).toHaveCount(0)
    await input.fill('跨断点后的草稿')
    await page.setViewportSize({ width: 390, height: 844 })
    await expect(toggle).toHaveAttribute('aria-expanded', 'false')
    await expect(input).toHaveValue('跨断点后的草稿')
  })

  test('聊天范围选择区分整库、文档和普通聊天，取消时保留草稿', async ({ page }) => {
    await installChatMocks(page, 0)
    await page.route('**/api/conversations', (route) => route.fulfill({ json: { items: [] } }))
    await page.route('**/api/knowledge-bases', (route) => route.fulfill({ json: { items: [{
      id: 'kb-test',
      name: '合成知识库',
      createdAt: timestamp,
      documents: [{ id: 'doc-test', name: '合成文档.md', status: 'indexed', uploadedAt: timestamp }],
    }] } }))
    const requests = await installSuccessfulChatRequests(page)
    await page.goto('/')
    const input = page.getByPlaceholder('输入您的问题', { exact: false })
    const trigger = page.getByRole('button', { name: /^选择检索范围，当前：/ })
    const picker = page.getByRole('dialog', { name: '选择检索范围' })
    const sendQuestion = async (question: string) => {
      await input.fill(question)
      await input.press('Enter')
      await expect(page.getByText('收到测试问题', { exact: true })).toBeVisible()
    }

    await expect(trigger).toHaveAccessibleName(/合成知识库/)
    await trigger.click()
    await picker.getByRole('radio', { name: '普通聊天' }).check()
    await picker.getByRole('button', { name: '应用范围' }).click()
    await expect(trigger).toHaveAccessibleName(/普通聊天/)
    await trigger.click()
    await expect(picker.getByRole('radio', { name: '普通聊天' })).toBeChecked()
    await picker.getByRole('radio', { name: '整个知识库' }).check()
    await picker.getByRole('combobox', { name: '知识库', exact: true }).selectOption('kb-test')
    await picker.getByRole('button', { name: '应用范围' }).click()
    await expect(trigger).toHaveAccessibleName(/合成知识库/)

    await input.fill('整库问题')
    await trigger.click()
    await expect(picker.getByRole('radio', { name: '整个知识库' })).toBeChecked()
    await picker.getByRole('radio', { name: '单个文档' }).check()
    await picker.getByRole('combobox', { name: '文档', exact: true }).selectOption('doc-test')
    await picker.getByRole('button', { name: '取消' }).click()
    await expect(input).toHaveValue('整库问题')
    await expect(trigger).toHaveAccessibleName(/合成知识库/)
    await sendQuestion('整库问题')

    await trigger.click()
    await picker.getByRole('radio', { name: '单个文档' }).check()
    await picker.getByRole('combobox', { name: '文档', exact: true }).selectOption('doc-test')
    await picker.getByRole('button', { name: '在新会话中使用' }).click()
    await expect(trigger).toHaveAccessibleName(/合成文档\.md/)
    await sendQuestion('文档问题')

    await trigger.click()
    await expect(picker.getByRole('radio', { name: '单个文档' })).toBeChecked()
    await picker.getByRole('radio', { name: '普通聊天' }).check()
    await picker.getByRole('button', { name: '在新会话中使用' }).click()
    await expect(trigger).toHaveAccessibleName(/普通聊天/)
    await sendQuestion('普通问题')

    expect(requests.map(({ knowledgeScope, knowledgeBaseId, documentId }) => [knowledgeScope, knowledgeBaseId, documentId])).toEqual([
      ['selected', 'kb-test', ''],
      ['selected', 'kb-test', 'doc-test'],
      ['none', '', ''],
    ])
    expect(new Set(requests.map(({ conversationId }) => conversationId)).size).toBe(3)
  })

  test('历史全库会话取消范围选择后保留全部知识库语义', async ({ page }) => {
    const { conversation } = await installChatMocks(page, 1)
    const allKnowledge = { ...conversation, knowledgeBaseId: '', knowledgeScope: 'all' }
    await page.route('**/api/conversations', (route) => route.fulfill({ json: { items: [allKnowledge] } }))
    await page.route('**/api/conversations/original-conversation', (route) => route.fulfill({ json: {
      ...allKnowledge,
      messages: [{ id: 'old-message', role: 'assistant', content: '历史全库回答', createdAt: timestamp }],
    } }))
    const requests = await installSuccessfulChatRequests(page)
    await page.goto('/')
    await expect(page.getByText('历史全库回答')).toBeVisible()
    const trigger = page.getByRole('button', { name: /^选择检索范围，当前：/ })
    await expect(trigger).toHaveAccessibleName(/全部知识库/)
    await trigger.click()
    const picker = page.getByRole('dialog', { name: '选择检索范围' })
    await expect(picker.getByText('当前范围为全部知识库。')).toBeVisible()
    await expect(picker.getByRole('radio', { name: '普通聊天' })).not.toBeChecked()
    await picker.getByRole('button', { name: '取消' }).click()
    await expect(trigger).toHaveAccessibleName(/全部知识库/)
    const input = page.getByPlaceholder('输入您的问题', { exact: false })
    await input.fill('继续全库检索')
    await input.press('Enter')
    await expect(page.getByText('收到测试问题', { exact: true })).toBeVisible()
    expect(requests).toEqual([{ conversationId: conversation.id, knowledgeScope: 'all', knowledgeBaseId: '', documentId: '' }])
  })

  for (const messageCount of [0, 1, 3]) {
    test(`范围冲突后原会话保留 ${messageCount} 条消息`, async ({ page }) => {
      const { conversation, requests } = await installChatMocks(page, messageCount)
      await page.goto('/')
      const input = page.getByPlaceholder('输入您的问题', { exact: false })
      const send = page.getByRole('button', { name: '发送消息' })
      await expect(page.locator('.conversation-item.active')).toContainText('原会话')
      await input.fill(draft)
      await send.click()

      await expect(input).toHaveValue(draft)
      await expect(page.getByText(scopeNotice, { exact: true })).toBeVisible()
      const originalTitle = messageCount <= 1 ? draft : conversation.title
      const original = page.getByRole('button', { name: new RegExp(`${originalTitle}.*${messageCount} 条消息`) })
      const emptyGroup = page.getByRole('button', { name: /^空会话/ })
      if (messageCount === 0) {
        await expect(emptyGroup).toHaveAttribute('aria-expanded', 'false')
        await expect(original).toHaveCount(0)
        await emptyGroup.click()
      } else {
        await expect(emptyGroup).toHaveCount(0)
      }
      await expect(original).toBeVisible()
      await expect(page.getByRole('button', { name: /其他会话.*6 条消息/ })).toBeVisible()
      await expect(page.locator('.conversation-item.active')).toContainText('0 条消息')

      await input.press('Enter')
      await expect(page.getByText('合成重试成功', { exact: true })).toBeVisible()
      expect(requests).toHaveLength(2)
      expect(requests[0]?.conversationId).toBe(conversation.id)
      expect(requests[1]?.conversationId).not.toBe(conversation.id)
      expect(requests[1]?.knowledgeBaseId).toBe(conversation.knowledgeBaseId)
      expect(requests[1]?.messages.map((message) => message.content)).toEqual([draft])
    })
  }

  test('历史会话加载期间输入的草稿随首个会话恢复', async ({ page }) => {
    const { conversation } = await installChatMocks(page, 0)
    let releaseHistory!: () => void
    const pendingHistory = new Promise<void>((resolve) => { releaseHistory = resolve })
    await page.route('**/api/conversations/original-conversation', async (route) => {
      await pendingHistory
      await route.fulfill({ json: { ...conversation, messages: [] } })
    })
    await page.goto('/')
    const input = page.getByPlaceholder('输入您的问题', { exact: false })
    await input.fill('启动期间的草稿')
    releaseHistory()
    await expect(page.locator('.conversation-item.active')).toContainText('原会话')
    await expect(input).toHaveValue('启动期间的草稿')
  })

  for (const switchConversation of [true, false]) {
    test(switchConversation ? '迟到的 409 只回滚发起会话' : '409 保留等待期间新写的草稿', async ({ page }) => {
      const { conversation } = await installChatMocks(page, 3)
      const other = {
        id: 'other-conversation', title: '其他会话', knowledgeBaseId: 'kb-test', documentId: '',
        knowledgeScope: 'selected', scopeVersion: 1, createdAt: timestamp, updatedAt: timestamp,
        messageCount: 3, messages: [1, 2, 3].map((i) => ({
          id: `other-${i}`, role: 'user', content: `其他消息 ${i}`, createdAt: timestamp,
        })),
      }
      await page.route('**/api/conversations', (route) => route.fulfill({ json: { items: [conversation, other] } }))
      await page.route('**/api/conversations/other-conversation', (route) => route.fulfill({ json: other }))
      await page.route('**/api/config', (route) => route.fulfill({ json: {
        chat: { provider: 'openai' }, embedding: { provider: 'openai' }, mcp: {}, retrieval: {},
      } }))
      const pendingRequest = page.waitForRequest((request) => request.url().includes('/v1/chat/completions'))
      let releaseConflict!: () => void
      const pendingConflict = new Promise<void>((resolve) => { releaseConflict = resolve })
      await page.route(/\/v1\/chat\/completions(?:\/stream)?$/, async (route) => {
        if (route.request().postDataJSON().conversationId === 'original-conversation') {
          await pendingConflict
          return route.fulfill({ status: 409, json: { error: '合成范围冲突' } })
        }
        if (route.request().url().endsWith('/stream')) {
          return route.fulfill({ contentType: 'text/event-stream', body: 'event: done\ndata: {"content":"乙回答"}\n\n' })
        }
        return route.fulfill({ json: { choices: [{ message: { role: 'assistant', content: '乙回答' } }] } })
      })
      await page.goto('/')
      const input = page.getByPlaceholder('输入您的问题', { exact: false })
      const send = page.getByRole('button', { name: '发送消息' })
      await expect(page.locator('.conversation-item.active')).toContainText('原会话')
      await input.fill(draft)
      await send.click()
      await pendingRequest
      await expect(input).toHaveValue('')
      if (switchConversation) {
        await page.getByRole('button', { name: /其他会话.*条消息/ }).click()
        await expect(page.locator('.conversation-item.active')).toContainText('其他会话')
        await input.fill('乙问题')
        await send.click()
        await expect(page.getByText('乙回答', { exact: true })).toBeVisible()
      }
      await input.fill('等待期间的新草稿')
      releaseConflict()
      const original = page.getByRole('button', { name: /原会话.*3 条消息/ })
      await expect(original).toBeVisible()
      await expect(input).toHaveValue('等待期间的新草稿')
      if (switchConversation) {
        await expect(page.locator('.conversation-item.active')).toContainText('5 条消息')
        await original.click()
        await expect(input).toHaveValue(draft)
      } else {
        await expect(page.getByText(scopeNotice, { exact: true })).toBeVisible()
      }
    })
  }

  for (const width of [390, 769, 1024, 1440]) {
    test(`通知显示期间仍可发送（${width}px）`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 })
      const { requests } = await installChatMocks(page, 0, true)
      await page.goto('/')
      const input = page.getByPlaceholder('输入您的问题', { exact: false })
      const send = page.getByRole('button', { name: '发送消息' })
      await input.fill(draft)
      await send.click()

      const infoToast = page.getByText(scopeNotice, { exact: true })
      await waitForToast(infoToast)
      await expect(input).toHaveValue(draft)
      await send.click({ timeout: 1200 })
      await expect(infoToast).toBeVisible({ timeout: 500 })
      const errorToast = page.locator('.toast-error').filter({ hasText: '合成调用失败' })
      await waitForToast(errorToast)
      await expect(page.locator('.message-content').filter({ hasText: draft })).toBeVisible()
      await input.fill('合成重试请求')
      await send.click({ timeout: 1200 })
      await expect(errorToast).toBeVisible({ timeout: 500 })
      await expect(page.getByText('合成重试成功', { exact: true })).toBeVisible()
      expect(requests).toHaveLength(3)
    })
  }
})
