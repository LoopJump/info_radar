# Info Radar

单用户信息雷达。当前完成 **M3 个性化阅读**：在 M1 最小阅读流程与 M2 来源发现之上，新增事件关联与重复合并、六维评分与解释、兴趣画像（显式偏好、反馈学习、重置与回滚）、赞/踩反馈撤销、按需深度分析、反馈条件检索、探索位，以及卡片/列表/阅读器三种视图和移动端布局。

## 环境要求

- Go 1.19+（依赖已放在 `third_party/`，可离线构建）
- PostgreSQL 15+
- Node.js 20+（仅构建前端与运行浏览器测试需要）
- DeepSeek API 密钥文件（只通过文件路径引用，不写入代码或日志）

## 快速开始

### 1. 准备数据库

```sh
createdb -O radar info_radar
```

### 2. 配置环境变量

```sh
cp .env.example .env
```

编辑 `.env`，至少设置：

- `DATABASE_URL`：PostgreSQL 连接串
- `PUBLIC_ORIGIN`：浏览器访问来源，例如 `http://127.0.0.1:8080`
- `DEV_INSECURE_COOKIE=true`：仅用于本机回环 HTTP 开发；HTTPS 部署必须设为 `false`
- `DEEPSEEK_API_KEY_FILE`：本机密钥文件绝对路径
- `DEEPSEEK_MODEL`：默认 `deepseek-flash`
- `MODEL_PRICE_FILE`：价格快照文件，例如 `deploy/deepseek-prices.example.json`
- 可选：`BRAVE_API_KEY_FILE` / `TAVILY_API_KEY_FILE`（搜索服务密钥文件）、`GITHUB_TOKEN_FILE`（提高 GitHub API 限额）

### 3. 构建前端

```sh
cd web
npm ci
npm run build
cd ..
```

### 4. 构建、迁移并初始化管理员

```sh
GOCACHE=/tmp/info-radar-go-cache go build -o bin/radar ./cmd/radar
set -a; source .env; set +a
bin/radar migrate
```

准备一个权限为 `0600` 的口令文件，然后初始化管理员（重复初始化会失败，重置使用 `reset-admin`，会撤销全部会话）：

```sh
install -m 600 /dev/null .local/admin-password
# 用编辑器或安全方式写入至少 12 字节的管理员口令，不要提交到 Git
bin/radar init-admin --password-file .local/admin-password
```

### 5. 启动 API 与 Worker

```sh
./scripts/dev.sh
```

脚本会构建 `bin/radar` 并同时启动 `api` 与 `worker`。也可以分开启动：

```sh
bin/radar api
bin/radar worker
```

健康检查：

```sh
curl http://127.0.0.1:8080/healthz
```

## 配置项

| 变量 | 说明 |
|---|---|
| `DATABASE_URL` | PostgreSQL 连接串 |
| `HTTP_ADDR` | API 监听地址，默认 `127.0.0.1:8080` |
| `PUBLIC_ORIGIN` | 允许的浏览器 Origin，必须无路径；HTTPS 部署使用 `https://...` |
| `DEV_INSECURE_COOKIE` | 仅回环开发地址允许 `true` |
| `WEB_DIR` | 前端静态文件目录，默认 `web/dist` |
| `DEEPSEEK_API_KEY_FILE` | DeepSeek 密钥文件路径 |
| `DEEPSEEK_MODEL` | DeepSeek 模型标识 |
| `MODEL_PRICE_FILE` | 调用计费价格快照 JSON |
| `BRAVE_API_KEY_FILE` | Brave Search API 密钥文件；未配置时该搜索服务不可用 |
| `TAVILY_API_KEY_FILE` | Tavily Search API 密钥文件；未配置时该搜索服务不可用 |
| `GITHUB_TOKEN_FILE` | 可选 GitHub Token 文件，用于公开仓库 Release/Commit 抓取 |

## 测试与验收

### Go 单元与数据库集成测试

使用独立的空测试库，测试会覆盖并发迁移、会话、主题、RSS 订阅、Worker、分析失败重试、重复采集、跨主题分析复用、旧 Worker fencing、Feed 与用量，M2 的多来源样本与失败用例、声明式规则建议/修复/回滚、搜索 Provider 授权路由与多轮上限、来源发现需人工确认、回溯不推进增量游标、历史检索与过滤恢复，以及 M3 的事件去重与独立观点、跨主题不同评分与共享阅读状态、反馈与画像重置/回滚、深度分析缓存与原文不可用、中英文检索与反馈过滤、探索位：

```sh
set -a; source .env; set +a
TEST_DATABASE_URL="${DATABASE_URL%/*}/info_radar_test?sslmode=disable" \
  GOCACHE=/tmp/info-radar-go-cache \
  go test -count=1 ./cmd/... ./internal/... ./migrations/...
```

### 前端构建

```sh
cd web && npm run build
```

### 真实浏览器端到端验收

先启动服务（`./scripts/dev.sh`），确保 `.local/admin-password` 或 `E2E_PASSWORD_FILE` 可用，并已安装 Chromium：

```sh
cd web && npx playwright install chromium && cd ..
./scripts/e2e.sh
```

