package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"info-radar/internal/model"
	"info-radar/internal/personal"
	"sort"
	"strings"
	"unicode"
)

type eventOutcome struct {
	EventID     string
	Role        string
	Delta       string
	Novelty     *float64
	CanonicalID string
}

func titleTokens(s string) map[string]struct{} {
	out := map[string]struct{}{}
	s = strings.ToLower(s)
	word := []rune{}
	cjk := []rune{}
	flushWord := func() {
		if len(word) >= 2 {
			out[string(word)] = struct{}{}
		}
		word = word[:0]
	}
	flushCJK := func() {
		if len(cjk) == 1 {
			out[string(cjk)] = struct{}{}
		} else if len(cjk) >= 2 {
			for i := 0; i+1 < len(cjk); i++ {
				out[string(cjk[i:i+2])] = struct{}{}
			}
		}
		cjk = cjk[:0]
	}
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushCJK()
			word = append(word, r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return out
}

func jaccard(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if _, ok := b[k]; ok {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func floatPtr(v float64) *float64 { return &v }

func (w *Worker) associateEvent(ctx context.Context, r Run, articleID string, analysis model.Analysis) (eventOutcome, error) {
	var out eventOutcome
	var existingEvent, existingRole, delta string
	var novelty sql.NullFloat64
	var merged sql.NullString
	err := w.DB.QueryRowContext(ctx, `SELECT ea.event_id::text,ea.role,ea.delta_note,ea.novelty,a.merged_into::text FROM event_article ea JOIN article a ON a.id=ea.article_id WHERE ea.article_id=$1`, articleID).Scan(&existingEvent, &existingRole, &delta, &novelty, &merged)
	if err == nil {
		out = eventOutcome{EventID: existingEvent, Role: existingRole, Delta: delta}
		if novelty.Valid {
			out.Novelty = floatPtr(novelty.Float64)
		}
		if existingRole == "duplicate" {
			if merged.Valid {
				out.CanonicalID = merged.String
			} else {
				var canonical string
				if e := w.DB.QueryRowContext(ctx, `SELECT article_id::text FROM event_article WHERE event_id=$1 AND role<>'duplicate' ORDER BY created_at LIMIT 1`, existingEvent).Scan(&canonical); e == nil {
					out.CanonicalID = canonical
				}
			}
		}
		return out, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	var titleOriginal, titleZh, summary string
	if err := w.DB.QueryRowContext(ctx, `SELECT title_original,coalesce(title_zh,''),coalesce(summary_zh,'') FROM article WHERE id=$1`, articleID).Scan(&titleOriginal, &titleZh, &summary); err != nil {
		return out, err
	}
	newTitle := strings.TrimSpace(analysis.Title)
	if newTitle == "" {
		newTitle = titleZh
	}
	if newTitle == "" {
		newTitle = titleOriginal
	}
	if strings.TrimSpace(summary) == "" {
		summary = analysis.Summary
	}
	rows, err := w.DB.QueryContext(ctx, `SELECT a.id::text,a.title_original,coalesce(a.title_zh,''),coalesce(a.summary_zh,'') FROM article a WHERE a.id<>$1 AND a.merged_into IS NULL AND a.analysis IS NOT NULL AND a.first_seen_at > now()-interval '7 days' ORDER BY a.first_seen_at DESC LIMIT 200`, articleID)
	if err != nil {
		return out, err
	}
	type candidate struct {
		ID      string
		Title   string
		Summary string
		Score   float64
		Tokens  map[string]struct{}
	}
	newTokens := titleTokens(titleOriginal + " " + titleZh)
	candidates := []candidate{}
	for rows.Next() {
		var id, orig, zh, sum string
		if err := rows.Scan(&id, &orig, &zh, &sum); err != nil {
			rows.Close()
			return out, err
		}
		score := jaccard(newTokens, titleTokens(orig+" "+zh))
		if score > 0 {
			candidates = append(candidates, candidate{ID: id, Title: orig + " " + zh, Summary: sum, Score: score})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	rows.Close()
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Score == candidates[j].Score {
			return candidates[i].ID < candidates[j].ID
		}
		return candidates[i].Score > candidates[j].Score
	})
	if len(candidates) > 5 {
		candidates = candidates[:5]
	}
	if len(candidates) == 0 {
		return w.createEvent(ctx, r, articleID, newTitle, summary, "primary", "", floatPtr(90))
	}
	allowed := map[string]bool{}
	candidateInput := []any{}
	for _, c := range candidates {
		allowed[c.ID] = true
		candidateInput = append(candidateInput, map[string]any{"id": c.ID, "title": c.Title, "summary": c.Summary})
	}
	raw, compareErr := w.Gateway.Call(ctx, r.ID, "shared", "event_compare", model.EventPrompt, map[string]any{
		"new":        map[string]any{"title": newTitle, "summary": summary, "labels": analysis.Labels},
		"candidates": candidateInput,
	}, func(raw json.RawMessage) error { return model.ValidateEvent(raw, allowed) })
	if compareErr != nil {
		return w.createEvent(ctx, r, articleID, newTitle, summary, "primary", "", nil)
	}
	var comparison model.EventComparison
	if json.Unmarshal(raw, &comparison) != nil {
		return w.createEvent(ctx, r, articleID, newTitle, summary, "primary", "", nil)
	}
	if comparison.Relation == "independent" && comparison.CandidateID == "" {
		return w.createEvent(ctx, r, articleID, newTitle, summary, "primary", comparison.Delta, floatPtr(90))
	}
	var canonicalTitle, canonicalSummary string
	for _, c := range candidates {
		if c.ID == comparison.CandidateID {
			canonicalTitle, canonicalSummary = c.Title, c.Summary
			break
		}
	}
	eventID, err := w.ensureEventForArticle(ctx, r, comparison.CandidateID, canonicalTitle, canonicalSummary)
	if err != nil {
		return out, err
	}
	noveltyValue := 75.0
	switch comparison.Relation {
	case "duplicate":
		noveltyValue = 10
	case "related", "independent":
		noveltyValue = 75
	}
	nov := floatPtr(noveltyValue)
	if _, err := w.DB.ExecContext(ctx, `INSERT INTO event_article(event_id,article_id,role,delta_note,novelty) VALUES($1,$2,$3,$4,$5) ON CONFLICT(article_id) DO NOTHING`, eventID, articleID, comparison.Relation, comparison.Delta, *nov); err != nil {
		return out, err
	}
	out = eventOutcome{EventID: eventID, Role: comparison.Relation, Delta: comparison.Delta, Novelty: nov}
	if comparison.Relation == "duplicate" {
		out.CanonicalID = comparison.CandidateID
	}
	return out, nil
}

func (w *Worker) createEvent(ctx context.Context, r Run, articleID, title, summary, role, delta string, novelty *float64) (eventOutcome, error) {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return eventOutcome{}, err
	}
	defer tx.Rollback()
	if err := Fence(ctx, tx, r); err != nil {
		return eventOutcome{}, err
	}
	var eventID string
	if err := tx.QueryRowContext(ctx, `INSERT INTO event(title,summary) VALUES($1,$2) RETURNING id::text`, title, summary).Scan(&eventID); err != nil {
		return eventOutcome{}, err
	}
	var nov any
	if novelty != nil {
		nov = *novelty
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO event_article(event_id,article_id,role,delta_note,novelty) VALUES($1,$2,$3,$4,$5) ON CONFLICT(article_id) DO NOTHING`, eventID, articleID, role, delta, nov); err != nil {
		return eventOutcome{}, err
	}
	if err := tx.Commit(); err != nil {
		return eventOutcome{}, err
	}
	return eventOutcome{EventID: eventID, Role: role, Delta: delta, Novelty: novelty}, nil
}

func (w *Worker) ensureEventForArticle(ctx context.Context, r Run, articleID, title, summary string) (string, error) {
	var eventID string
	err := w.DB.QueryRowContext(ctx, `SELECT event_id::text FROM event_article WHERE article_id=$1`, articleID).Scan(&eventID)
	if err == nil {
		return eventID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if title == "" {
		_ = w.DB.QueryRowContext(ctx, `SELECT title_original FROM article WHERE id=$1`, articleID).Scan(&title)
	}
	out, err := w.createEvent(ctx, r, articleID, title, summary, "primary", "", floatPtr(90))
	if err != nil {
		return "", err
	}
	return out.EventID, nil
}

func (w *Worker) mergeDuplicate(ctx context.Context, r Run, duplicateID, canonicalID string) error {
	if duplicateID == canonicalID || canonicalID == "" {
		return nil
	}
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := Fence(ctx, tx, r); err != nil {
		return err
	}
	var already sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT merged_into::text FROM article WHERE id=$1 FOR UPDATE`, duplicateID).Scan(&already); err != nil {
		return err
	}
	if already.Valid {
		return tx.Commit()
	}
	var canonicalMerged sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT merged_into::text FROM article WHERE id=$1`, canonicalID).Scan(&canonicalMerged); err != nil {
		return err
	}
	if canonicalMerged.Valid {
		canonicalID = canonicalMerged.String
	}
	topicRows, err := tx.QueryContext(ctx, `SELECT DISTINCT topic_id::text FROM topic_article WHERE article_id=$1`, duplicateID)
	if err != nil {
		return err
	}
	topics := []string{}
	for topicRows.Next() {
		var id string
		if err := topicRows.Scan(&id); err != nil {
			topicRows.Close()
			return err
		}
		topics = append(topics, id)
	}
	if err := topicRows.Err(); err != nil {
		topicRows.Close()
		return err
	}
	topicRows.Close()
	if _, err := tx.ExecContext(ctx, `UPDATE occurrence SET article_id=$2 WHERE article_id=$1`, duplicateID, canonicalID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO topic_article(topic_id,article_id,first_ready_at,origin,rank_score,explanation,visibility,filter_reason,scores,score_version,score_detail,exploration) SELECT topic_id,$2,first_ready_at,origin,rank_score,explanation,visibility,filter_reason,scores,score_version,score_detail,exploration FROM topic_article WHERE article_id=$1 ON CONFLICT(topic_id,article_id) DO NOTHING`, duplicateID, canonicalID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM topic_article WHERE article_id=$1`, duplicateID); err != nil {
		return err
	}
	var canonicalNovelty sql.NullFloat64
	if err := tx.QueryRowContext(ctx, `SELECT novelty FROM event_article WHERE article_id=$1`, canonicalID).Scan(&canonicalNovelty); err == nil && canonicalNovelty.Valid {
		for _, topicID := range topics {
			if _, err := tx.ExecContext(ctx, `UPDATE topic_article SET scores=jsonb_set(coalesce(scores,'{}'::jsonb),'{novelty}',to_jsonb($3::numeric)) WHERE topic_id=$1 AND article_id=$2`, topicID, canonicalID, canonicalNovelty.Float64); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE article SET merged_into=$2 WHERE id=$1`, duplicateID, canonicalID); err != nil {
		return err
	}
	for _, topicID := range topics {
		if err := personal.RescoreTopic(ctx, tx, topicID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
