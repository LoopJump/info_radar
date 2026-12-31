package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"info-radar/internal/store"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s *Server) home(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	tz := "Asia/Shanghai"
	_ = s.DB.QueryRowContext(ctx, `SELECT timezone FROM schedule WHERE scope='global' AND kind='top10' LIMIT 1`).Scan(&tz)
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc, tz = time.UTC, "UTC"
	}
	now := time.Now()
	local := now.In(loc)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	end := start.AddDate(0, 0, 1)
	var newArticles, unseenArticles int
	err = s.DB.QueryRowContext(ctx, `SELECT count(DISTINCT a.id) FROM article a JOIN topic_article ta ON ta.article_id=a.id JOIN topic t ON t.id=ta.topic_id
		WHERE a.merged_into IS NULL AND ta.visibility='visible' AND t.enabled
		AND ((ta.origin='backfill' AND a.published_at IS NOT NULL AND a.published_at>=$1 AND a.published_at<$2)
		  OR (ta.origin<>'backfill' AND ta.first_ready_at>=$1 AND ta.first_ready_at<$2))`, start, end).Scan(&newArticles)
	if err != nil {
		return err
	}
	err = s.DB.QueryRowContext(ctx, `SELECT count(DISTINCT a.id) FROM article a JOIN topic_article ta ON ta.article_id=a.id JOIN topic t ON t.id=ta.topic_id LEFT JOIN reading_state rs ON rs.article_id=a.id
		WHERE a.merged_into IS NULL AND ta.visibility='visible' AND t.enabled AND coalesce(rs.state,'unseen')='unseen'`).Scan(&unseenArticles)
	if err != nil {
		return err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT t.id::text,t.name,t.description,t.enabled,
		(SELECT count(DISTINCT a.id) FROM topic_article ta JOIN article a ON a.id=ta.article_id WHERE ta.topic_id=t.id AND ta.visibility='visible' AND a.merged_into IS NULL AND ((ta.origin='backfill' AND a.published_at IS NOT NULL AND a.published_at>=$1 AND a.published_at<$2) OR (ta.origin<>'backfill' AND ta.first_ready_at>=$1 AND ta.first_ready_at<$2))) AS today_new,
		(SELECT count(*) FROM topic_article ta JOIN article a ON a.id=ta.article_id LEFT JOIN reading_state rs ON rs.article_id=a.id WHERE ta.topic_id=t.id AND ta.visibility='visible' AND a.merged_into IS NULL AND coalesce(rs.state,'unseen')='unseen') AS unseen,
		(SELECT count(*) FROM topic_article ta JOIN article a ON a.id=ta.article_id WHERE ta.topic_id=t.id AND ta.visibility='visible' AND a.merged_into IS NULL) AS visible_total,
		(SELECT count(*) FROM topic_article ta WHERE ta.topic_id=t.id AND ta.visibility='pending') AS pending_count,
		(SELECT count(*) FROM topic_article ta WHERE ta.topic_id=t.id AND ta.visibility='filtered') AS filtered_count
		FROM topic t ORDER BY t.created_at,t.id`, start, end)
	if err != nil {
		return err
	}
	topics := []any{}
	type topicRow struct {
		id, name, description string
		enabled               bool
		todayNew, unseen      int
		visibleTotal, pending int
		filtered              int
	}
	list := []topicRow{}
	for rows.Next() {
		var t topicRow
		if err := rows.Scan(&t.id, &t.name, &t.description, &t.enabled, &t.todayNew, &t.unseen, &t.visibleTotal, &t.pending, &t.filtered); err != nil {
			rows.Close()
			return err
		}
		list = append(list, t)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, t := range list {
		cov, err := s.collectionCoverage(ctx, t.id, start, end)
		if err != nil {
			return err
		}
		topics = append(topics, map[string]any{
			"id": t.id, "name": t.name, "description": t.description, "enabled": t.enabled,
			"today_new": t.todayNew, "unseen": t.unseen, "visible_total": t.visibleTotal,
			"pending_count": t.pending, "filtered_count": t.filtered, "coverage": cov,
		})
	}
	globalCov, err := s.collectionCoverage(ctx, "", start, end)
	if err != nil {
		return err
	}
	var top10, brief any
	if data, err := s.latestEdition(ctx, "global", "top10"); err == nil {
		top10 = data
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if data, err := s.latestEdition(ctx, "global", "brief"); err == nil {
		brief = data
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	write(w, 200, map[string]any{
		"as_of": time.Now().UTC(),
		"today": map[string]any{
			"start": start, "end": end, "timezone": tz,
			"new_articles": newArticles, "unseen_articles": unseenArticles, "topics": len(list),
		},
		"topics": topics, "top10": top10, "brief": brief, "coverage": globalCov,
	})
	return nil
}

func (s *Server) collectionCoverage(ctx context.Context, topicID string, start, end time.Time) (map[string]any, error) {
	var rows *sql.Rows
	var err error
	if topicID != "" {
		rows, err = s.DB.QueryContext(ctx, `SELECT DISTINCT s.id::text,s.canonical_url FROM topic_source ts JOIN source s ON s.id=ts.source_id JOIN topic t ON t.id=ts.topic_id WHERE ts.topic_id=$1 AND ts.enabled AND t.enabled ORDER BY 1`, topicID)
	} else {
		rows, err = s.DB.QueryContext(ctx, `SELECT DISTINCT s.id::text,s.canonical_url FROM topic_source ts JOIN source s ON s.id=ts.source_id JOIN topic t ON t.id=ts.topic_id WHERE ts.enabled AND t.enabled ORDER BY 1`)
	}
	if err != nil {
		return nil, err
	}
	type sourceRow struct{ id, url string }
	sources := []sourceRow{}
	for rows.Next() {
		var s sourceRow
		if err := rows.Scan(&s.id, &s.url); err != nil {
			rows.Close()
			return nil, err
		}
		sources = append(sources, s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	failed := []map[string]any{}
	succeeded := 0
	for _, src := range sources {
		var status, errorCode string
		err := s.DB.QueryRowContext(ctx, `SELECT rs.status,coalesce(rs.error_code,'') FROM run_step rs JOIN run r ON r.id=rs.run_id
			WHERE rs.source_id=$1 AND ($2='' OR r.topic_id::text=$2)
			AND ((coalesce(r.scheduled_at,r.created_at)>=$3 AND coalesce(r.scheduled_at,r.created_at)<$4)
			  OR EXISTS(SELECT 1 FROM run pr WHERE pr.id=r.parent_id AND coalesce(pr.scheduled_at,pr.created_at)>=$3 AND coalesce(pr.scheduled_at,pr.created_at)<$4))
			ORDER BY rs.created_at DESC LIMIT 1`, src.id, topicID, start, end).Scan(&status, &errorCode)
		if errors.Is(err, sql.ErrNoRows) {
			var success bool
			if topicID != "" {
				err = s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_source ts WHERE ts.topic_id=$1 AND ts.source_id=$2 AND ts.last_success_at>=$3 AND ts.last_success_at<$4)`, topicID, src.id, start, end).Scan(&success)
			} else {
				err = s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_source ts WHERE ts.source_id=$1 AND ts.enabled AND ts.last_success_at>=$2 AND ts.last_success_at<$3)`, src.id, start, end).Scan(&success)
			}
			if err != nil {
				return nil, err
			}
			if success {
				succeeded++
			} else {
				failed = append(failed, map[string]any{"source_id": src.id, "url": src.url, "error": "no_success_in_window"})
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if status == "succeeded" {
			succeeded++
		} else {
			if errorCode == "" {
				errorCode = "source_status_" + status
			}
			failed = append(failed, map[string]any{"source_id": src.id, "url": src.url, "error": errorCode})
		}
	}
	var searchTotal, searchFailed int
	err = s.DB.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE r.status IN ('failed','partial')) FROM run r
		WHERE r.kind='search' AND ($1='' OR r.topic_id::text=$1)
		AND ((coalesce(r.scheduled_at,r.created_at)>=$2 AND coalesce(r.scheduled_at,r.created_at)<$3)
		  OR EXISTS(SELECT 1 FROM run pr WHERE pr.id=r.parent_id AND coalesce(pr.scheduled_at,pr.created_at)>=$2 AND coalesce(pr.scheduled_at,pr.created_at)<$3))`, topicID, start, end).Scan(&searchTotal, &searchFailed)
	if err != nil {
		return nil, err
	}
	var pending int
	err = s.DB.QueryRowContext(ctx, `SELECT count(*) FROM topic_article ta JOIN article a ON a.id=ta.article_id
		WHERE ta.visibility='pending' AND a.merged_into IS NULL AND a.first_seen_at>=$1 AND a.first_seen_at<$2 AND ($3='' OR ta.topic_id::text=$3)`, start, end, topicID).Scan(&pending)
	if err != nil {
		return nil, err
	}
	status := "ok"
	if len(sources) == 0 {
		status = "not_applicable"
	} else if len(failed) > 0 || searchFailed > 0 || pending > 0 {
		status = "partial"
	} else if succeeded < len(sources) {
		status = "pending"
	}
	searchStatus := "not_applicable"
	if searchTotal > 0 {
		if searchFailed > 0 {
			searchStatus = "failed"
		} else {
			searchStatus = "ok"
		}
	}
	return map[string]any{
		"total_sources": len(sources), "succeeded_sources": succeeded, "failed_sources": len(failed),
		"failed": failed, "sources_status": status,
		"search":           map[string]any{"total": searchTotal, "failed": searchFailed, "status": searchStatus},
		"analysis_pending": pending,
	}, nil
}

