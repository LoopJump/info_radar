package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"info-radar/internal/delivery"
	"info-radar/internal/model"
	"info-radar/internal/ranking"
	"strings"
	"time"
)

type deliveryFailure struct {
	SourceID string `json:"source_id"`
	URL      string `json:"url"`
	Error    string `json:"error"`
}

type deliverySearchCoverage struct {
	Total  int    `json:"total"`
	Failed int    `json:"failed"`
	Status string `json:"status"`
}

type deliveryCoverage struct {
	TotalSources     int                    `json:"total_sources"`
	SucceededSources int                    `json:"succeeded_sources"`
	FailedSources    int                    `json:"failed_sources"`
	SourcesStatus    string                 `json:"sources_status"`
	Failed           []deliveryFailure      `json:"failed"`
	Search           deliverySearchCoverage `json:"search"`
	AnalysisPending  int                    `json:"analysis_pending"`
	DataCutoff       time.Time              `json:"data_cutoff"`
	Note             string                 `json:"note,omitempty"`
}

type deliveryItem struct {
	ArticleID     string   `json:"article_id"`
	Rank          int      `json:"rank"`
	CitationKey   string   `json:"citation_key"`
	TitleSnapshot string   `json:"title_snapshot"`
	SourceURL     string   `json:"source_url"`
	ScoreSnapshot *float64 `json:"score_snapshot"`
	TopicID       string   `json:"topic_id,omitempty"`
	EventID       string   `json:"event_id,omitempty"`
}

type deliverySnapshot struct {
	Status   string
	Coverage deliveryCoverage
	Body     map[string]any
	Items    []deliveryItem
	Digest   string
}

func (s *deliverySnapshot) seal() {
	cov := s.Coverage
	cov.DataCutoff = time.Time{}
	payload := struct {
		Status   string           `json:"status"`
		Coverage deliveryCoverage `json:"coverage"`
		Body     map[string]any   `json:"body"`
		Items    []deliveryItem   `json:"items"`
	}{s.Status, cov, s.Body, s.Items}
	s.Digest = delivery.Digest(payload)
}

func statusFromCoverage(cov deliveryCoverage) string {
	if cov.FailedSources > 0 || cov.Search.Failed > 0 || cov.AnalysisPending > 0 {
		return "partial"
	}
	return "published"
}

func (w *Worker) deliveryWindow(ctx context.Context, r Run) (time.Time, time.Time, string, error) {
	tz := "Asia/Shanghai"
	interval := 1440
	var scheduled sql.NullTime
	err := w.DB.QueryRowContext(ctx, `SELECT coalesce(s.timezone,'Asia/Shanghai'),coalesce(s.interval_minutes,1440),r.scheduled_at FROM run r LEFT JOIN schedule s ON s.id=r.schedule_id WHERE r.id=$1`, r.ID).Scan(&tz, &interval, &scheduled)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, time.Time{}, "", errors.New("delivery_schedule_lookup_failed")
	}
	loc, loadErr := time.LoadLocation(tz)
	if loadErr != nil {
		loc, tz = time.UTC, "UTC"
	}
	var params struct {
		Range *struct {
			Start time.Time `json:"start"`
			End   time.Time `json:"end"`
		} `json:"range"`
	}
	_ = json.Unmarshal(r.Params, &params)
	var start, end time.Time
	switch {
	case params.Range != nil && !params.Range.Start.IsZero() && !params.Range.End.IsZero():
		start, end = params.Range.Start, params.Range.End
	case scheduled.Valid:
		end = scheduled.Time
		if interval >= 1440 && interval%1440 == 0 {
			days := interval / 1440
			el := end.In(loc)
			start = time.Date(el.Year(), el.Month(), el.Day()-days, el.Hour(), el.Minute(), el.Second(), el.Nanosecond(), loc)
		} else {
			start = end.Add(-time.Duration(interval) * time.Minute)
		}
	default:
		now := time.Now().In(loc)
		start = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		end = start.AddDate(0, 0, 1)
	}
	if !end.After(start) || end.Sub(start) > 366*24*time.Hour {
		return time.Time{}, time.Time{}, "", errors.New("invalid_delivery_window")
	}
	return start, end, tz, nil
}

