package model

import (
	"bytes"
	"encoding/json"
	"errors"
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

const AnalysisPrompt = `依据标题和编号文本片段，返回 JSON：title_zh（中文标题），summary_zh（最多1200字中文摘要），labels（非空去重字符串数组），importance和quality（0到100数值），reason（重要性及质量依据），evidence（固定[1]），basis（固定"abstract"）。这些只是 RSS 摘要片段，不能宣称阅读了全文，不得推断片段外的事实。不要增加字段。`
const RelevancePrompt = `对照主题及显式排除项，返回 JSON：relevance（0到100），reason（证据理由），confidence（0到1）。直接命中约90，相邻领域约60，仅提及约30，明显无关约10。不得增加字段。`

func Rank(a Analysis, r Relevance, published *time.Time, now time.Time) (float64, map[string]any) {
	scores := map[string]any{"relevance": *r.Score, "interest": nil, "importance": *a.Importance, "quality": *a.Quality, "novelty": nil, "freshness": nil}
	sum := *r.Score*25 + *a.Importance*15 + *a.Quality*10
	weight := 50.0
	if published != nil && !published.After(now) {
		half := 7 * 24.0
		for _, l := range a.Labels {
			ll := strings.ToLower(l)
			if strings.Contains(ll, "paper") || strings.Contains(l, "论文") {
				half = 30 * 24
				break
			}
			if strings.Contains(ll, "news") || strings.Contains(l, "新闻") {
				half = 2 * 24
			}
		}
		fresh := 100 * math.Pow(2, -now.Sub(*published).Hours()/half)
		scores["freshness"] = fresh
		sum += fresh * 10
		weight += 10
	}
	return sum / weight, scores
}
