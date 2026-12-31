package personal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"info-radar/internal/ranking"
	"math"
	"strings"
	"time"
)

type DBTX interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

const (
	GlobalScope  = "global"
	KindExplicit = "explicit"
	KindLearned  = "learned"
)

var (
	ErrConflict = errors.New("preference_revision_conflict")
	ErrNotFound = errors.New("preference_version_not_found")
)

func TopicScope(topicID string) string { return "topic/" + topicID }
func Scope(topicID string) string {
	if strings.TrimSpace(topicID) == "" {
		return GlobalScope
	}
	return TopicScope(topicID)
}
func validScope(s string) bool {
	return s == GlobalScope || (strings.HasPrefix(s, "topic/") && len(s) > len("topic/"))
}

type Values struct {
	Tags    map[string]float64 `json:"tags"`
	Types   map[string]float64 `json:"types"`
	Depths  map[string]float64 `json:"depths"`
	Sources map[string]float64 `json:"sources"`
}

func (v Values) normalized() Values {
	out := Values{Tags: map[string]float64{}, Types: map[string]float64{}, Depths: map[string]float64{}, Sources: map[string]float64{}}
	copyGroup := func(dst map[string]float64, src map[string]float64) {
		for k, val := range src {
			key := strings.ToLower(strings.TrimSpace(k))
			if key != "" {
				dst[key] = val
			}
		}
	}
	copyGroup(out.Tags, v.Tags)
	copyGroup(out.Types, v.Types)
	copyGroup(out.Depths, v.Depths)
	for k, val := range v.Sources {
		key := strings.TrimSpace(k)
		if key != "" {
			out.Sources[key] = val
		}
	}
	return out
}

func (v Values) group(name string) map[string]float64 {
	switch name {
	case "tags":
		return v.Tags
	case "types":
		return v.Types
	case "depths":
		return v.Depths
	case "sources":
		return v.Sources
	}
	return nil
}

func (v Values) Ranking() map[string]map[string]float64 {
	v = v.normalized()
	return map[string]map[string]float64{"tags": v.Tags, "types": v.Types, "depths": v.Depths, "sources": v.Sources}
}

func ValidateValues(v Values) error {
	check := func(m map[string]float64, max int) error {
		if len(m) > max {
			return errors.New("too_many_preference_items")
		}
		for k, val := range m {
			if strings.TrimSpace(k) == "" || len([]rune(k)) > 200 || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || val > 100 {
				return errors.New("invalid_preference_value")
			}
		}
		return nil
	}
	if err := check(v.Tags, 200); err != nil {
		return err
	}
	if err := check(v.Types, 50); err != nil {
		return err
	}
	if err := check(v.Depths, 20); err != nil {
		return err
	}
	return check(v.Sources, 200)
}

type Version struct {
	ID            string    `json:"id"`
	Scope         string    `json:"scope"`
	Kind          string    `json:"kind"`
	Version       int       `json:"version"`
	Values        Values    `json:"values"`
	EvidenceRefs  []string  `json:"evidence_refs"`
	InputCutoff   time.Time `json:"input_cutoff"`
	ConfigVersion string    `json:"config_version"`
	Active        bool      `json:"active"`
	CreatedAt     time.Time `json:"created_at"`
}

func scanVersion(row interface{ Scan(...any) error }) (Version, error) {
	var v Version
	var values, evidence []byte
	if err := row.Scan(&v.ID, &v.Scope, &v.Kind, &v.Version, &values, &evidence, &v.InputCutoff, &v.ConfigVersion, &v.Active, &v.CreatedAt); err != nil {
		return v, err
	}
	_ = json.Unmarshal(values, &v.Values)
	v.Values = v.Values.normalized()
	if json.Unmarshal(evidence, &v.EvidenceRefs) != nil || v.EvidenceRefs == nil {
		v.EvidenceRefs = []string{}
	}
	return v, nil
}

const versionColumns = `id::text,scope,kind,version,values,evidence_refs,input_cutoff,config_version,active,created_at`

