import { expect, test, type Page } from '@playwright/test'

const fixtureConfig = {
  chat: { baseUrl: 'http://localhost:11434', model: 'fixture-model' },
  embedding: { baseUrl: 'http://localhost:11434', model: 'fixture-embedding' },
  mcp: { enabled: false },
  retrieval: {},
}

const fixtureKey = {
  id: 'fixture-key',
  name: '测试客户端',
  prefix: 'fixture',
  scopes: ['openai:chat'],
  createdAt: '2026-10-01T12:00:00Z',
}

const installSettingsMocks = async (page: Page) => {
  await page.route('**/health', (route) => route.fulfill({ json: { status: 'ok' } }))
  await page.route('**/api/**', (route) => {
    const { pathname } = new URL(route.request().url())
    switch (pathname) {
      case '/api/auth/bootstrap':
        return route.fulfill({ json: { auth_enabled: false, setup_required: false } })
      case '/api/conversations':
      case '/api/knowledge-bases':
        return route.fulfill({ json: { items: [] } })
      case '/api/config':
        return route.fulfill({ json: fixtureConfig })
      default:
        return route.fulfill({ status: 501, json: {} })
    }
  })
}

const openSettings = async (page: Page) => {
  await page.goto('/')
  const workspaceNav = page.getByRole('navigation', { name: '工作区', exact: true })
  await workspaceNav.getByRole('button', { name: '设置' }).click()
  return workspaceNav
}

const openModelSettings = async (page: Page) => {
  const workspaceNav = await openSettings(page)
  await page.getByRole('button', { name: /^模型/ }).click()
  const model = page.locator('#chat-model')
  await expect(model).toHaveValue(fixtureConfig.chat.model)
  return { workspaceNav, model }
}

const startAPIKeyCreation = async (page: Page) => {
  await page.getByRole('button', { name: /^接入与密钥/ }).click()
  await page.getByRole('button', { name: '创建', exact: true }).click()
  await page.getByLabel('密钥名称').fill(fixtureKey.name)
  await page.getByRole('button', { name: '创建 API Key' }).click()
}

test('设置分类切换保留草稿，页内返回和桌面导航共用离开确认', async ({ page }) => {
  await installSettingsMocks(page)
  const { workspaceNav, model } = await openModelSettings(page)
  await model.fill('draft-model')

  await page.getByRole('button', { name: /^检索/ }).click()
  await page.getByRole('button', { name: /^模型/ }).click()
  await expect(model).toHaveValue('draft-model')

  const dialog = page.getByRole('dialog', { name: '放弃未保存的更改？' })
  await page.getByRole('button', { name: '返回聊天' }).click()
  await dialog.getByRole('button', { name: '继续编辑' }).click()
  await expect(model).toHaveValue('draft-model')

  const knowledge = workspaceNav.getByRole('button', { name: '知识库' })
  await knowledge.click()
  await dialog.getByRole('button', { name: '放弃并离开' }).click()
  await expect(knowledge).toHaveAttribute('aria-current', 'page')
  await expect(model).toHaveCount(0)
})

test('设置离开依次确认一次性密钥和未保存草稿', async ({ page }) => {
  await installSettingsMocks(page)
  await page.route('**/api/auth/api-keys', (route) => route.fulfill({
    json: route.request().method() === 'POST'
      ? { item: fixtureKey, token: 'fixture-token' }
      : { items: [] },
  }))

  const { workspaceNav, model } = await openModelSettings(page)
  await model.fill('draft-model')
  await startAPIKeyCreation(page)

  const keyDialog = page.getByRole('alertdialog', { name: '保存新的 API Key' })
  await expect(keyDialog).toBeVisible()
  const knowledge = workspaceNav.getByRole('button', { name: '知识库' })
  await knowledge.click()
  const keyConfirmation = page.getByRole('dialog', { name: '确认已经保存 API Key？' })
  await keyConfirmation.getByRole('button', { name: '留在当前页' }).click()
  await expect(keyDialog).toBeVisible()

  await knowledge.click()
  await keyConfirmation.getByRole('button', { name: '已保存并继续' }).click()
  const draftConfirmation = page.getByRole('dialog', { name: '放弃未保存的更改？' })
  await draftConfirmation.getByRole('button', { name: '放弃并离开' }).click()
  await expect(knowledge).toHaveAttribute('aria-current', 'page')
})

