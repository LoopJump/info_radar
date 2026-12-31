package ranking

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"sort"
	"strings"
	"time"
)

var Dimensions = []string{"relevance", "interest", "importance", "quality", "novelty", "freshness"}

func DefaultWeights() map[string]float64 {
	return map[string]float64{"relevance": 25, "interest": 30, "importance": 15, "quality": 10, "novelty": 10, "freshness": 10}
}

func NormalizeWeights(in map[string]float64) map[string]float64 {
	out := DefaultWeights()
	if len(in) == 0 {
		return out
	}
	sum := 0.0
	for k, v := range in {
		if _, ok := out[k]; !ok || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1000 {
			continue
		}
		out[k] = v
	}
	for _, v := range out {
		sum += v
	}
	if sum <= 0 {
		return DefaultWeights()
	}
	return out
}

func WeightsFromTopicConfig(raw json.RawMessage) map[string]float64 {
	var cfg struct {
		Weights map[string]float64 `json:"weights"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &cfg) == nil && len(cfg.Weights) > 0 {
		return NormalizeWeights(cfg.Weights)
	}
	return DefaultWeights()
}

func WeightVersion(weights map[string]float64) string {
	w := NormalizeWeights(weights)
	keys := make([]string, 0, len(w))
	for k := range w {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		b, _ := json.Marshal(w[k])
		parts = append(parts, k+"="+string(b))
	}
	h := sha256.Sum256([]byte(strings.Join(parts, ",")))
	return "m3." + hex.EncodeToString(h[:4])
}

type Features struct {
	Tags    []string `json:"tags"`
	Type    string   `json:"type"`
	Depth   string   `json:"depth"`
	Sources []string `json:"sources"`
}

func normalizeFeature(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

func inferTypeDepth(labels []string, summary string) (string, string) {
	joined := strings.ToLower(strings.Join(labels, " ") + " " + summary)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(joined, w) {
				return true
			}
		}
		return false
	}
	typ, depth := "engineering", "medium"
	switch {
	case has("paper", "论文", "arxiv", "survey", "综述"):
		typ, depth = "paper", "deep"
	case has("news", "新闻", "announcement", "公告", "release", "发布", "版本", "changelog"):
		typ, depth = "news", "shallow"
	case has("tutorial", "guide", "howto", "how-to", "实践", "benchmark", "评测"):
		typ, depth = "engineering", "medium"
	}
	if has("deep dive", "深度", "survey", "综述", "analysis", "分析") {
		depth = "deep"
	}
	return typ, depth
}

func ExtractFeatures(labels []string, summary string, sources []string) Features {
	f := Features{}
	seen := map[string]bool{}
	for _, l := range labels {
		n := normalizeFeature(l)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		f.Tags = append(f.Tags, n)
	}
	f.Type, f.Depth = inferTypeDepth(labels, summary)
	for _, s := range sources {
		s = strings.TrimSpace(s)
		if s == "" || seen["source:"+s] {
			continue
		}
		seen["source:"+s] = true
		f.Sources = append(f.Sources, s)
	}
	return f
}

// Interest computes the equal-weighted average across tag, type, depth and source groups.
// Groups without evidence are excluded; nil means no evidence at all.
func Interest(prefs map[string]map[string]float64, f Features) *float64 {
	if len(prefs) == 0 {
		return nil
	}
	groupValues := []float64{}
	addGroup := func(group string, keys []string) {
		values := prefs[group]
		if len(values) == 0 || len(keys) == 0 {
			return
		}
		sum, count := 0.0, 0
		for _, k := range keys {
			if v, ok := values[normalizeFeature(k)]; ok {
				sum += v
				count++
			}
		}
		if count > 0 {
			groupValues = append(groupValues, sum/float64(count))
		}
	}
	addGroup("tags", f.Tags)
	addGroup("types", []string{f.Type})
	addGroup("depths", []string{f.Depth})
	addGroup("sources", f.Sources)
	if len(groupValues) == 0 {
		return nil
	}
	sum := 0.0
	for _, v := range groupValues {
		sum += v
	}
	v := sum / float64(len(groupValues))
	return &v
}

func Freshness(published *time.Time, labels []string, now time.Time) *float64 {
	if published == nil || published.After(now) {
		return nil
	}
	typ, _ := inferTypeDepth(labels, "")
	halfHours := 7 * 24.0
	switch typ {
	case "paper":
		halfHours = 30 * 24
	case "news":
		halfHours = 2 * 24
	}
	v := 100 * math.Pow(2, -now.Sub(*published).Hours()/halfHours)
	return &v
}

type Input struct {
	Relevance  *float64
	Interest   *float64
	Importance *float64
	Quality    *float64
	Novelty    *float64
	Freshness  *float64
	Weights    map[string]float64
}

type Result struct {
	Score         float64             `json:"score"`
	Scores        map[string]*float64 `json:"scores"`
	WeightVersion string              `json:"weight_version"`
	Contributions map[string]float64  `json:"contributions"`
	UsedWeight    float64             `json:"used_weight"`
	Missing       []string            `json:"missing"`
	Fallback      bool                `json:"fallback"`
	Explanation   string              `json:"explanation"`
}

func validScore(v *float64) bool {
	return v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= 0 && *v <= 100
}

func Compute(in Input) (Result, bool) {
	weights := NormalizeWeights(in.Weights)
	res := Result{
		Scores:        map[string]*float64{},
		Contributions: map[string]float64{},
		WeightVersion: WeightVersion(weights),
		Missing:       []string{},
	}
	values := map[string]*float64{
		"relevance": in.Relevance, "interest": in.Interest, "importance": in.Importance,
		"quality": in.Quality, "novelty": in.Novelty, "freshness": in.Freshness,
	}
	sum, usedWeight := 0.0, 0.0
	for _, dim := range Dimensions {
		v := values[dim]
		if !validScore(v) {
			res.Scores[dim] = nil
			res.Missing = append(res.Missing, dim)
			continue
		}
		res.Scores[dim] = v
		w := weights[dim]
		sum += *v * w
		usedWeight += w
	}
	if usedWeight <= 0 {
		if v := res.Scores["relevance"]; v != nil {
			res.Score = *v
			res.Fallback = true
			res.Explanation = "有效维度权重为零，回退到相关性"
			res.UsedWeight = 1
			res.Contributions["relevance"] = *v
			return res, true
		}
		return Result{}, false
	}
	res.Score = sum / usedWeight
	res.UsedWeight = usedWeight
	for _, dim := range Dimensions {
		if v := res.Scores[dim]; v != nil {
			res.Contributions[dim] = *v * weights[dim] / usedWeight
		}
	}
	return res, true
}

func WithScores(dims map[string]*float64, weights map[string]float64) (Result, bool) {
	return Compute(Input{
		Relevance: dims["relevance"], Interest: dims["interest"], Importance: dims["importance"],
		Quality: dims["quality"], Novelty: dims["novelty"], Freshness: dims["freshness"], Weights: weights,
	})
}
