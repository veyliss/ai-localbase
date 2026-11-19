# public-v1 公开评测夹具

该目录包含公开、短小、可重复上传的科技与 AI 事实夹具，供离线回归和浏览器级 E2E 使用。

## 文件

- `ai-tech-facts.md`：Qdrant、Hugging Face Transformers、scikit-learn、PyTorch 和 TensorFlow 的最小事实集合。
- `evaluation-project.md`：评估框架 Phase 1、Hit Rate、MRR 与结构化查询确定性计算的合成定义。
- `legacy-rag.md`：Qdrant 定义、安装方式与 ai-localbase 后端技术栈的合成事实。
- `records.csv`：成员甲/乙/丙的合成薪资表，用于结构化聚合用例。
- `manifest.json`：稳定的文件、段落锚点、评测用例和公开来源映射。

## 数据边界

- 仅包含公开技术文档中的短事实和来源 URL。
- 不包含网页 HTML、抓取缓存、用户上传文件、知识库快照、账号、Token 或运行结果。
- 评测用例使用 `answer_snippets` 做事实命中校验。数据集中的 `source_documents` 是历史占位 ID：真实模式由 fixture 预检按 SHA-256 与 document_key 重映射到当前索引，离线基线只使用 `answer_snippets`，不依赖这些 ID。
- 真实模式要求四个夹具上传到同一个知识库且全部 `indexed`；预检发现缺失、未索引或跨知识库时会直接停止。
- 来源页面内容变化时，应重新执行校验；无法直接支撑答案的样本不得自动标记为正式通过。
