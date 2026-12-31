package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"info-radar/internal/ranking"
	"io"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

type Analysis struct {
	Title      string   `json:"title_zh"`
	Summary    string   `json:"summary_zh"`
	Labels     []string `json:"labels"`
	Importance *float64 `json:"importance"`
	Quality    *float64 `json:"quality"`
	Reason     string   `json:"reason"`
	Evidence   []int    `json:"evidence"`
	Basis      string   `json:"basis"`
}
type Relevance struct {
	Score      *float64 `json:"relevance"`
	Reason     string   `json:"reason"`
	Confidence *float64 `json:"confidence"`
}
type EventComparison struct {
	Relation    string `json:"relation"`
	CandidateID string `json:"candidate_id"`
	Delta       string `json:"delta"`
}
type DeepAnalysis struct {
	Background   string   `json:"background"`
	Method       string   `json:"method"`
	Evidence     string   `json:"evidence"`
	Limitations  string   `json:"limitations"`
	Related      []string `json:"related"`
	EvidenceRefs []int    `json:"evidence_refs"`
	Basis        string   `json:"basis"`
}
type BriefClaim struct {
	Text       string   `json:"text"`
	ArticleIDs []string `json:"article_ids"`
}
type Brief struct {
	Summary string       `json:"summary"`
	Claims  []BriefClaim `json:"claims"`
}

func strict(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return errors.New("invalid_fields")
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("trailing_json")
	}
	return nil
}
func ValidScore(v *float64) bool { return v != nil && !math.IsNaN(*v) && *v >= 0 && *v <= 100 }
func ValidateAnalysis(raw json.RawMessage) error {
	var a Analysis
	if strict(raw, &a) != nil {
		return errors.New("invalid_fields")
	}
	if strings.TrimSpace(a.Title) == "" || strings.TrimSpace(a.Summary) == "" || utf8.RuneCountInString(a.Summary) > 1200 || strings.TrimSpace(a.Reason) == "" || !ValidScore(a.Importance) || !ValidScore(a.Quality) || a.Basis != "abstract" || len(a.Labels) == 0 || len(a.Labels) > 30 || len(a.Evidence) != 1 || a.Evidence[0] != 1 {
		return errors.New("invalid_analysis")
	}
	seen := map[string]bool{}
	for _, l := range a.Labels {
		if strings.TrimSpace(l) == "" || seen[l] {
			return errors.New("invalid_labels")
		}
		seen[l] = true
	}
	return nil
}
func ValidateRelevance(raw json.RawMessage) error {
	var a Relevance
	if strict(raw, &a) != nil || !ValidScore(a.Score) || a.Confidence == nil || *a.Confidence < 0 || *a.Confidence > 1 || strings.TrimSpace(a.Reason) == "" {
		return errors.New("invalid_relevance")
	}
	return nil
}
func ValidateDraft(raw json.RawMessage) error {
	var d struct {
		Interests []string `json:"interests"`
		Exclude   []string `json:"exclude"`
		Questions []string `json:"questions"`
	}
	if strict(raw, &d) != nil || d.Interests == nil || d.Exclude == nil || d.Questions == nil || len(d.Interests) > 30 || len(d.Exclude) > 30 {
		return errors.New("invalid_draft")
	}
	return nil
}

func ValidateEvent(raw json.RawMessage, allowed map[string]bool) error {
	var e EventComparison
	if strict(raw, &e) != nil {
		return errors.New("invalid_fields")
	}
	if e.Relation != "duplicate" && e.Relation != "related" && e.Relation != "independent" {
		return errors.New("invalid_event_relation")
	}
	if strings.TrimSpace(e.Delta) == "" || utf8.RuneCountInString(e.Delta) > 1000 {
		return errors.New("invalid_event_delta")
	}
	if e.Relation == "independent" {
		if e.CandidateID != "" && !allowed[e.CandidateID] {
			return errors.New("invalid_event_candidate")
		}
		return nil
	}
	if e.CandidateID == "" || !allowed[e.CandidateID] {
		return errors.New("invalid_event_candidate")
	}
	return nil
}