func (s *Server) listEditions(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	scope := q.Get("scope")
	topic := q.Get("topic_id")
	if topic != "" {
		if !validID(topic) {
			return fail(422, "主题 ID 无效")
		}
		scope = "topic/" + topic
	}
	if scope == "" {
		scope = "global"
	}
	if scope != "global" {
		if !strings.HasPrefix(scope, "topic/") || !validID(strings.TrimPrefix(scope, "topic/")) {
			return fail(422, "scope 无效")
		}
	}
	kind := q.Get("kind")
	if kind != "" && kind != "top10" && kind != "brief" {
		return fail(422, "交付类型无效")
	}
	limit, err := intQuery(r, "limit", 20, 100)
	if err != nil {
		return err
	}
	items, err := store.List(r.Context(), s.DB, `SELECT row_to_json(x) FROM (
		SELECT e.id,e.scope,e.kind,e.window_start,e.window_end,e.timezone,e.created_at,e.updated_at,
			ev.version AS current_version,ev.status,ev.coverage,ev.change_note,ev.input_digest,ev.created_at AS version_created_at,
			ev.body->>'summary' AS summary,
			(SELECT count(*) FROM edition_version v2 WHERE v2.edition_id=e.id) AS versions_count,
			(SELECT count(*) FROM edition_item i WHERE i.version_id=ev.id) AS item_count,
			jsonb_array_length(coalesce(ev.body->'claims','[]'::jsonb)) AS claim_count
		FROM edition e JOIN edition_version ev ON ev.edition_id=e.id AND ev.current
		WHERE e.scope=$1 AND ($2='' OR e.kind=$2)
		ORDER BY e.window_end DESC,e.created_at DESC LIMIT $3
	) x`, scope, kind, limit)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"items": items, "next_cursor": nil, "as_of": time.Now().UTC()})
	return nil
}

