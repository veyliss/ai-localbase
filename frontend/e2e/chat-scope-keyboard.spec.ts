import { expect, test, type Route } from '@playwright/test'

const timestamp = '2026-10-01T12:00:00Z'
const conversation = {
  id: 'keyboard-scope-conversation',
  title: '原会话标题',
  knowledgeBaseId: 'keyboard-knowledge',
  documentId: '',
  knowledgeScope: 'selected',
  scopeVersion: 1,
  createdAt: timestamp,
  updatedAt: timestamp,
  messageCount: 1,
}
const documents = [
  { id: 'source-a', name: '第一份资料.md' },
  { id: 'source-b', name: '目标资料.md' },
  ...Array.from({ length: 9 }, (_, index) => ({ id: `other-${index}`, name: `其他资料-${index}.md` })),
].map((document) => ({ ...document, status: 'indexed', uploadedAt: timestamp }))

test('检索范围内按 Enter 搜索文档不会应用仍选中的范围', async ({ page }) => {
  const respond = (route: Route, json: unknown, status = 200) => route.fulfill({ json, status })
  await page.route('**/health', (route) => respond(route, { status: 'ok' }))
  await page.route('**/api/**', (route) => {
    switch (new URL(route.request().url()).pathname) {
      case '/api/auth/bootstrap':
        return respond(route, { auth_enabled: false, setup_required: false, setup_token_required: false })
      case '/api/config':
        return respond(route, { chat: {}, embedding: {}, mcp: { enabled: false }, retrieval: {} })
      case '/api/knowledge-bases':
        return respond(route, { items: [{ id: conversation.knowledgeBaseId, name: '测试文档库', documents }] })
      case '/api/conversations':
        return respond(route, { items: [conversation] })
      case `/api/conversations/${conversation.id}`:
        return respond(route, { ...conversation, messages: [
          { id: 'question', role: 'user', content: '用于验证键盘操作的原消息', createdAt: timestamp },
        ] })
      default:
        return respond(route, {}, 501)
    }
  })
  await page.goto('/')
  const scope = page.getByRole('button', { name: /^选择检索范围，当前：/ })
  await scope.click()
  const dialog = page.getByRole('dialog', { name: '选择检索范围' })
  await dialog.getByRole('radio', { name: '单个文档' }).check()
  const document = dialog.getByRole('combobox', { name: '文档', exact: true })
  await document.selectOption('source-a')

  const search = dialog.getByRole('searchbox', { name: '搜索文档' })
  await search.fill('目标')
  await search.press('Enter')
  await expect(dialog).toBeVisible()
  await expect(search).toBeFocused()
  await expect(document).toHaveValue('source-a')

  await document.selectOption('source-b')
  await dialog.getByRole('button', { name: '在新会话中使用' }).press('Enter')
  await expect(dialog).toHaveCount(0)
  await expect(scope).toHaveAccessibleName(/目标资料\.md/)
})
