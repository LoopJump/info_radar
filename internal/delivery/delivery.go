package delivery

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"info-radar/internal/ranking"
	"sort"
	"strings"
	"time"
)

const (
	GlobalScope = "global"
	KindTop10   = "top10"
	KindBrief   = "brief"
)

type SourceRef struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

type Candidate struct {
	ArticleID     string
	TopicID       string
	TopicName     string
	Title         string
	TitleOriginal string
	Summary       string
	CanonicalURL  string
	PublishedAt   *time.Time
	FirstReadyAt  time.Time
	Origin        string
	Scores        map[string]*float64
	Importance    float64
	Quality       float64
	EventID       string
	EventTitle    string
	EventRole     string
	EventDelta    string
	Sources       []SourceRef
}

func (c Candidate) DisplayTitle() string {
	if strings.TrimSpace(c.Title) != "" {
		return c.Title
	}
	return c.TitleOriginal
}

type Selected struct {
	Candidate   Candidate
	Score       float64
	Percentile  float64
	Rank        int
	CitationKey string
}

func Top10Weights() map[string]float64 {
	return map[string]float64{"relevance": 20, "interest": 15, "importance": 30, "quality": 15, "novelty": 15, "freshness": 5}
}

func BriefWeights() map[string]float64 {
	return map[string]float64{"relevance": 20, "interest": 10, "importance": 35, "quality": 15, "novelty": 15, "freshness": 5}
}

func Score(c Candidate, weights map[string]float64) (float64, bool) {
	res, ok := ranking.WithScores(map[string]*float64{
		"relevance": c.Scores["relevance"], "interest": c.Scores["interest"], "importance": c.Scores["importance"],
		"quality": c.Scores["quality"], "novelty": c.Scores["novelty"], "freshness": c.Scores["freshness"],
	}, weights)
	if !ok {
		return 0, false
	}
	return res.Score, true
}

func publishedAfter(a, b *time.Time) bool {
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	return a.After(*b)
}

func sortScored(list []Selected) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Score != list[j].Score {
			return list[i].Score > list[j].Score
		}
		if list[i].Candidate.Importance != list[j].Candidate.Importance {
			return list[i].Candidate.Importance > list[j].Candidate.Importance
		}
		if list[i].Candidate.PublishedAt != nil && list[j].Candidate.PublishedAt != nil && !list[i].Candidate.PublishedAt.Equal(*list[j].Candidate.PublishedAt) {
			return list[i].Candidate.PublishedAt.After(*list[j].Candidate.PublishedAt)
		}
		if list[i].Candidate.PublishedAt != nil && list[j].Candidate.PublishedAt == nil {
			return true
		}
		if list[i].Candidate.PublishedAt == nil && list[j].Candidate.PublishedAt != nil {
			return false
		}
		return list[i].Candidate.ArticleID < list[j].Candidate.ArticleID
	})
}

func sourceCapOK(selected []Selected, c Candidate, cap int) bool {
	counts := map[string]int{}
	for _, s := range selected {
		for _, src := range s.Candidate.Sources {
			counts[src.ID]++
		}
	}
	for _, src := range c.Sources {
		if counts[src.ID] >= cap {
			return false
		}
	}
	return true
}

// Top10Topic picks at most ten items, one per event and at most three per source first,
// then relaxes the source cap and allows one independent second analysis per event.
func Top10Topic(cands []Candidate, weights map[string]float64) []Selected {
	list := []Selected{}
	for _, c := range cands {
		if score, ok := Score(c, weights); ok {
			list = append(list, Selected{Candidate: c, Score: score})
		}
	}
	sortScored(list)
	selected := []Selected{}
	selectedIDs := map[string]bool{}
	eventCount := map[string]int{}
	for _, item := range list {
		if len(selected) >= 10 {
			break
		}
		if selectedIDs[item.Candidate.ArticleID] {
			continue
		}
		if item.Candidate.EventID != "" && eventCount[item.Candidate.EventID] > 0 {
			continue
		}
		if !sourceCapOK(selected, item.Candidate, 3) {
			continue
		}
		selected = append(selected, item)
		selectedIDs[item.Candidate.ArticleID] = true
		if item.Candidate.EventID != "" {
			eventCount[item.Candidate.EventID]++
		}
	}
	for _, item := range list {
		if len(selected) >= 10 {
			break
		}
		if selectedIDs[item.Candidate.ArticleID] {
			continue
		}
		if item.Candidate.EventID != "" {
			if eventCount[item.Candidate.EventID] >= 2 || item.Candidate.EventRole != "independent" {
				continue
			}
		}
		selected = append(selected, item)
		selectedIDs[item.Candidate.ArticleID] = true
		if item.Candidate.EventID != "" {
			eventCount[item.Candidate.EventID]++
		}
	}
	for i := range selected {
		selected[i].Rank = i + 1
		selected[i].CitationKey = fmt.Sprintf("T%d", i+1)
	}
	return selected
}