func (s *Server) listEditionVersions(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "交付 ID 无效")
	}
	var edition []byte
	if err := s.DB.QueryRowContext(r.Context(), `SELECT row_to_json(x) FROM (SELECT id,scope,kind,window_start,window_end,timezone,created_at,updated_at FROM edition WHERE id=$1) x`, id).Scan(&edition); err != nil {
		return err
	}
	items, err := store.List(r.Context(), s.DB, `SELECT row_to_json(x) FROM (
		SELECT ev.id,ev.version,ev.status,ev.coverage,ev.change_note,ev.input_digest,ev.current,ev.created_at,
			ev.body->>'summary' AS summary,
			(SELECT count(*) FROM edition_item i WHERE i.version_id=ev.id) AS item_count,
			jsonb_array_length(coalesce(ev.body->'claims','[]'::jsonb)) AS claim_count
		FROM edition_version ev WHERE ev.edition_id=$1 ORDER BY ev.version DESC
	) x`, id)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"edition": json.RawMessage(edition), "items": items, "next_cursor": nil, "as_of": time.Now().UTC()})
	return nil
}

func (s *Server) getEditionVersion(w http.ResponseWriter, r *http.Request, id, versionStr string) error {
	if !validID(id) {
		return fail(422, "交付 ID 无效")
	}
	version, err := strconv.Atoi(versionStr)
	if err != nil || version < 1 {
		return fail(422, "版本号无效")
	}
	var edition []byte
	if err := s.DB.QueryRowContext(r.Context(), `SELECT row_to_json(x) FROM (SELECT id,scope,kind,window_start,window_end,timezone,created_at,updated_at FROM edition WHERE id=$1) x`, id).Scan(&edition); err != nil {
		return err
	}
	var versionJSON []byte
	if err := s.DB.QueryRowContext(r.Context(), `SELECT row_to_json(x) FROM (SELECT id,edition_id,version,status,coverage,body,change_note,input_digest,current,created_at FROM edition_version WHERE edition_id=$1 AND version=$2) x`, id, version).Scan(&versionJSON); err != nil {
		return err
	}
	items, err := store.List(r.Context(), s.DB, `SELECT row_to_json(x) FROM (
		SELECT i.rank,i.article_id,i.citation_key,i.title_snapshot,i.source_url,i.score_snapshot,i.topic_id,i.event_id,
			a.title_zh AS current_title_zh,a.title_original AS current_title_original,a.canonical_url AS current_url,a.merged_into AS merged_into
		FROM edition_item i JOIN article a ON a.id=i.article_id WHERE i.version_id=(SELECT id FROM edition_version WHERE edition_id=$1 AND version=$2)
		ORDER BY i.rank
	) x`, id, version)
	if err != nil {
		return err
	}
	diff, err := s.editionDiff(r.Context(), id, version, items)
	if err != nil {
		return err
	}
	var versionsCount int
	if err := s.DB.QueryRowContext(r.Context(), `SELECT count(*) FROM edition_version WHERE edition_id=$1`, id).Scan(&versionsCount); err != nil {
		return err
	}
	write(w, 200, map[string]any{
		"edition": json.RawMessage(edition), "version": json.RawMessage(versionJSON),
		"items": items, "diff": diff, "versions_count": versionsCount, "as_of": time.Now().UTC(),
	})
	return nil
}