func GetActive(ctx context.Context, q DBTX, scope, kind string) (*Version, error) {
	v, err := scanVersion(q.QueryRowContext(ctx, `SELECT `+versionColumns+` FROM preference_version WHERE scope=$1 AND kind=$2 AND active`, scope, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func GetVersion(ctx context.Context, q DBTX, scope, kind string, version int) (*Version, error) {
	v, err := scanVersion(q.QueryRowContext(ctx, `SELECT `+versionColumns+` FROM preference_version WHERE scope=$1 AND kind=$2 AND version=$3`, scope, kind, version))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func ListVersions(ctx context.Context, q DBTX, scope, kind string) ([]Version, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+versionColumns+` FROM preference_version WHERE scope=$1 AND kind=$2 ORDER BY version DESC`, scope, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Version{}
	for rows.Next() {
		v, err := scanVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func ResetAt(ctx context.Context, q DBTX, scope, kind string) (time.Time, error) {
	var t time.Time
	err := q.QueryRowContext(ctx, `SELECT reset_at FROM preference_reset WHERE scope=$1 AND kind=$2`, scope, kind).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return t, err
}

type Resolution struct {
	Values Values            `json:"effective"`
	Layers map[string]string `json:"layers"`
}

func Resolve(ctx context.Context, q DBTX, topicID string) (Resolution, error) {
	globalExplicit, err := GetActive(ctx, q, GlobalScope, KindExplicit)
	if err != nil {
		return Resolution{}, err
	}
	globalLearned, err := GetActive(ctx, q, GlobalScope, KindLearned)
	if err != nil {
		return Resolution{}, err
	}
	var topicExplicit, topicLearned *Version
	if topicID != "" {
		topicExplicit, err = GetActive(ctx, q, TopicScope(topicID), KindExplicit)
		if err != nil {
			return Resolution{}, err
		}
		topicLearned, err = GetActive(ctx, q, TopicScope(topicID), KindLearned)
		if err != nil {
			return Resolution{}, err
		}
	}
	out := Values{Tags: map[string]float64{}, Types: map[string]float64{}, Depths: map[string]float64{}, Sources: map[string]float64{}}
	layers := map[string]string{}
	type layer struct {
		name string
		v    *Version
	}
	order := []layer{
		{"topic_explicit", topicExplicit}, {"global_explicit", globalExplicit},
		{"topic_learned", topicLearned}, {"global_learned", globalLearned},
	}
	for _, group := range []string{"tags", "types", "depths", "sources"} {
		for _, l := range order {
			if l.v == nil {
				continue
			}
			if src := l.v.Values.group(group); len(src) > 0 {
				dst := map[string]float64{}
				for k, val := range src {
					dst[k] = val
				}
				switch group {
				case "tags":
					out.Tags = dst
				case "types":
					out.Types = dst
				case "depths":
					out.Depths = dst
				case "sources":
					out.Sources = dst
				}
				layers[group] = l.name
				break
			}
		}
	}
	return Resolution{Values: out, Layers: layers}, nil
}

func dbNow(ctx context.Context, q DBTX) (time.Time, error) {
	var now time.Time
	err := q.QueryRowContext(ctx, `SELECT now()`).Scan(&now)
	return now, err
}

func writeVersion(ctx context.Context, q DBTX, scope, kind string, values Values, evidence []string, cutoff time.Time, force bool) (Version, error) {
	if !validScope(scope) || (kind != KindExplicit && kind != KindLearned) {
		return Version{}, errors.New("invalid_preference_scope")
	}
	values = values.normalized()
	if evidence == nil {
		evidence = []string{}
	}
	current, err := GetActive(ctx, q, scope, kind)
	if err != nil {
		return Version{}, err
	}
	if !force && current != nil && equalValues(current.Values, values) {
		return *current, nil
	}
	var maxVersion int
	if err := q.QueryRowContext(ctx, `SELECT coalesce(max(version),0) FROM preference_version WHERE scope=$1 AND kind=$2`, scope, kind).Scan(&maxVersion); err != nil {
		return Version{}, err
	}
	if _, err := q.ExecContext(ctx, `UPDATE preference_version SET active=false WHERE scope=$1 AND kind=$2 AND active`, scope, kind); err != nil {
		return Version{}, err
	}
	rawValues, _ := json.Marshal(values)
	rawEvidence, _ := json.Marshal(evidence)
	next := maxVersion + 1
	if cutoff.IsZero() {
		cutoff, err = dbNow(ctx, q)
		if err != nil {
			return Version{}, err
		}
	}
	v, err := scanVersion(q.QueryRowContext(ctx, `INSERT INTO preference_version(scope,kind,version,values,evidence_refs,input_cutoff,config_version,active) VALUES($1,$2,$3,$4,$5,$6,'m3.v1',true) RETURNING `+versionColumns, scope, kind, next, string(rawValues), string(rawEvidence), cutoff))
	return v, err
}

func equalValues(a, b Values) bool {
	x, _ := json.Marshal(a.normalized())
	y, _ := json.Marshal(b.normalized())
	return string(x) == string(y)
}

type signal struct {
	ID        string
	ArticleID string
	Scope     string
	Action    string
	Reason    string
	Occurred  time.Time
	Weight    float64
}

func loadSignals(ctx context.Context, q DBTX, now time.Time) ([]signal, error) {
	out := []signal{}
	rows, err := q.QueryContext(ctx, `SELECT f.id::text,f.article_id::text,f.scope,f.action,f.reason,f.occurred_at FROM feedback f WHERE f.action IN ('like','dislike') AND NOT EXISTS (SELECT 1 FROM feedback r WHERE r.action='revoke' AND r.revokes_id=f.id)`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var s signal
		if err := rows.Scan(&s.ID, &s.ArticleID, &s.Scope, &s.Action, &s.Reason, &s.Occurred); err != nil {
			rows.Close()
			return nil, err
		}
		s.ID = "feedback:" + s.ID
		if s.Action == "like" {
			s.Weight = 3
		} else {
			s.Weight = -3
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = q.QueryContext(ctx, `SELECT article_id::text,saved_at FROM reading_state WHERE saved_at IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var articleID string
		var savedAt time.Time
		if err := rows.Scan(&articleID, &savedAt); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, signal{ID: "save:" + articleID, ArticleID: articleID, Scope: GlobalScope, Action: "save", Occurred: savedAt, Weight: 2})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = q.QueryContext(ctx, `SELECT DISTINCT ON (article_id,scope) id::text,article_id::text,scope,created_at FROM deep_analysis WHERE status='succeeded' ORDER BY article_id,scope,created_at`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, articleID, scope string
		var created time.Time
		if err := rows.Scan(&id, &articleID, &scope, &created); err != nil {
			rows.Close()
			return nil, err
		}
		if scope != GlobalScope && !strings.HasPrefix(scope, "topic/") {
			scope = GlobalScope
		}
		out = append(out, signal{ID: "deep:" + id, ArticleID: articleID, Scope: scope, Action: "deep", Occurred: created, Weight: 1})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = q.QueryContext(ctx, `SELECT article_id::text,occurred_at FROM reading_event WHERE action='open' ORDER BY occurred_at`)
	if err != nil {
		return nil, err
	}
	openCount := map[string]int{}
	openDays := map[string]map[string]bool{}
	for rows.Next() {
		var articleID string
		var occurred time.Time
		if err := rows.Scan(&articleID, &occurred); err != nil {
			rows.Close()
			return nil, err
		}
		day := occurred.UTC().Format("2006-01-02")
		if openDays[articleID] == nil {
			openDays[articleID] = map[string]bool{}
		}
		if openDays[articleID][day] || openCount[articleID] >= 2 {
			continue
		}
		openDays[articleID][day] = true
		openCount[articleID]++
		out = append(out, signal{ID: "open:" + articleID + ":" + day, ArticleID: articleID, Scope: GlobalScope, Action: "open", Occurred: occurred, Weight: 0.25})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	return out, nil
}

func articleFeatures(ctx context.Context, q DBTX, articleID string, cache map[string]ranking.Features) (ranking.Features, error) {
	if f, ok := cache[articleID]; ok {
		return f, nil
	}
	var summary string
	var labelsRaw []byte
	err := q.QueryRowContext(ctx, `SELECT coalesce(summary_zh,''),coalesce(analysis->'labels','[]'::jsonb) FROM article WHERE id=$1`, articleID).Scan(&summary, &labelsRaw)
	if err != nil {
		return ranking.Features{}, err
	}
	var labels []string
	_ = json.Unmarshal(labelsRaw, &labels)
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT source_id::text FROM occurrence WHERE article_id=$1 ORDER BY source_id`, articleID)
	if err != nil {
		return ranking.Features{}, err
	}
	sources := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return ranking.Features{}, err
		}
		sources = append(sources, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ranking.Features{}, err
	}
	rows.Close()
	f := ranking.ExtractFeatures(labels, summary, sources)
	cache[articleID] = f
	return f, nil
}

func reasonGroups(action, reason string) []string {
	if action != "like" && action != "dislike" {
		return []string{"tags", "types", "depths", "sources"}
	}
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "too_shallow":
		return []string{"depths"}
	case "disliked_source":
		return []string{"sources"}
	case "duplicate", "known", "irrelevant":
		return nil
	}
	return []string{"tags", "types", "depths", "sources"}
}

func featureKeys(group string, f ranking.Features) []string {
	switch group {
	case "tags":
		return f.Tags
	case "types":
		return []string{f.Type}
	case "depths":
		return []string{f.Depth}
	case "sources":
		return f.Sources
	}
	return nil
}

func computeLearned(ctx context.Context, q DBTX, targetScope string, now time.Time) (Values, []string, error) {
	signals, err := loadSignals(ctx, q, now)
	if err != nil {
		return Values{}, nil, err
	}
	resetAt, err := ResetAt(ctx, q, targetScope, KindLearned)
	if err != nil {
		return Values{}, nil, err
	}
	cache := map[string]ranking.Features{}
	perArticleFeature := map[string]map[string]float64{}
	evidence := []string{}
	seenEvidence := map[string]bool{}
	for _, sig := range signals {
		if !resetAt.IsZero() && !sig.Occurred.After(resetAt) {
			continue
		}
		var groups []string
		if targetScope == GlobalScope {
			if sig.Scope != GlobalScope {
				groups = []string{"types", "depths"}
			} else {
				groups = reasonGroups(sig.Action, sig.Reason)
			}
		} else {
			if sig.Scope != targetScope {
				continue
			}
			groups = reasonGroups(sig.Action, sig.Reason)
		}
		if len(groups) == 0 {
			continue
		}
		f, err := articleFeatures(ctx, q, sig.ArticleID, cache)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return Values{}, nil, err
		}
		days := now.Sub(sig.Occurred).Hours() / 24
		if days < 0 {
			days = 0
		}
		decayed := sig.Weight * math.Pow(2, -days/60)
		if decayed == 0 {
			continue
		}
		for _, group := range groups {
			for _, key := range featureKeys(group, f) {
				key = strings.ToLower(strings.TrimSpace(key))
				if key == "" {
					continue
				}
				if perArticleFeature[sig.ArticleID] == nil {
					perArticleFeature[sig.ArticleID] = map[string]float64{}
				}
				perArticleFeature[sig.ArticleID][group+":"+key] += decayed
			}
		}
		if !seenEvidence[sig.ID] && len(evidence) < 500 {
			seenEvidence[sig.ID] = true
			evidence = append(evidence, sig.ID)
		}
	}
	positive, negative := map[string]float64{}, map[string]float64{}
	for _, features := range perArticleFeature {
		for key, value := range features {
			if value > 4 {
				value = 4
			}
			if value < -4 {
				value = -4
			}
			if value > 0 {
				positive[key] += value
			} else if value < 0 {
				negative[key] += -value
			}
		}
	}
	out := Values{Tags: map[string]float64{}, Types: map[string]float64{}, Depths: map[string]float64{}, Sources: map[string]float64{}}
	keys := map[string]bool{}
	for key := range positive {
		keys[key] = true
	}
	for key := range negative {
		keys[key] = true
	}
	for key := range keys {
		p := positive[key]
		n := negative[key]
		if p+n <= 0 {
			continue
		}
		parts := strings.SplitN(key, ":", 2)
		if len(parts) != 2 {
			continue
		}
		value := 100 * (2 + p) / (4 + p + n)
		value = math.Round(value*10000) / 10000
		switch parts[0] {
		case "tags":
			out.Tags[parts[1]] = value
		case "types":
			out.Types[parts[1]] = value
		case "depths":
			out.Depths[parts[1]] = value
		case "sources":
			out.Sources[parts[1]] = value
		}
	}
	return out, evidence, nil
}

func RebuildLearned(ctx context.Context, q DBTX, scope string, force bool) (Version, error) {
	if !validScope(scope) {
		return Version{}, errors.New("invalid_preference_scope")
	}
	now, err := dbNow(ctx, q)
	if err != nil {
		return Version{}, err
	}
	values, evidence, err := computeLearned(ctx, q, scope, now)
	if err != nil {
		return Version{}, err
	}
	return writeVersion(ctx, q, scope, KindLearned, values, evidence, now, force)
}

func ResetLearned(ctx context.Context, q DBTX, scope string) (Version, error) {
	if !validScope(scope) {
		return Version{}, errors.New("invalid_preference_scope")
	}
	now, err := dbNow(ctx, q)
	if err != nil {
		return Version{}, err
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO preference_reset(scope,kind,reset_at) VALUES($1,'learned',$2) ON CONFLICT(scope,kind) DO UPDATE SET reset_at=excluded.reset_at`, scope, now); err != nil {
		return Version{}, err
	}
	return writeVersion(ctx, q, scope, KindLearned, Values{}, []string{}, now, true)
}

func SaveExplicit(ctx context.Context, q DBTX, scope string, values Values, expected int) (Version, error) {
	if !validScope(scope) {
		return Version{}, errors.New("invalid_preference_scope")
	}
	if err := ValidateValues(values); err != nil {
		return Version{}, err
	}
	current, err := GetActive(ctx, q, scope, KindExplicit)
	if err != nil {
		return Version{}, err
	}
	currentVersion := 0
	if current != nil {
		currentVersion = current.Version
	}
	if expected != currentVersion {
		return Version{}, ErrConflict
	}
	now, err := dbNow(ctx, q)
	if err != nil {
		return Version{}, err
	}
	return writeVersion(ctx, q, scope, KindExplicit, values, []string{}, now, true)
}

func ResetExplicit(ctx context.Context, q DBTX, scope string) (Version, error) {
	if !validScope(scope) {
		return Version{}, errors.New("invalid_preference_scope")
	}
	now, err := dbNow(ctx, q)
	if err != nil {
		return Version{}, err
	}
	return writeVersion(ctx, q, scope, KindExplicit, Values{}, []string{}, now, true)
}

func Rollback(ctx context.Context, q DBTX, scope, kind string, target int) (Version, error) {
	if !validScope(scope) || (kind != KindExplicit && kind != KindLearned) {
		return Version{}, errors.New("invalid_preference_scope")
	}
	v, err := GetVersion(ctx, q, scope, kind, target)
	if err != nil {
		return Version{}, err
	}
	if v == nil {
		return Version{}, ErrNotFound
	}
	return writeVersion(ctx, q, scope, kind, v.Values, v.EvidenceRefs, v.InputCutoff, true)
}

// RefreshAfterSignal rebuilds learned profiles affected by a new signal and rescores feeds without recrawling.
func RefreshAfterSignal(ctx context.Context, q DBTX, scope string) error {
	if !validScope(scope) {
		return errors.New("invalid_preference_scope")
	}
	if scope != GlobalScope {
		if _, err := RebuildLearned(ctx, q, scope, false); err != nil {
			return err
		}
	}
	if _, err := RebuildLearned(ctx, q, GlobalScope, false); err != nil {
		return err
	}
	return RescoreAll(ctx, q)
}

func RescoreAll(ctx context.Context, q DBTX) error {
	rows, err := q.QueryContext(ctx, `SELECT id::text FROM topic ORDER BY id`)
	if err != nil {
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range ids {
		if err := RescoreTopic(ctx, q, id); err != nil {
			return err
		}
	}
	return nil
}

func RescoreTopic(ctx context.Context, q DBTX, topicID string) error {
	now, err := dbNow(ctx, q)
	if err != nil {
		return err
	}
	var configRaw []byte
	if err := q.QueryRowContext(ctx, `SELECT config FROM topic WHERE id=$1`, topicID).Scan(&configRaw); err != nil {
		return err
	}
	weights := ranking.WeightsFromTopicConfig(configRaw)
	resolution, err := Resolve(ctx, q, topicID)
	if err != nil {
		return err
	}
	prefs := resolution.Values.Ranking()
	sourcesByArticle := map[string][]string{}
	srows, err := q.QueryContext(ctx, `SELECT DISTINCT o.article_id::text,o.source_id::text FROM occurrence o JOIN topic_article ta ON ta.article_id=o.article_id WHERE ta.topic_id=$1`, topicID)
	if err != nil {
		return err
	}
	for srows.Next() {
		var articleID, sourceID string
		if err := srows.Scan(&articleID, &sourceID); err != nil {
			srows.Close()
			return err
		}
		sourcesByArticle[articleID] = append(sourcesByArticle[articleID], sourceID)
	}
	if err := srows.Err(); err != nil {
		srows.Close()
		return err
	}
	srows.Close()
	type rowData struct {
		articleID   string
		scoresRaw   []byte
		detailRaw   []byte
		explanation string
		analysisRaw []byte
		published   sql.NullTime
	}
	rows, err := q.QueryContext(ctx, `SELECT ta.article_id::text,ta.scores,ta.score_detail,ta.explanation,a.analysis,a.published_at FROM topic_article ta JOIN article a ON a.id=ta.article_id WHERE ta.topic_id=$1 AND ta.visibility <> 'pending' AND a.merged_into IS NULL`, topicID)
	if err != nil {
		return err
	}
	list := []rowData{}
	for rows.Next() {
		var r rowData
		if err := rows.Scan(&r.articleID, &r.scoresRaw, &r.detailRaw, &r.explanation, &r.analysisRaw, &r.published); err != nil {
			rows.Close()
			return err
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, r := range list {
		scores := map[string]*float64{}
		_ = json.Unmarshal(r.scoresRaw, &scores)
		var analysis struct {
			Summary    string   `json:"summary_zh"`
			Labels     []string `json:"labels"`
			Importance *float64 `json:"importance"`
			Quality    *float64 `json:"quality"`
		}
		_ = json.Unmarshal(r.analysisRaw, &analysis)
		var oldDetail map[string]any
		_ = json.Unmarshal(r.detailRaw, &oldDetail)
		relevanceReason := ""
		if v, ok := oldDetail["relevance_reason"].(string); ok {
			relevanceReason = v
		}
		if relevanceReason == "" {
			relevanceReason = r.explanation
		}
		features := ranking.ExtractFeatures(analysis.Labels, analysis.Summary, sourcesByArticle[r.articleID])
		interest := ranking.Interest(prefs, features)
		var published *time.Time
		if r.published.Valid {
			t := r.published.Time
			published = &t
		}
		freshness := ranking.Freshness(published, analysis.Labels, now)
		importance := scores["importance"]
		if importance == nil {
			importance = analysis.Importance
		}
		quality := scores["quality"]
		if quality == nil {
			quality = analysis.Quality
		}
		result, ok := ranking.Compute(ranking.Input{
			Relevance: scores["relevance"], Interest: interest, Importance: importance,
			Quality: quality, Novelty: scores["novelty"], Freshness: freshness, Weights: weights,
		})
		if !ok {
			continue
		}
		scoresOut := map[string]any{}
		for _, dim := range ranking.Dimensions {
			if v := result.Scores[dim]; v != nil {
				scoresOut[dim] = *v
			} else {
				scoresOut[dim] = nil
			}
		}
		detail := map[string]any{
			"weights": weights, "weight_version": result.WeightVersion, "contributions": result.Contributions,
			"missing": result.Missing, "relevance_reason": relevanceReason, "fallback": result.Fallback,
		}
		for _, key := range []string{"event_id", "event_role", "novelty_note"} {
			if v, ok := oldDetail[key]; ok {
				detail[key] = v
			}
		}
		if result.Fallback {
			detail["fallback_reason"] = result.Explanation
		}
		explanation := relevanceReason
		if explanation == "" {
			explanation = result.Explanation
		}
		scoresJSON, _ := json.Marshal(scoresOut)
		detailJSON, _ := json.Marshal(detail)
		scoreVersion := "ranking." + result.WeightVersion
		if _, err := q.ExecContext(ctx, `UPDATE topic_article SET rank_score=$1,scores=$2,score_detail=$3,explanation=$4,score_version=$5 WHERE topic_id=$6 AND article_id=$7`, result.Score, string(scoresJSON), string(detailJSON), explanation, scoreVersion, topicID, r.articleID); err != nil {
			return err
		}
	}
	return nil
}