// Top10Global ranks each topic internally by percentile, then round-robins topics,
// ordering each round by importance and stable article ID.
func Top10Global(byTopic map[string][]Candidate, weights map[string]float64) []Selected {
	topicIDs := make([]string, 0, len(byTopic))
	lists := map[string][]Selected{}
	for topicID, cands := range byTopic {
		topicIDs = append(topicIDs, topicID)
		list := []Selected{}
		for _, c := range cands {
			if score, ok := Score(c, weights); ok {
				list = append(list, Selected{Candidate: c, Score: score})
			}
		}
		sortScored(list)
		n := len(list)
		for i := range list {
			if n > 1 {
				list[i].Percentile = 1 - float64(i)/float64(n-1)
			} else {
				list[i].Percentile = 1
			}
		}
		lists[topicID] = list
	}
	sort.Strings(topicIDs)
	idx := map[string]int{}
	selected := []Selected{}
	selectedIDs := map[string]bool{}
	for len(selected) < 10 {
		type head struct {
			topicID    string
			importance float64
			articleID  string
		}
		heads := []head{}
		for _, topicID := range topicIDs {
			list := lists[topicID]
			for idx[topicID] < len(list) && selectedIDs[list[idx[topicID]].Candidate.ArticleID] {
				idx[topicID]++
			}
			if idx[topicID] < len(list) {
				c := list[idx[topicID]].Candidate
				heads = append(heads, head{topicID, c.Importance, c.ArticleID})
			}
		}
		if len(heads) == 0 {
			break
		}
		sort.SliceStable(heads, func(i, j int) bool {
			if heads[i].importance != heads[j].importance {
				return heads[i].importance > heads[j].importance
			}
			return heads[i].articleID < heads[j].articleID
		})
		progressed := false
		for _, h := range heads {
			if len(selected) >= 10 {
				break
			}
			list := lists[h.topicID]
			for idx[h.topicID] < len(list) && selectedIDs[list[idx[h.topicID]].Candidate.ArticleID] {
				idx[h.topicID]++
			}
			if idx[h.topicID] >= len(list) {
				continue
			}
			item := list[idx[h.topicID]]
			idx[h.topicID]++
			selected = append(selected, item)
			selectedIDs[item.Candidate.ArticleID] = true
			progressed = true
		}
		if !progressed {
			break
		}
	}
	for i := range selected {
		selected[i].Rank = i + 1
		selected[i].CitationKey = fmt.Sprintf("T%d", i+1)
	}
	return selected
}

func BriefInputs(cands []Candidate, weights map[string]float64, limit int) []Selected {
	best := map[string]Selected{}
	for _, c := range cands {
		score, ok := Score(c, weights)
		if !ok {
			continue
		}
		cur, exists := best[c.ArticleID]
		if !exists || score > cur.Score || (score == cur.Score && c.TopicID < cur.Candidate.TopicID) {
			best[c.ArticleID] = Selected{Candidate: c, Score: score}
		}
	}
	list := make([]Selected, 0, len(best))
	for _, item := range best {
		list = append(list, item)
	}
	sortScored(list)
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	for i := range list {
		list[i].Rank = i + 1
		list[i].CitationKey = fmt.Sprintf("A%d", i+1)
	}
	return list
}

func Digest(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