func claimTextsFromBodyRaw(raw []byte) []string {
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	claimsRaw, _ := json.Marshal(body["claims"])
	var claims []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(claimsRaw, &claims)
	out := make([]string, 0, len(claims))
	for _, c := range claims {
		out = append(out, c.Text)
	}
	return out
}

func (s *Server) editionDiff(ctx context.Context, editionID string, version int, items []json.RawMessage) (map[string]any, error) {
	diff := map[string]any{
		"from_version": nil, "added_items": []any{}, "removed_items": []any{},
		"added_claims": []string{}, "removed_claims": []string{},
	}
	if version <= 1 {
		return diff, nil
	}
	var prevBodyRaw []byte
	err := s.DB.QueryRowContext(ctx, `SELECT body FROM edition_version WHERE edition_id=$1 AND version=$2`, editionID, version-1).Scan(&prevBodyRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return diff, nil
	}
	if err != nil {
		return nil, err
	}
	prevItems, err := store.List(ctx, s.DB, `SELECT row_to_json(x) FROM (
		SELECT i.article_id,i.title_snapshot,i.citation_key FROM edition_item i
		WHERE i.version_id=(SELECT id FROM edition_version WHERE edition_id=$1 AND version=$2) ORDER BY i.rank
	) x`, editionID, version-1)
	if err != nil {
		return nil, err
	}
	prevSet := map[string]map[string]any{}
	for _, raw := range prevItems {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		prevSet[m["article_id"].(string)] = m
	}
	newSet := map[string]map[string]any{}
	for _, raw := range items {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		newSet[m["article_id"].(string)] = m
	}
	added := []any{}
	removed := []any{}
	for _, raw := range items {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if _, ok := prevSet[m["article_id"].(string)]; !ok {
			added = append(added, map[string]any{"article_id": m["article_id"], "title_snapshot": m["title_snapshot"], "citation_key": m["citation_key"]})
		}
	}
	for _, raw := range prevItems {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if _, ok := newSet[m["article_id"].(string)]; !ok {
			removed = append(removed, map[string]any{"article_id": m["article_id"], "title_snapshot": m["title_snapshot"], "citation_key": m["citation_key"]})
		}
	}
	var curBodyRaw []byte
	if err := s.DB.QueryRowContext(ctx, `SELECT body FROM edition_version WHERE edition_id=$1 AND version=$2`, editionID, version).Scan(&curBodyRaw); err != nil {
		return nil, err
	}
	prevClaims := claimTextsFromBodyRaw(prevBodyRaw)
	curClaims := claimTextsFromBodyRaw(curBodyRaw)
	prevClaimSet := map[string]bool{}
	for _, t := range prevClaims {
		prevClaimSet[t] = true
	}
	curClaimSet := map[string]bool{}
	for _, t := range curClaims {
		curClaimSet[t] = true
	}
	addedClaims, removedClaims := []string{}, []string{}
	for _, t := range curClaims {
		if !prevClaimSet[t] {
			addedClaims = append(addedClaims, t)
		}
	}
	for _, t := range prevClaims {
		if !curClaimSet[t] {
			removedClaims = append(removedClaims, t)
		}
	}
	diff["from_version"] = version - 1
	diff["added_items"] = added
	diff["removed_items"] = removed
	diff["added_claims"] = addedClaims
	diff["removed_claims"] = removedClaims
	return diff, nil
}

