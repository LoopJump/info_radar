# PostgreSQL 数据模型

[产品需求](PRD.md) · [API](api.md)

逻辑模型，供编写迁移使用。下表省略常规主键及创建、更新时间。业务 ID 建议使用 UUID，时间用 timestamptz，调度另存 IANA 时区。单用户无需租户表。

## 表与约束

| 表 | 关键字段与唯一性 |
|---|---|
| topic | name、description、explicit_config、weights、search_mode、allowed_providers、status、revision |
| source / source_rule | 来源实体以 connector + canonical_url + scope_key 唯一。规则按 source_id + version 唯一，保存验证结果与当前版本指针 |
| topic_source | topic_id + source_id 唯一，保存启停、增量游标、最近成功时间。取消订阅保留历史 |
| source_candidate | topic_id、url、reason、sample_links、state，确认后引用订阅 |
| schedule | scope、kind、timezone、anchor、expression、enabled、next_run_at。scope 为 global 或 topic/id，每种任务单独一行 |
| run / run_step | run 保存 schedule_id、trigger、scheduled_at、window、parent_id、status、lease_until。步骤保存 source_id、attempt、counts、duration、error_code、脱敏诊断 |
| search_query | run_id、round、provider、query、hit_count、duration、estimated_cost |
| article | canonical_url、title_original、title_zh、authors、published_at、first_seen_at、fingerprint、summary_zh、analysis、analysis_version。规范 URL 唯一 |
| occurrence | article_id、source_id、external_key、original_url、run_id、discovered_at。来源与外部标识去重，允许多出处 |
| event / event_article | event 存事件名与摘要，关联表存 event_id、article_id、role、增量说明。独立观点保留各自文章 |
| topic_article | topic_id + article_id 唯一。first_ready_at、origin、visibility、filter_reason、scores、rank_score、score_version、explanation。回溯标记按 Topic 保存 |
| label / article_label | label 按 dimension + normalized_name 唯一，另存别名。关联保存来源为 AI 或人工，支持 Topic 自定义标签 |
| reading_state | article_id 唯一，state、seen_at、read_at、saved_at、revision。跨 Topic 共用阅读和收藏状态 |
| feedback | article_id、scope、action、reason、revokes_id、occurred_at、client_event_id。追加记录，客户端事件 ID 唯一 |
| preference_version | scope、kind、version、values、evidence_refs、active。显式偏好与学习偏好分别版本化 |
| edition / edition_version | edition 按 scope + kind + window_start + window_end 唯一。版本按 edition_id + version 唯一，保存 coverage、status、body、change_note、input_digest |
| edition_item | version_id、article_id、rank、title_snapshot、score_snapshot、citation_key、source_url。引用随版本冻结 |
| provider / usage_call | provider 保存类别、模型、凭证别名。每次调用存 attempt_id、run_id、scope、task、provider、model、tokens、price_snapshot、currency、cost、latency、status |
| change_log | target、actor、before_version、after_version、diff、validation、rollback_of。变更内容先脱敏 |

## 写入与查询约束

- 原文、HTML、附件和包含全文的调试载荷不落库。正文指纹用于查找重复候选，不能仅凭同标题合并。全文不可用时保留处理状态。
- 文章和主题多对多。全局 Feed 对可见关联按 article_id 分组，返回全部命中主题及主评分来源。某一主题误过滤不会隐藏另一主题中的同一文章。
- 阅读进度自动单向推进，手动重置允许回退。用 revision 拒绝旧页面迟到的浏览事件。赞踩按文章和作用域互斥，撤销后从有效反馈重算。
- 计划触发唯一键为 schedule_id + scheduled_at，手动写入用请求幂等键。租约回收不能重复提交同一版本。发布事务同时写入版本、引用和当前版本指针。
- 对 topic_article 建立按主题、可见性、评分和 article_id 的复合索引，时间排序另建 first_ready_at 索引。调度按 enabled、next_run_at 查询，任务按状态与租约检索。
- 派生搜索字段汇总双语标题、摘要、分析、作者、来源和标签。首版英文用全文索引，中文用规范化子串匹配，长词可加 pg_trgm 索引。先过滤再分页，短中文词保留精确子串路径。
- 用量按时间、任务和模型索引。共享分析记入 shared 桶，避免按 Topic 重复计费。缺失用量保留空值，报表单列未知次数。
- 过滤记录建议保留 30 天，尚未确认前不启用自动清理。未来清理时仅处理对应主题的过滤关系，保留被收藏、反馈或简报引用的数据。
