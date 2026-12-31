package ranking

import (
	"math"
	"testing"
	"time"
)

func f(v float64) *float64 { return &v }

func TestSixDimensionScoreMatchesDesignSample(t *testing.T) {
	res, ok := Compute(Input{
		Relevance: f(98), Interest: f(93), Importance: f(99), Quality: f(94), Novelty: f(91), Freshness: f(99),
		Weights: DefaultWeights(),
	})
	if !ok || math.Abs(res.Score-95.65) > 0.0001 {
		t.Fatalf("score=%v ok=%v", res.Score, ok)
	}
	if len(res.Missing) != 0 {
		t.Fatalf("missing=%v", res.Missing)
	}
}

func TestMissingDimensionsAndFallback(t *testing.T) {
	res, ok := Compute(Input{Relevance: f(90), Importance: f(80), Quality: f(70)})
	if !ok {
		t.Fatal("expected score")
	}
	want := (90*25 + 80*15 + 70*10) / 50.0
	if math.Abs(res.Score-want) > 0.0001 {
		t.Fatalf("score=%v want=%v", res.Score, want)
	}
	if res.Scores["interest"] != nil || res.Scores["novelty"] != nil || res.Scores["freshness"] != nil {
		t.Fatal("missing dims not nil")
	}
	zero := map[string]float64{"relevance": 0, "interest": 100, "importance": 0, "quality": 0, "novelty": 0, "freshness": 0}
	res, ok = Compute(Input{Relevance: f(88), Importance: f(80), Weights: zero})
	if !ok || !res.Fallback || res.Score != 88 {
		t.Fatalf("fallback=%v score=%v ok=%v", res.Fallback, res.Score, ok)
	}
	if _, ok := Compute(Input{}); ok {
		t.Fatal("empty score accepted")
	}
}

func TestInterestProfileFormulaAndGroups(t *testing.T) {
	prefs := map[string]map[string]float64{
		"tags":  {"paper": 71.4286},
		"types": {"paper": 100}, "depths": {"deep": 60}, "sources": {},
	}
	features := ExtractFeatures([]string{"Paper"}, "摘要", nil)
	v := Interest(prefs, features)
	if v == nil {
		t.Fatal("missing interest")
	}
	want := (71.4286 + 100 + 60) / 3
	if math.Abs(*v-want) > 0.001 {
		t.Fatalf("interest=%v want=%v", *v, want)
	}
	if Interest(nil, features) != nil {
		t.Fatal("no evidence should be nil")
	}
	prefs["tags"]["database"] = 30
	features = ExtractFeatures([]string{"Paper", "Database"}, "摘要", nil)
	v = Interest(prefs, features)
	want = ((71.4286+30)/2 + 100 + 60) / 3
	if math.Abs(*v-want) > 0.001 {
		t.Fatalf("group average=%v want=%v", *v, want)
	}
}

func TestFreshnessHalfLifeAndFuture(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	paper := now.Add(-30 * 24 * time.Hour)
	if v := Freshness(&paper, []string{"Paper"}, now); v == nil || math.Abs(*v-50) > 0.001 {
		t.Fatalf("paper freshness=%v", v)
	}
	news := now.Add(-2 * 24 * time.Hour)
	if v := Freshness(&news, []string{"News"}, now); v == nil || math.Abs(*v-50) > 0.001 {
		t.Fatalf("news freshness=%v", v)
	}
	future := now.Add(time.Hour)
	if v := Freshness(&future, []string{"Paper"}, now); v != nil {
		t.Fatalf("future freshness=%v", v)
	}
	if v := Freshness(nil, []string{"Paper"}, now); v != nil {
		t.Fatal("unknown date should be nil")
	}
}

func TestWeightVersionChanges(t *testing.T) {
	a := WeightVersion(DefaultWeights())
	b := WeightVersion(map[string]float64{"relevance": 40})
	if a == b {
		t.Fatal("weight version did not change")
	}
	if WeightVersion(map[string]float64{"relevance": 25, "interest": 30, "importance": 15, "quality": 10, "novelty": 10, "freshness": 10}) != a {
		t.Fatal("equivalent weights should match")
	}
}
