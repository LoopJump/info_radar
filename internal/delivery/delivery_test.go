package delivery

import (
	"fmt"
	"testing"
	"time"
)

func scorePtr(v float64) *float64 { return &v }

func candidate(id, topic, source, event string, score, importance float64) Candidate {
	now := time.Now()
	return Candidate{
		ArticleID: id, TopicID: topic, TopicName: topic, Title: "标题 " + id, TitleOriginal: id,
		CanonicalURL: "https://example.org/" + id, FirstReadyAt: now, PublishedAt: &now,
		Scores: map[string]*float64{
			"relevance": scorePtr(score), "importance": scorePtr(importance), "quality": scorePtr(80),
		},
		Importance: importance, Quality: 80, EventID: event, Sources: []SourceRef{{ID: source, URL: "https://example.org/" + source}},
	}
}

func TestTop10TopicEventAndSourceCap(t *testing.T) {
	weights := Top10Weights()
	cands := []Candidate{}
	for i := 0; i < 5; i++ {
		cands = append(cands, candidate(fmt.Sprintf("s1-%d", i), "t1", "s1", fmt.Sprintf("e%d", i), 95-float64(i), 70))
	}
	for i := 0; i < 10; i++ {
		cands = append(cands, candidate(fmt.Sprintf("x-%d", i), "t1", fmt.Sprintf("s%d", i+2), fmt.Sprintf("x%d", i), 90-float64(i), 60))
	}
	selected := Top10Topic(cands, weights)
	if len(selected) != 10 {
		t.Fatalf("selected=%d want=10", len(selected))
	}
	s1 := 0
	for _, s := range selected {
		for _, src := range s.Candidate.Sources {
			if src.ID == "s1" {
				s1++
			}
		}
	}
	if s1 > 3 {
		t.Fatalf("source cap exceeded: s1=%d", s1)
	}
	if selected[0].Rank != 1 || selected[0].CitationKey != "T1" {
		t.Fatalf("rank/citation not assigned: %#v", selected[0])
	}

	eventCands := []Candidate{
		candidate("primary", "t1", "s1", "event-1", 95, 80),
		candidate("independent", "t1", "s2", "event-1", 90, 75),
		candidate("related", "t1", "s3", "event-1", 85, 70),
		candidate("other", "t1", "s4", "event-2", 80, 60),
	}
	eventCands[0].EventRole = "primary"
	eventCands[1].EventRole = "independent"
	eventCands[2].EventRole = "related"
	selected = Top10Topic(eventCands, weights)
	ids := map[string]bool{}
	for _, s := range selected {
		ids[s.Candidate.ArticleID] = true
	}
	if len(selected) != 3 || !ids["primary"] || !ids["independent"] || !ids["other"] || ids["related"] {
		t.Fatalf("event selection mismatch: %#v", ids)
	}
}

func TestTop10GlobalPercentileRoundRobin(t *testing.T) {
	weights := Top10Weights()
	byTopic := map[string][]Candidate{
		"a": {
			candidate("a1", "a", "s1", "", 99, 10),
			candidate("a2", "a", "s1", "", 90, 20),
			candidate("a3", "a", "s1", "", 80, 30),
		},
		"b": {
			candidate("b1", "b", "s2", "", 99, 50),
			candidate("b2", "b", "s2", "", 70, 5),
		},
	}
	selected := Top10Global(byTopic, weights)
	order := []string{}
	for _, s := range selected {
		order = append(order, s.Candidate.ArticleID)
	}
	want := []string{"b1", "a3", "a2", "b2", "a1"}
	if fmt.Sprint(order) != fmt.Sprint(want) {
		t.Fatalf("round-robin order=%v want=%v", order, want)
	}

	shared := candidate("shared", "a", "s1", "", 99, 99)
	sharedB := shared
	sharedB.TopicID = "b"
	selected = Top10Global(map[string][]Candidate{"a": {shared}, "b": {sharedB}}, weights)
	if len(selected) != 1 {
		t.Fatalf("cross-topic duplicate not deduped: %d", len(selected))
	}
}

func TestBriefInputsDedupeAndOrder(t *testing.T) {
	weights := BriefWeights()
	low := candidate("dup", "a", "s1", "", 50, 50)
	high := candidate("dup", "b", "s2", "", 90, 90)
	other := candidate("other", "a", "s1", "", 80, 80)
	inputs := BriefInputs([]Candidate{low, high, other}, weights, 30)
	if len(inputs) != 2 || inputs[0].Candidate.ArticleID != "dup" || inputs[0].Candidate.TopicID != "b" {
		t.Fatalf("brief inputs=%#v", inputs)
	}
	if inputs[0].CitationKey != "A1" || inputs[1].CitationKey != "A2" {
		t.Fatalf("citation keys not assigned: %#v", inputs)
	}
}
