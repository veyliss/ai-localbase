import { expect, test, type Route } from '@playwright/test'

const timestamp = '2026-10-01T12:00:00Z'
const conversation = {
  id: 'keyboard-conversation',
  title: '原会话标题',
  knowledgeBaseId: '',
  documentId: '',
  knowledgeScope: 'none',
  scopeVersion: 1,
  createdAt: timestamp,
  updatedAt: timestamp,
  messageCount: 1,
}
const messages = [
  { id: 'question', role: 'user', content: '用于验证键盘操作的原消息', createdAt: timestamp },
]

test('手机抽屉内按 Esc 先取消重命名，再关闭抽屉', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const renameRequests: unknown[] = []
  const respond = (route: Route, json: unknown, status = 200) => route.fulfill({ json, status })
  await page.route('**/health', (route) => respond(route, { status: 'ok' }))
  await page.route('**/api/**', (route) => {
    const request = route.request()
    if (request.method() === 'PUT') renameRequests.push(request.postDataJSON())
    switch (new URL(request.url()).pathname) {
      case '/api/auth/bootstrap':
        return respond(route, { auth_enabled: false, setup_required: false, setup_token_required: false })
      case '/api/config':
        return respond(route, { chat: {}, embedding: {}, mcp: { enabled: false }, retrieval: {} })
      case '/api/knowledge-bases':
        return respond(route, { items: [] })
      case '/api/conversations':
        return respond(route, { items: [conversation] })
      case `/api/conversations/${conversation.id}`:
        return respond(route, { ...conversation, messages })
      default:
        return respond(route, {}, 501)
    }
  })
  await page.goto('/')
  await expect(page.getByText(messages[0].content, { exact: true })).toBeVisible()

  const toggle = page.getByRole('button', { name: '会话', exact: true })
  await toggle.click()
  const drawer = page.getByRole('dialog', { name: '会话', exact: true })
  const menu = drawer.getByRole('button', { name: '打开会话菜单' })
  await menu.click()
  await drawer.getByRole('button', { name: '重命名' }).click()

  const editor = drawer.getByRole('textbox')
  await editor.fill('应该被取消的标题')
  await editor.press('Escape')
  await expect(drawer).toBeVisible()
  await expect(editor).toHaveCount(0)
  await expect(drawer.getByRole('button', { name: /原会话标题.*1 条消息/ })).toBeVisible()
  await expect(menu).toBeFocused()

  await menu.press('Escape')
  await expect(drawer).toHaveCount(0)
  await expect(toggle).toBeFocused()
  expect(renameRequests).toEqual([])
})