脚本会通过真实浏览器完成 M1 与 M3 验收：登录、创建主题、试采并订阅 RSS、等待 Worker 调用真实 DeepSeek、验证 Feed 中双语文章、收藏与已读在刷新后保留、收藏页、用量页、运行中心、立即采集不重复入库/不重复计费、390px 窄屏布局与注销；M3 还会验证三种视图、六维评分解释、事件关联区、赞/踩/撤销、按需深度分析、显式偏好保存/重置/回滚、点赞检索过滤与清空恢复，以及阅读器与偏好页在移动端无横向溢出。

可选变量：

- `E2E_BASE_URL`：默认 `http://127.0.0.1:8080`
- `E2E_PASSWORD` / `E2E_PASSWORD_FILE`：管理员口令来源
- `E2E_FEED_URL`：覆盖默认 RSS 样本地址

该验收会实际访问外部 RSS 并产生 DeepSeek 费用。

### 手动验收要点

1. 创建主题后，在“信息源”页试采 RSS 并确认订阅。
2. 关闭浏览器，等待 Worker 完成采集与分析；重新打开后 Feed 展示真实文章、中文标题/摘要与评分。
3. 收藏并标记已读，刷新页面与进入“我的收藏”后状态保留。
4. “模型用量”按每次调用展示模型、Token、状态与价格快照；未知用量/费用不显示为 0。
5. 在“主题与设置”中点击“立即采集”，文章数与模型调用数不增加。
6. 断开模型密钥或模拟失败时，文章保持待分析、任务失败可重试，不会出现虚假评分。
7. 展开任意文章查看六维评分、权重版本与缺失维度说明；事件关联区展示事件角色与相关条目。
8. 点赞/点踩/撤销会更新反馈并重算排序；点踩可带原因，反馈可按当前主题或全局生效。
9. 点击“深度分析”由 Worker 抓取原文并调用模型，结果写回详情且复用缓存；原文不可用时保留已有分析或明确失败。
10. “兴趣偏好”页可保存显式偏好、重建学习画像、分别重置显式/学习层，并从版本历史回滚；重置与回滚后排序即时重算。
11. 切换卡片、高密度列表、三栏阅读器视图；搜索页可按点赞/点踩过滤并清空恢复条件。

## 接口契约

M1–M3 实际接口维护在 [`design/contracts/openapi.json`](design/contracts/openapi.json)。`internal/app/openapi_test.go` 会校验 OpenAPI 的路由与方法集合与实现一致，并检查内部 `$ref` 不悬空。

## 数据与安全边界

- 会话 Cookie 为 `HttpOnly`、`SameSite=Lax`，生产要求 `Secure`；数据库只保存会话摘要。
- 写请求校验 `Origin` 与 `X-CSRF-Token`；创建/订阅/任务等写操作支持 `Idempotency-Key`；编辑操作使用 `If-Match` 防止覆盖并发修改。
- 管理员口令使用 Argon2id 哈希，登录按账户与来源限速。
- 出站 RSS 抓取限制为公网 HTTP(S)，逐跳校验重定向，限制响应大小、超时与条目数；内网与回环地址被拒绝。
- RSS 原文只在内存中用于分析和试采展示，不持久化原文正文；模型调用不记录密钥与请求正文。
- 用量按调用登记，失败/未知状态保留空值，不伪造为零；费用按调用时价格快照计算。

## 当前范围

已实现路线图 M1、M2、M3；M4–M5（每日精选/简报、完整运行恢复与多模型等）尚未实现。

### M3 使用说明

- Feed 工具栏可切换“双栏卡片 / 高密度列表 / 三栏阅读器”三种视图，选择会保存在浏览器本地；切换视图保留筛选与当前文章。
- 展开文章可查看六维评分（相关性、兴趣、重要性、质量、新颖性、时效性）、权重版本、缺失维度与相关性理由；探索位文章带“探索”标记。
- 每张卡片提供赞、踩、撤销、反馈范围（当前主题/全局）与点踩原因；反馈会更新学习画像并重算排序，同一文章跨主题评分不同但阅读状态共享。
- “深度分析”按需排队，Worker 抓取原文并调用模型，结果包含问题背景、方法、证据、局限与证据片段；相同输入复用缓存。
- “兴趣偏好”页展示当前生效层、学习画像与证据数，可编辑显式偏好（每行 `key=0–100`）、重建学习画像、分别重置显式/学习层，并查看版本历史与回滚。
- “搜索”页新增点赞/点踩过滤，可与其他条件组合，点击“清空条件”恢复。

### M2 使用说明

- 在“信息源”选择来源类型后试采。静态网页可留空规则让系统给出声明式规则建议，确认后再订阅；规则支持预览、手动应用、自动修复与回滚。
- 在“主题与设置”编辑主题的主动搜索模式（关闭/静态/动态/多轮）、允许的搜索服务、静态查询与搜索时间窗；未授权的搜索服务不会收到任何调用。
- “立即发现”会运行来源发现并生成候选，候选出现在“信息源”页，只有点击“试采并订阅”后才会创建订阅。
- “历史回溯”按指定区间补采，文章标记为回溯；回溯任务不会推进日常订阅的增量游标。
- 导航“搜索”支持按关键词、主题、标签、作者、来源、阅读/收藏状态、回溯/搜索标记、时间区间和评分组合检索；“运行中心”的过滤记录可恢复误过滤文章。