func (w *Worker) existingEditionID(ctx context.Context, scope, kind string, start, end time.Time) (string, error) {
	var id string
	err := w.DB.QueryRowContext(ctx, `SELECT id::text FROM edition WHERE scope=$1 AND kind=$2 AND window_start=$3 AND window_end=$4`, scope, kind, start, end).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", errors.New("edition_lookup_failed")
	}
	return id, nil
}

func (w *Worker) computeCoverage(ctx context.Context, scope, topicID string, start, end time.Time) (deliveryCoverage, error) {
	cov := deliveryCoverage{
		Failed:        []deliveryFailure{},
		DataCutoff:    time.Now().UTC(),
		SourcesStatus: "not_applicable",
		Search:        deliverySearchCoverage{Status: "not_applicable"},
	}
	var rows *sql.Rows
	var err error
	if topicID != "" {
		rows, err = w.DB.QueryContext(ctx, `SELECT DISTINCT s.id::text,s.canonical_url FROM topic_source ts JOIN source s ON s.id=ts.source_id JOIN topic t ON t.id=ts.topic_id WHERE ts.topic_id=$1 AND ts.enabled AND t.enabled ORDER BY 1`, topicID)
	} else {
		rows, err = w.DB.QueryContext(ctx, `SELECT DISTINCT s.id::text,s.canonical_url FROM topic_source ts JOIN source s ON s.id=ts.source_id JOIN topic t ON t.id=ts.topic_id WHERE ts.enabled AND t.enabled ORDER BY 1`)
	}
	if err != nil {
		return cov, errors.New("coverage_lookup_failed")
	}
	type sourceRow struct{ id, url string }
	sources := []sourceRow{}
	for rows.Next() {
		var s sourceRow
		if err := rows.Scan(&s.id, &s.url); err != nil {
			rows.Close()
			return cov, errors.New("coverage_lookup_failed")
		}
		sources = append(sources, s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return cov, errors.New("coverage_lookup_failed")
	}
	rows.Close()
	cov.TotalSources = len(sources)
	if len(sources) > 0 {
		cov.SourcesStatus = "ok"
	}
	for _, s := range sources {
		var status, errorCode string
		err := w.DB.QueryRowContext(ctx, `SELECT rs.status,coalesce(rs.error_code,'') FROM run_step rs JOIN run r ON r.id=rs.run_id
			WHERE rs.source_id=$1 AND ($2='' OR r.topic_id::text=$2)
			AND ((coalesce(r.scheduled_at,r.created_at)>=$3 AND coalesce(r.scheduled_at,r.created_at)<$4)
			  OR EXISTS(SELECT 1 FROM run pr WHERE pr.id=r.parent_id AND coalesce(pr.scheduled_at,pr.created_at)>=$3 AND coalesce(pr.scheduled_at,pr.created_at)<$4))
			ORDER BY rs.created_at DESC LIMIT 1`, s.id, topicID, start, end).Scan(&status, &errorCode)
		if errors.Is(err, sql.ErrNoRows) {
			var success bool
			if topicID != "" {
				err = w.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_source ts WHERE ts.topic_id=$1 AND ts.source_id=$2 AND ts.last_success_at>=$3 AND ts.last_success_at<$4)`, topicID, s.id, start, end).Scan(&success)
			} else {
				err = w.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_source ts WHERE ts.source_id=$1 AND ts.enabled AND ts.last_success_at>=$2 AND ts.last_success_at<$3)`, s.id, start, end).Scan(&success)
			}
			if err != nil {
				return cov, errors.New("coverage_lookup_failed")
			}
			if success {
				cov.SucceededSources++
			} else {
				cov.FailedSources++
				cov.Failed = append(cov.Failed, deliveryFailure{SourceID: s.id, URL: s.url, Error: "no_success_in_window"})
			}
			continue
		}
		if err != nil {
			return cov, errors.New("coverage_lookup_failed")
		}
		if status == "succeeded" {
			cov.SucceededSources++
		} else {
			cov.FailedSources++
			if errorCode == "" {
				errorCode = "source_status_" + status
			}
			cov.Failed = append(cov.Failed, deliveryFailure{SourceID: s.id, URL: s.url, Error: errorCode})
		}
	}
	if cov.FailedSources > 0 {
		cov.SourcesStatus = "partial"
	}
	var searchTotal, searchFailed int
	err = w.DB.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE r.status IN ('failed','partial')) FROM run r
		WHERE r.kind='search' AND ($1='' OR r.topic_id::text=$1)
		AND ((coalesce(r.scheduled_at,r.created_at)>=$2 AND coalesce(r.scheduled_at,r.created_at)<$3)
		  OR EXISTS(SELECT 1 FROM run pr WHERE pr.id=r.parent_id AND coalesce(pr.scheduled_at,pr.created_at)>=$2 AND coalesce(pr.scheduled_at,pr.created_at)<$3))`, topicID, start, end).Scan(&searchTotal, &searchFailed)
	if err != nil {
		return cov, errors.New("coverage_lookup_failed")
	}
	cov.Search.Total, cov.Search.Failed = searchTotal, searchFailed
	if searchTotal > 0 {
		if searchFailed > 0 {
			cov.Search.Status = "failed"
		} else {
			cov.Search.Status = "ok"
		}
	}
	err = w.DB.QueryRowContext(ctx, `SELECT count(*) FROM topic_article ta JOIN article a ON a.id=ta.article_id
		WHERE ta.visibility='pending' AND a.merged_into IS NULL AND a.first_seen_at>=$1 AND a.first_seen_at<$2 AND ($3='' OR ta.topic_id::text=$3)`, start, end, topicID).Scan(&cov.AnalysisPending)
	if err != nil {
		return cov, errors.New("coverage_lookup_failed")
	}
	switch {
	case cov.FailedSources > 0 && cov.AnalysisPending > 0:
		cov.Note = "部分来源失败且仍有待分析内容，已按时发布当前覆盖状态"
	case cov.FailedSources > 0:
		cov.Note = "部分来源失败，已按时发布当前覆盖状态，恢复后会自动补版"
	case cov.Search.Failed > 0:
		cov.Note = "主动搜索部分失败，已按时发布当前覆盖状态"
	case cov.AnalysisPending > 0:
		cov.Note = "仍有内容待分析，已按时发布当前覆盖状态"
	}
	return cov, nil
}

func (w *Worker) loadDeliveryCandidates(ctx context.Context, scope, kind, topicID string, start, end time.Time, excludeEditionID string) ([]delivery.Candidate, error) {
	args := []any{scope, kind, excludeEditionID, start, end}
	topicFilter := ""
	if topicID != "" {
		args = append(args, topicID)
		topicFilter = fmt.Sprintf("AND ta.topic_id=$%d", len(args))
	}
	query := fmt.Sprintf(`SELECT a.id::text,ta.topic_id::text,t.name,coalesce(a.title_zh,''),a.title_original,coalesce(a.summary_zh,''),a.canonical_url,a.published_at,ta.first_ready_at,ta.origin,
		coalesce(ta.scores,'{}'::jsonb),coalesce(a.analysis,'{}'::jsonb),
		ea.event_id::text,coalesce(e.title,''),coalesce(ea.role,''),coalesce(ea.delta_note,''),
		coalesce((SELECT jsonb_agg(jsonb_build_object('id',s.id,'url',s.canonical_url) ORDER BY s.id) FROM (SELECT DISTINCT s2.id,s2.canonical_url FROM occurrence o JOIN source s2 ON s2.id=o.source_id WHERE o.article_id=a.id) s),'[]'::jsonb)
		FROM topic_article ta
		JOIN topic t ON t.id=ta.topic_id
		JOIN article a ON a.id=ta.article_id
		LEFT JOIN event_article ea ON ea.article_id=a.id
		LEFT JOIN event e ON e.id=ea.event_id
		WHERE ta.visibility='visible' AND a.merged_into IS NULL AND t.enabled %s
		AND ((ta.origin='backfill' AND a.published_at IS NOT NULL AND a.published_at>=$4 AND a.published_at<$5)
		  OR (ta.origin<>'backfill' AND ta.first_ready_at>=$4 AND ta.first_ready_at<$5)
		  OR (ta.origin<>'backfill' AND ta.first_ready_at>=$5 AND EXISTS(
		    SELECT 1 FROM occurrence o JOIN run rr ON rr.id=o.run_id LEFT JOIN run pr ON pr.id=rr.parent_id
		    WHERE o.article_id=a.id AND o.source_id IN (SELECT source_id FROM topic_source WHERE topic_id=ta.topic_id)
		    AND ((coalesce(rr.scheduled_at,rr.created_at)>=$4 AND coalesce(rr.scheduled_at,rr.created_at)<$5)
		      OR (pr.id IS NOT NULL AND coalesce(pr.scheduled_at,pr.created_at)>=$4 AND coalesce(pr.scheduled_at,pr.created_at)<$5)))))
		AND NOT EXISTS (SELECT 1 FROM edition_item ei JOIN edition_version ev ON ev.id=ei.version_id JOIN edition ed ON ed.id=ev.edition_id
		  WHERE ed.scope=$1 AND ed.kind=$2 AND ($3='' OR ed.id::text<>$3) AND ei.article_id=a.id)`, topicFilter)
	rows, err := w.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errors.New("delivery_candidates_failed")
	}
	defer rows.Close()
	out := []delivery.Candidate{}
	for rows.Next() {
		var c delivery.Candidate
		var published sql.NullTime
		var scoresRaw, analysisRaw, sourcesRaw []byte
		var eventID, eventRole sql.NullString
		if err := rows.Scan(&c.ArticleID, &c.TopicID, &c.TopicName, &c.Title, &c.TitleOriginal, &c.Summary, &c.CanonicalURL, &published, &c.FirstReadyAt, &c.Origin, &scoresRaw, &analysisRaw, &eventID, &c.EventTitle, &eventRole, &c.EventDelta, &sourcesRaw); err != nil {
			return nil, errors.New("delivery_candidates_failed")
		}
		if published.Valid {
			t := published.Time
			c.PublishedAt = &t
		}
		c.EventID = eventID.String
		c.EventRole = eventRole.String
		c.Scores = map[string]*float64{}
		_ = json.Unmarshal(scoresRaw, &c.Scores)
		var analysis struct {
			Importance *float64 `json:"importance"`
			Quality    *float64 `json:"quality"`
		}
		_ = json.Unmarshal(analysisRaw, &analysis)
		if v := c.Scores["importance"]; v != nil {
			c.Importance = *v
		} else if analysis.Importance != nil {
			c.Importance = *analysis.Importance
		}
		if v := c.Scores["quality"]; v != nil {
			c.Quality = *v
		} else if analysis.Quality != nil {
			c.Quality = *analysis.Quality
		}
		_ = json.Unmarshal(sourcesRaw, &c.Sources)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.New("delivery_candidates_failed")
	}
	return out, nil
}

func (w *Worker) buildTop10Snapshot(scope string, cands []delivery.Candidate, cov deliveryCoverage) *deliverySnapshot {
	weights := delivery.Top10Weights()
	var selected []delivery.Selected
	if scope == delivery.GlobalScope {
		byTopic := map[string][]delivery.Candidate{}
		for _, c := range cands {
			byTopic[c.TopicID] = append(byTopic[c.TopicID], c)
		}
		selected = delivery.Top10Global(byTopic, weights)
	} else {
		selected = delivery.Top10Topic(cands, weights)
	}
	items := make([]deliveryItem, 0, len(selected))
	for _, s := range selected {
		score := s.Score
		items = append(items, deliveryItem{
			ArticleID: s.Candidate.ArticleID, Rank: s.Rank, CitationKey: s.CitationKey,
			TitleSnapshot: s.Candidate.DisplayTitle(), SourceURL: s.Candidate.CanonicalURL,
			ScoreSnapshot: &score, TopicID: s.Candidate.TopicID, EventID: s.Candidate.EventID,
		})
	}
	body := map[string]any{
		"note":           "按事件去重、来源集中度控制与主题百分位轮转选出",
		"weights":        weights,
		"weight_version": ranking.WeightVersion(weights),
	}
	if cov.Note != "" {
		body["coverage_note"] = cov.Note
	}
	snap := &deliverySnapshot{Status: statusFromCoverage(cov), Coverage: cov, Body: body, Items: items}
	snap.seal()
	return snap
}

func briefGroupKey(c delivery.Candidate) string {
	if c.EventID != "" {
		return c.EventID
	}
	return "article:" + c.ArticleID
}

func (w *Worker) buildBriefSnapshot(ctx context.Context, r Run, scope string, cands []delivery.Candidate, cov deliveryCoverage, start, end time.Time) (*deliverySnapshot, error) {
	weights := delivery.BriefWeights()
	inputs := delivery.BriefInputs(cands, weights, 30)
	type group struct {
		eventID      string
		title        string
		articleIDs   []string
		citationKeys []string
	}
	groups := []*group{}
	groupIdx := map[string]int{}
	for _, s := range inputs {
		key := briefGroupKey(s.Candidate)
		idx, ok := groupIdx[key]
		if !ok {
			title := s.Candidate.EventTitle
			if strings.TrimSpace(title) == "" {
				title = s.Candidate.DisplayTitle()
			}
			groups = append(groups, &group{eventID: s.Candidate.EventID, title: title})
			idx = len(groups) - 1
			groupIdx[key] = idx
		}
		groups[idx].articleIDs = append(groups[idx].articleIDs, s.Candidate.ArticleID)
		groups[idx].citationKeys = append(groups[idx].citationKeys, s.CitationKey)
	}
	items := make([]deliveryItem, 0, len(inputs))
	for _, s := range inputs {
		score := s.Score
		items = append(items, deliveryItem{
			ArticleID: s.Candidate.ArticleID, Rank: s.Rank, CitationKey: s.CitationKey,
			TitleSnapshot: s.Candidate.DisplayTitle(), SourceURL: s.Candidate.CanonicalURL,
			ScoreSnapshot: &score, TopicID: s.Candidate.TopicID, EventID: s.Candidate.EventID,
		})
	}
	eventsBody := make([]any, 0, len(groups))
	for _, g := range groups {
		eventsBody = append(eventsBody, map[string]any{
			"event_id": g.eventID, "title": g.title, "article_ids": g.articleIDs, "citation_keys": g.citationKeys,
		})
	}
	if len(inputs) == 0 {
		body := map[string]any{
			"summary": "本期没有可用内容，仅记录覆盖状态", "claims": []any{}, "events": []any{},
			"coverage_note": cov.Note, "generation_status": "skipped_empty",
		}
		snap := &deliverySnapshot{Status: statusFromCoverage(cov), Coverage: cov, Body: body, Items: items}
		snap.seal()
		return snap, nil
	}
	articlesInput := make([]any, 0, len(inputs))
	for _, s := range inputs {
		summary := s.Candidate.Summary
		runes := []rune(summary)
		if len(runes) > 1200 {
			summary = string(runes[:1200])
		}
		articlesInput = append(articlesInput, map[string]any{
			"id": s.CitationKey, "title": s.Candidate.DisplayTitle(), "summary": summary,
			"role": s.Candidate.EventRole, "event": s.Candidate.EventTitle,
		})
	}
	groupsInput := make([]any, 0, len(groups))
	for _, g := range groups {
		groupsInput = append(groupsInput, map[string]any{
			"event_id": g.eventID, "title": g.title, "article_ids": g.citationKeys,
		})
	}
	input := map[string]any{
		"scope":    scope,
		"window":   map[string]any{"start": start, "end": end},
		"coverage": cov,
		"articles": articlesInput,
		"groups":   groupsInput,
	}
	usageScope := scope
	if scope == delivery.GlobalScope {
		usageScope = "shared"
	}
	raw, callErr := w.Gateway.Call(ctx, r.ID, usageScope, "brief", model.BriefPrompt, input, model.ValidateBrief)
	body := map[string]any{"events": eventsBody, "coverage_note": cov.Note}
	if callErr != nil {
		errText := callErr.Error()
		runes := []rune(errText)
		if len(runes) > 300 {
			errText = string(runes[:300])
		}
		body["summary"] = "简报正文暂未生成，已保留覆盖状态与条目，稍后自动补版"
		body["claims"] = []any{}
		body["generation_status"] = "failed"
		body["generation_error"] = errText
		snap := &deliverySnapshot{Status: "partial", Coverage: cov, Body: body, Items: items}
		snap.seal()
		return snap, callErr
	}
	var brief model.Brief
	if err := json.Unmarshal(raw, &brief); err != nil {
		return nil, errors.New("invalid_brief_output")
	}
	allowed := map[string]string{}
	for _, s := range inputs {
		allowed[s.CitationKey] = s.Candidate.ArticleID
	}
	claims := make([]any, 0, len(brief.Claims))
	rejected := 0
	for _, claim := range brief.Claims {
		realIDs := make([]string, 0, len(claim.ArticleIDs))
		keys := make([]string, 0, len(claim.ArticleIDs))
		valid := true
		for _, key := range claim.ArticleIDs {
			articleID, ok := allowed[key]
			if !ok {
				valid = false
				break
			}
			realIDs = append(realIDs, articleID)
			keys = append(keys, key)
		}
		if !valid || len(realIDs) == 0 {
			rejected++
			continue
		}
		claims = append(claims, map[string]any{"text": claim.Text, "article_ids": realIDs, "citation_keys": keys})
	}
	body["summary"] = brief.Summary
	body["claims"] = claims
	body["rejected_claims"] = rejected
	body["generation_status"] = "succeeded"
	if rejected > 0 {
		body["generation_note"] = "部分结论引用了不存在的编号，已移除"
	}
	snap := &deliverySnapshot{Status: statusFromCoverage(cov), Coverage: cov, Body: body, Items: items}
	snap.seal()
	return snap, nil
}

func bodyClaimTexts(body map[string]any) []string {
	raw, _ := json.Marshal(body["claims"])
	var claims []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &claims)
	out := make([]string, 0, len(claims))
	for _, c := range claims {
		out = append(out, c.Text)
	}
	return out
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func (w *Worker) publishEdition(ctx context.Context, r Run, scope, kind string, start, end time.Time, tz string, snap *deliverySnapshot) (map[string]any, error) {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.New("edition_save_failed")
	}
	defer tx.Rollback()
	if err := Fence(ctx, tx, r); err != nil {
		return nil, err
	}
	var editionID string
	err = tx.QueryRowContext(ctx, `INSERT INTO edition(scope,kind,window_start,window_end,timezone) VALUES($1,$2,$3,$4,$5)
		ON CONFLICT(scope,kind,window_start,window_end) DO UPDATE SET updated_at=now() RETURNING id`, scope, kind, start, end, tz).Scan(&editionID)
	if err != nil {
		return nil, errors.New("edition_save_failed")
	}
	var currentID, currentDigest string
	var currentVersion int
	var currentBodyRaw []byte
	err = tx.QueryRowContext(ctx, `SELECT id::text,version,input_digest,body FROM edition_version WHERE edition_id=$1 AND current FOR UPDATE`, editionID).Scan(&currentID, &currentVersion, &currentDigest, &currentBodyRaw)
	currentExists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("edition_save_failed")
	}
	if currentExists && currentDigest == snap.Digest {
		if _, err := tx.ExecContext(ctx, `UPDATE edition SET updated_at=now() WHERE id=$1`, editionID); err != nil {
			return nil, errors.New("edition_save_failed")
		}
		if err := tx.Commit(); err != nil {
			return nil, errors.New("edition_save_failed")
		}
		return map[string]any{
			"edition_id": editionID, "scope": scope, "kind": kind, "version": currentVersion, "reused": true,
			"status": snap.Status, "coverage": snap.Coverage, "item_count": len(snap.Items),
			"claims_count": len(bodyClaimTexts(snap.Body)), "change_note": "",
			"window_start": start, "window_end": end,
		}, nil
	}
	changeNote := "首次发布"
	if currentExists {
		prevItems := map[string]string{}
		rows, err := tx.QueryContext(ctx, `SELECT article_id::text,title_snapshot FROM edition_item WHERE version_id=$1`, currentID)
		if err != nil {
			return nil, errors.New("edition_save_failed")
		}
		for rows.Next() {
			var id, title string
			if err := rows.Scan(&id, &title); err != nil {
				rows.Close()
				return nil, errors.New("edition_save_failed")
			}
			prevItems[id] = title
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, errors.New("edition_save_failed")
		}
		rows.Close()
		newItems := map[string]string{}
		for _, item := range snap.Items {
			newItems[item.ArticleID] = item.TitleSnapshot
		}
		added, removed := []string{}, []string{}
		for _, item := range snap.Items {
			if _, ok := prevItems[item.ArticleID]; !ok {
				added = append(added, item.TitleSnapshot)
			}
		}
		for id, title := range prevItems {
			if _, ok := newItems[id]; !ok {
				removed = append(removed, title)
			}
		}
		var prevBody map[string]any
		_ = json.Unmarshal(currentBodyRaw, &prevBody)
		prevClaims := bodyClaimTexts(prevBody)
		newClaims := bodyClaimTexts(snap.Body)
		prevSet := map[string]bool{}
		for _, t := range prevClaims {
			prevSet[t] = true
		}
		newSet := map[string]bool{}
		for _, t := range newClaims {
			newSet[t] = true
		}
		addedClaims, removedClaims := 0, 0
		for _, t := range newClaims {
			if !prevSet[t] {
				addedClaims++
			}
		}
		for _, t := range prevClaims {
			if !newSet[t] {
				removedClaims++
			}
		}
		parts := []string{}
		if len(added) > 0 {
			parts = append(parts, "新增 "+strings.Join(added, "、"))
		}
		if len(removed) > 0 {
			parts = append(parts, "移除 "+strings.Join(removed, "、"))
		}
		if addedClaims > 0 || removedClaims > 0 {
			parts = append(parts, fmt.Sprintf("结论 +%d/-%d", addedClaims, removedClaims))
		}
		if len(parts) == 0 {
			if snap.Status != "published" {
				parts = append(parts, "更新状态为 "+snap.Status)
			} else {
				parts = append(parts, "更新覆盖状态")
			}
		}
		changeNote = truncateRunes("补版："+strings.Join(parts, "；"), 500)
	}
	newVersion := currentVersion + 1
	if currentExists {
		if _, err := tx.ExecContext(ctx, `UPDATE edition_version SET current=false WHERE edition_id=$1 AND current`, editionID); err != nil {
			return nil, errors.New("edition_save_failed")
		}
	}
	coverageRaw, _ := json.Marshal(snap.Coverage)
	bodyRaw, _ := json.Marshal(snap.Body)
	var versionID string
	err = tx.QueryRowContext(ctx, `INSERT INTO edition_version(edition_id,version,status,coverage,body,change_note,input_digest,current) VALUES($1,$2,$3,$4,$5,$6,$7,true) RETURNING id`,
		editionID, newVersion, snap.Status, string(coverageRaw), string(bodyRaw), changeNote, snap.Digest).Scan(&versionID)
	if err != nil {
		return nil, errors.New("edition_save_failed")
	}
	for _, item := range snap.Items {
		var topicID, eventID any
		if item.TopicID != "" {
			topicID = item.TopicID
		}
		if item.EventID != "" {
			eventID = item.EventID
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO edition_item(version_id,rank,article_id,citation_key,title_snapshot,source_url,score_snapshot,topic_id,event_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			versionID, item.Rank, item.ArticleID, item.CitationKey, item.TitleSnapshot, item.SourceURL, item.ScoreSnapshot, topicID, eventID); err != nil {
			return nil, errors.New("edition_save_failed")
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE edition SET updated_at=now() WHERE id=$1`, editionID); err != nil {
		return nil, errors.New("edition_save_failed")
	}
	eventPayload, _ := json.Marshal(map[string]any{"edition_id": editionID, "scope": scope, "kind": kind, "version": newVersion, "status": snap.Status})
	if _, err := tx.ExecContext(ctx, `INSERT INTO event_log(type,payload) VALUES('edition.published',$1)`, string(eventPayload)); err != nil {
		return nil, errors.New("edition_save_failed")
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.New("edition_save_failed")
	}
	return map[string]any{
		"edition_id": editionID, "scope": scope, "kind": kind, "version": newVersion, "reused": false,
		"status": snap.Status, "coverage": snap.Coverage, "item_count": len(snap.Items),
		"claims_count": len(bodyClaimTexts(snap.Body)), "change_note": changeNote,
		"window_start": start, "window_end": end,
	}, nil
}

