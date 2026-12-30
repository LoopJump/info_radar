# REST 与事件接口设计

[数据模型](database.md) · [前端](frontend.md) · [运行架构](architecture.md)

契约草案。统一前缀 `/api/v1`，JSON 使用 snake_case，时间使用带偏移的 ISO 8601。实现时维护 OpenAPI。下表同一行的相对路径均从版本前缀计算。

## 通用行为

- 单用户登录后通过 HttpOnly、Secure 会话 Cookie 访问，写请求携带 CSRF 令牌。无会话返回 401。调试接口同样需要授权，默认不返回调试载荷。
- 创建任务返回 202 和 run_id。重试、手动执行及导入提交携带 Idempotency-Key，同键同参数复用结果，冲突返回 409。编辑用 If-Match 校验 revision，旧版本返回 412。
- 列表返回 items、next_cursor 和 as_of。游标绑定过滤条件、排序版本与末条 ID，新内容通过刷新加入。错误包含 code、message、request_id、retryable。参数错误 422，上游限流 429，异步失败查任务详情。

## 路由清单

| 资源 | 方法与路径 | 作用 |
|---|---|---|
| 会话 | POST /session · GET /session · DELETE /session | 登录、当前会话及注销 |
| 首页 | GET /home | 当日统计、全局精选、简报、各主题概览和覆盖情况 |
| Topic | POST /topic-drafts · GET /topics · POST /topics · GET /topics/{id} · PATCH /topics/{id} | AI 草稿、创建、修改、暂停。草稿本身不生效 |
| 来源 | GET /sources · POST /sources/preview · GET /source-candidates · POST /topics/{id}/subscriptions · PATCH /subscriptions/{id} | 试采、勾选订阅、健康状态及启停 |
| 调度 | GET /schedules · PUT /schedules/{id} · POST /schedules/preview | 作用域、任务类型、时区、周期、开关、下次运行 |
| 执行 | POST /runs · GET /runs · GET /runs/{id} · POST /runs/{id}/retry · POST /steps/{id}/replay | 手动执行含回溯，查询各轮搜索、步骤、覆盖、调用统计，失败重试及单步重跑 |
| 调试 | GET /steps/{id}/diagnostics | 脱敏提示模板、变量摘要、响应字段及解析错误，不回传正文或密钥 |
| 阅读 | GET /feed · GET /articles/{id} · POST /articles/{id}/analysis | 全局或 Topic Feed、详情与深度分析 |
| 行为 | PATCH /articles/{id}/state · POST /feedback · POST /feedback/{id}/revoke | 阅读、收藏、作用域内反馈与撤销 |
| 检索 | GET /search · GET /filtered · POST /filtered/{id}/restore | 历史搜索、过滤原因、恢复对应 Topic 关联 |
| 交付 | GET /editions · GET /editions/{id}/versions · GET /editions/{id}/versions/{version} | 按 scope 和 kind 查看 top10、brief 的历史、引用与差异 |
| 偏好 | GET /preferences · PATCH /preferences · POST /preferences/rebuild · POST /preferences/reset | 查看生效依据、显式编辑、重算、重置指定层 |
| 变更 | GET /changes · POST /changes/{id}/rollback | 比较版本，回滚为新版本 |
| 服务 | GET /providers · PUT /providers/{id} · POST /providers/{id}/test · GET /usage | 配置别名、模型分配、连接测试及按日期、任务、模型、Topic 分组 |
| 配置 | GET /config/export · POST /config/import/preview · POST /config/import/commit | 导出、预览、按预览 ID 和配置版本确认。数据库恢复仅在服务端执行 |
| 事件 | GET /events | SSE 发送 run.updated、feed.ready、edition.published，按 ID 重查权威状态 |

## 示例

手动回溯调用 `POST /api/v1/runs`。时间区间不含结束点。任务受目标订阅的来源范围约束。

```json
{
  "kind": "backfill",
  "topic_id": "a1234567-1234-4234-8234-123456789abc",
  "range": {"start": "2026-12-17T00:00:00+08:00", "end": "2026-12-24T00:00:00+08:00"}
}
```

```json
{"run_id":"b1234567-1234-4234-8234-123456789abc","status":"queued"}
```

历史查询示例为 `GET /api/v1/search?q=LSM&label=Paper&min_score=85&liked=true&sort=score_desc`。还可传 topic_id、source_id、author、from、to、state、saved、origin、cursor 和 limit。时间字段由 time_field 指定为 published_at 或 first_ready_at。

Feed 条目包含 article_id、topic_ids、score_topic_id、双语标题、summary_zh、来源、时间、labels、score、state、saved、origin 及 revision。跨主题反馈携带 scope，界面显示当前归属。显式全局反馈才直接写入 global。