for (const createSucceeds of [true, false]) {
  test(`窄屏创建密钥${createSucceeds ? '成功后保留一次性密钥并确认离开' : '失败后留在设置展示错误'}`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    await installSettingsMocks(page)
    let finishCreation!: () => void
    const pendingCreation = new Promise<void>((resolve) => { finishCreation = resolve })
    await page.route('**/api/auth/api-keys', async (route) => {
      if (route.request().method() !== 'POST') return route.fulfill({ json: { items: [] } })
      await pendingCreation
      return createSucceeds
        ? route.fulfill({ json: { item: fixtureKey, token: 'fixture-token' } })
        : route.fulfill({ status: 500, json: { error: '合成密钥创建失败' } })
    })

    const workspaceNav = await openSettings(page)
    await startAPIKeyCreation(page)
    await expect(page.getByRole('button', { name: '创建中...' })).toBeDisabled()
    await expect(page.getByRole('button', { name: '返回设置分类' })).toBeDisabled()

    const settings = workspaceNav.getByRole('button', { name: '设置' })
    const knowledge = workspaceNav.getByRole('button', { name: '知识库' })
    await knowledge.click()
    await workspaceNav.getByRole('button', { name: '聊天' }).click()
    await expect(settings).toHaveAttribute('aria-current', 'page')
    finishCreation()

    if (createSucceeds) {
      const confirmation = page.getByRole('dialog', { name: '确认已经保存 API Key？' })
      await expect(confirmation).toBeVisible()
      await expect(page.locator('.settings-created-token-dialog code')).toHaveText('fixture-token')
      await confirmation.getByRole('button', { name: '已保存并继续' }).click()
    } else {
      await expect(page.getByText('合成密钥创建失败', { exact: true })).toBeVisible()
      await expect(settings).toHaveAttribute('aria-current', 'page')
      await knowledge.click()
    }
    await expect(knowledge).toHaveAttribute('aria-current', 'page')
  })
}

for (const saveSucceeds of [true, false]) {
  test(`窄屏保存${saveSucceeds ? '成功后前往原目标' : '失败后保留草稿'}`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    await installSettingsMocks(page)
    let finishSave!: () => void
    const pendingSave = new Promise<void>((resolve) => { finishSave = resolve })
    await page.route('**/api/config', async (route) => {
      if (route.request().method() !== 'PUT') return route.fallback()
      await pendingSave
      return saveSucceeds
        ? route.fulfill({ json: route.request().postDataJSON() })
        : route.fulfill({ status: 500, json: { error: '合成保存失败' } })
    })

    const { workspaceNav, model } = await openModelSettings(page)
    await model.fill('draft-model')
    await page.getByRole('button', { name: '保存', exact: true }).click()
    await expect(page.getByRole('status').getByText('正在保存')).toBeVisible()

    const knowledge = workspaceNav.getByRole('button', { name: '知识库' })
    await knowledge.click()
    await workspaceNav.getByRole('button', { name: '聊天' }).click()
    await expect(workspaceNav.getByRole('button', { name: '设置' })).toHaveAttribute('aria-current', 'page')
    finishSave()

    if (saveSucceeds) {
      await expect(knowledge).toHaveAttribute('aria-current', 'page')
    } else {
      await expect(page.getByRole('status').getByText('保存失败', { exact: true })).toBeVisible()
      await expect(model).toHaveValue('draft-model')
      await knowledge.click()
      await expect(page.getByRole('dialog', { name: '放弃未保存的更改？' })).toBeVisible()
    }
  })
}