func (w *Worker) deliver(ctx context.Context, r Run, kind string) (any, error) {
	scope := delivery.GlobalScope
	topicID := ""
	if r.Topic != "" {
		scope = "topic/" + r.Topic
		topicID = r.Topic
	}
	start, end, tz, err := w.deliveryWindow(ctx, r)
	if err != nil {
		return nil, err
	}
	existingID, err := w.existingEditionID(ctx, scope, kind, start, end)
	if err != nil {
		return nil, err
	}
	cov, err := w.computeCoverage(ctx, scope, topicID, start, end)
	if err != nil {
		return nil, err
	}
	cands, err := w.loadDeliveryCandidates(ctx, scope, kind, topicID, start, end, existingID)
	if err != nil {
		return nil, err
	}
	var snap *deliverySnapshot
	var genErr error
	switch kind {
	case delivery.KindTop10:
		snap = w.buildTop10Snapshot(scope, cands, cov)
	case delivery.KindBrief:
		snap, genErr = w.buildBriefSnapshot(ctx, r, scope, cands, cov, start, end)
	default:
		return nil, errors.New("unsupported_delivery_kind")
	}
	result, err := w.publishEdition(ctx, r, scope, kind, start, end, tz, snap)
	if err != nil {
		return nil, err
	}
	if genErr != nil {
		return result, genErr
	}
	return result, nil
}
