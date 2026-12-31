package model

import (
	"encoding/json"
	"errors"
	"strings"
)

type SearchQuery struct {
	Provider string `json:"provider"`
	Query    string `json:"query"`
	Purpose  string `json:"purpose"`
}

type SearchPlan struct {
	Queries []SearchQuery `json:"queries"`
}

func ValidateSearchPlan(raw json.RawMessage) error {
	var p SearchPlan
	if strict(raw, &p) != nil || p.Queries == nil || len(p.Queries) > 15 {
		return errors.New("invalid_search_plan")
	}
	for _, q := range p.Queries {
		if strings.TrimSpace(q.Provider) == "" || strings.TrimSpace(q.Query) == "" || strings.TrimSpace(q.Purpose) == "" || len([]rune(q.Query)) > 500 {
			return errors.New("invalid_search_plan")
		}
	}
	return nil
}

const SearchPlanPrompt = `根据主题方向、排除项、近期覆盖和允许的搜索服务，提出互补的搜索查询。只返回 JSON：queries，数组元素仅含 provider、query、purpose 三个字符串字段。provider 必须来自 allowed_providers，不得创造新服务；query 简洁且避免重复；purpose 说明要验证的缺口。最多 6 条；没有合适查询时返回空数组。不要增加字段。`