func ValidateDeepAnalysis(raw json.RawMessage, allowedFragments map[int]bool) error {
	var d DeepAnalysis
	if strict(raw, &d) != nil {
		return errors.New("invalid_fields")
	}
	for _, s := range []string{d.Background, d.Method, d.Evidence, d.Limitations} {
		if strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > 3000 {
			return errors.New("invalid_deep_analysis")
		}
	}
	if d.Related == nil || len(d.Related) > 20 {
		return errors.New("invalid_deep_related")
	}
	for _, s := range d.Related {
		if strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > 500 {
			return errors.New("invalid_deep_related")
		}
	}
	if len(d.EvidenceRefs) == 0 || len(d.EvidenceRefs) > 10 {
		return errors.New("invalid_deep_evidence")
	}
	for _, id := range d.EvidenceRefs {
		if !allowedFragments[id] {
			return errors.New("invalid_deep_evidence")
		}
	}
	if d.Basis != "full" && d.Basis != "abstract" {
		return errors.New("invalid_deep_basis")
	}
	return nil
}

const AnalysisPrompt = `依据标题和编号文本片段，返回 JSON：title_zh（中文标题），summary_zh（最多1200字中文摘要），labels（非空去重字符串数组），importance和quality（0到100数值），reason（重要性及质量依据），evidence（固定[1]），basis（固定"abstract"）。这些只是 RSS 摘要片段，不能宣称阅读了全文，不得推断片段外的事实。不要增加字段。`
const RelevancePrompt = `对照主题及显式排除项，返回 JSON：relevance（0到100），reason（证据理由），confidence（0到1）。直接命中约90，相邻领域约60，仅提及约30，明显无关约10。不得增加字段。`
const EventPrompt = `事件比较：比较新文章与候选文章的主体、行为、时间和独立证据。只返回 JSON：relation（duplicate、related 或 independent），candidate_id（必须来自候选文章编号；新事件或无法归类时为空字符串），delta（增量说明，说明新增事实或差异）。duplicate 表示同一事件的重复转载，related 表示同一事件的相关报道，independent 表示独立观点或新事件。不得自创候选编号，不得增加字段。`
const DeepAnalysisPrompt = `深度分析：依据标题、已有中文摘要和编号原文片段，返回 JSON：background（问题背景），method（方法），evidence（证据与实验条件），limitations（局限），related（相关条目字符串数组），evidence_refs（引用片段编号数组），basis（原文充分时为 full，否则为 abstract）。无实验数据时明确写明未提供。不得增加字段。`
const BriefPrompt = `简报：依据本期事件组和文章编号，提炼关键变化、事件进展与延伸阅读。返回 JSON：summary（中文导语，概述本期重点与覆盖情况），claims（数组，每项含 text 和 article_ids；article_ids 只能使用输入中的文章编号，每条结论至少引用一个编号，不得引用不存在的编号）。不要增加字段。`

func ValidateBrief(raw json.RawMessage) error {
	var b Brief
	if strict(raw, &b) != nil {
		return errors.New("invalid_fields")
	}
	if strings.TrimSpace(b.Summary) == "" || utf8.RuneCountInString(b.Summary) > 4000 {
		return errors.New("invalid_brief_summary")
	}
	if b.Claims == nil || len(b.Claims) == 0 || len(b.Claims) > 30 {
		return errors.New("invalid_brief_claims")
	}
	for _, c := range b.Claims {
		if strings.TrimSpace(c.Text) == "" || utf8.RuneCountInString(c.Text) > 2000 || len(c.ArticleIDs) == 0 || len(c.ArticleIDs) > 10 {
			return errors.New("invalid_brief_claim")
		}
		seen := map[string]bool{}
		for _, id := range c.ArticleIDs {
			if strings.TrimSpace(id) == "" || seen[id] {
				return errors.New("invalid_brief_citation")
			}
			seen[id] = true
		}
	}
	return nil
}

func Rank(a Analysis, r Relevance, published *time.Time, now time.Time) (float64, map[string]any) {
	fresh := ranking.Freshness(published, a.Labels, now)
	res, ok := ranking.Compute(ranking.Input{Relevance: r.Score, Importance: a.Importance, Quality: a.Quality, Freshness: fresh})
	if !ok {
		return 0, map[string]any{}
	}
	dims := map[string]any{}
	for _, dim := range ranking.Dimensions {
		if v := res.Scores[dim]; v != nil {
			dims[dim] = *v
		} else {
			dims[dim] = nil
		}
	}
	return res.Score, dims
}