func (s *Server) latestEdition(ctx context.Context, scope, kind string) (map[string]any, error) {
	var id string
	var version int
	err := s.DB.QueryRowContext(ctx, `SELECT e.id::text,ev.version FROM edition e JOIN edition_version ev ON ev.edition_id=e.id AND ev.current
		WHERE e.scope=$1 AND e.kind=$2 ORDER BY e.window_end DESC,e.created_at DESC LIMIT 1`, scope, kind).Scan(&id, &version)
	if err != nil {
		return nil, err
	}
	return s.editionDetail(ctx, id, version)
}

func (s *Server) editionDetail(ctx context.Context, id string, version int) (map[string]any, error) {
	var edition []byte
	if err := s.DB.QueryRowContext(ctx, `SELECT row_to_json(x) FROM (SELECT id,scope,kind,window_start,window_end,timezone,created_at,updated_at FROM edition WHERE id=$1) x`, id).Scan(&edition); err != nil {
		return nil, err
	}
	var versionJSON []byte
	if err := s.DB.QueryRowContext(ctx, `SELECT row_to_json(x) FROM (SELECT id,edition_id,version,status,coverage,body,change_note,input_digest,current,created_at FROM edition_version WHERE edition_id=$1 AND version=$2) x`, id, version).Scan(&versionJSON); err != nil {
		return nil, err
	}
	items, err := store.List(ctx, s.DB, `SELECT row_to_json(x) FROM (
		SELECT i.rank,i.article_id,i.citation_key,i.title_snapshot,i.source_url,i.score_snapshot,i.topic_id,i.event_id,
			a.title_zh AS current_title_zh,a.title_original AS current_title_original,a.canonical_url AS current_url,a.merged_into AS merged_into
		FROM edition_item i JOIN article a ON a.id=i.article_id WHERE i.version_id=(SELECT id FROM edition_version WHERE edition_id=$1 AND version=$2)
		ORDER BY i.rank
	) x`, id, version)
	if err != nil {
		return nil, err
	}
	diff, err := s.editionDiff(ctx, id, version, items)
	if err != nil {
		return nil, err
	}
	var versionsCount int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM edition_version WHERE edition_id=$1`, id).Scan(&versionsCount); err != nil {
		return nil, err
	}
	var ed, ver map[string]any
	_ = json.Unmarshal(edition, &ed)
	_ = json.Unmarshal(versionJSON, &ver)
	return map[string]any{"edition": ed, "version": ver, "items": items, "diff": diff, "versions_count": versionsCount}, nil
}
