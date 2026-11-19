# 浏览器级核心流程

Playwright 测试只在显式提供本地环境变量时运行，默认不会读取文件、创建知识库或访问本地服务。

两个入口互不混跑：`test:e2e:fixtures` 只运行独立渲染与界面回归（自带 Vite fixture 服务），`test:e2e` 只运行 `knowledge-workflow.spec.ts` 的真实应用工作流。渲染 fixture 依赖 dev server 提供的 `/e2e/markdown-fixture.html` 路由，构建产物与 Docker 预览端口不包含该路由，因此不要对预览地址运行渲染类 spec。

## 本地运行

### 独立渲染回归

这组测试只启动 Vite 并使用仓库内的固定 fixture，不访问真实后端、不创建真实知识库，也不读取本地上传文件。覆盖 Markdown 渲染、知识库界面，以及文档重建成功/失败后的列表与健康状态刷新：

```bash
npm run test:e2e:fixtures
```

它会在专用的 `4175` 端口启动独立 Vite fixture，避免占用或误复用 Docker 应用使用的 `4173` 端口。Markdown 覆盖普通首屏、表格、代码、引用、Mermaid 流程图、思维导图、动态模块失败回退、多个图表复用和窄屏溢出；知识库回归覆盖主要工作区交互及重建索引的成功、失败状态。

### 完整知识库流程

1. 确保后端和前端已经启动，并确认浏览器可以访问前端地址。
2. 首次运行时安装 Chromium：

```bash
npx playwright install chromium
```

3. 使用仓库内公开 fixture 运行可重复的上传、索引、检索和证据详情流程：

```bash
E2E_BASE_URL=http://localhost:4173 \
E2E_PUBLIC_FIXTURE=1 \
npm run test:e2e
```

公开模式使用 `backend/eval/fixtures/public-v1/ai-tech-facts.md` 和固定的 Qdrant 事实问题，不需要指定本地文件，也不会读取用户文件。测试仍会创建临时知识库，并在每个用例结束后尝试删除。

公开模式还会验证无答案问题进入低置信路径，不把相关但未提供答案的页面当作确定证据。

4. 如需使用专门准备的本地合成文件和问题运行完整流程：

```bash
E2E_BASE_URL=http://localhost:4173 \
E2E_ALLOW_EXTERNAL_FILE=1 \
E2E_UPLOAD_FILE=/绝对路径/本地文件.txt \
E2E_QUERY='输入一个与本地文件内容相关的问题' \
npm run test:e2e
```

启用认证时提供 `E2E_PASSWORD`；测试会读取登录页返回的默认用户名，也可以用 `E2E_USERNAME` 显式覆盖。聊天引用流程还需要提供 `E2E_CHAT_QUERY`，并确保当前配置的聊天模型可用。公开 fixture 模式也可以额外提供 `E2E_CHAT_QUERY` 运行聊天引用用例。

默认情况下，前置条件缺失（未提供文件与问题、应用尚未初始化、检测到登录保护但没有密码）会让用例带原因跳过。CI 或任何“必须真正跑一遍”的场合请额外设置 `E2E_REQUIRE_WORKFLOW=1`：这些前置条件缺失会直接失败而不是跳过；无答案与聊天引用两个可选功能用例仍按各自条件跳过。

测试会创建带有 `E2E` 前缀的临时知识库，并在每个用例结束后尝试删除。外部文件上传必须显式设置 `E2E_ALLOW_EXTERNAL_FILE=1`，请只使用专门准备的合成文件。**本地文件、问题、模型凭据和测试结果都不会写入仓库。**
