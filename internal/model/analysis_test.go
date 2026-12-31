package model

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

func ptr(v float64) *float64 { return &v }
func TestValidationAndRanking(t *testing.T) {
	raw := json.RawMessage(`{"title_zh":"标题","summary_zh":"摘要","labels":["Paper"],"importance":90,"quality":80,"reason":"证据","evidence":[1],"basis":"abstract"}`)
	if err := ValidateAnalysis(raw); err != nil {
		t.Fatal(err)
	}
	var a Analysis
	json.Unmarshal(raw, &a)
	r := Relevance{Score: ptr(95)}
	score, dims := Rank(a, r, nil, time.Now())
	if math.Abs(score-(95*25+90*15+80*10)/50.0) > 0.0001 || dims["interest"] != nil || dims["freshness"] != nil {
		t.Fatal(score, dims)
	}
	a.Evidence = []int{99}
	bad, _ := json.Marshal(a)
	if ValidateAnalysis(bad) == nil {
		t.Fatal("out-of-range citation accepted")
	}
	a.Evidence = []int{1}
	a.Importance = nil
	bad, _ = json.Marshal(a)
	if ValidateAnalysis(bad) == nil {
		t.Fatal("missing score accepted")
	}
	if ValidateRelevance(json.RawMessage(`{"relevance":0,"reason":"unrelated","confidence":0.99}`)) != nil {
		t.Fatal("zero is a valid explicit score")
	}
}
func TestCostUnknownAndCache(t *testing.T) {
	p := &Prices{CacheHit: ptr(.1), CacheMiss: ptr(1), Output: ptr(2)}
	input, out, hit, miss := 100, 20, 30, 70
	u := &Usage{Prompt: &input, Completion: &out, CacheHit: &hit, CacheMiss: &miss}
	want := (30*.1 + 70 + 20*2) / 1e6
	if cost := Cost(p, u); cost == nil || math.Abs(*cost-want) > 1e-12 {
		t.Fatal(cost)
	}
	u.CacheMiss = nil
	if Cost(p, u) != nil {
		t.Fatal("unknown tokens treated as zero")
	}
	if Cost(nil, u) != nil {
		t.Fatal("unknown price treated as zero")
	}
}
