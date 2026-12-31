package model

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"regexp"
	"strings"
	"time"
)

var ModelTasks = []string{"standard_analysis", "relevance", "event_compare", "deep_analysis", "brief", "topic_draft", "search_plan"}

var ProviderIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,40}$`)
var ProviderRefPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,80}$`)

type Provider struct {
	ID            string    `json:"id"`
	Kind          string    `json:"kind"`
	Label         string    `json:"label"`
	Model         string    `json:"model"`
	CredentialRef string    `json:"credential_ref"`
	EndpointRef   string    `json:"endpoint_ref"`
	PriceRef      string    `json:"price_ref"`
	Enabled       bool      `json:"enabled"`
	Revision      int64     `json:"revision"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type Route struct {
	Task     string `json:"task"`
	Primary  string `json:"primary_provider"`
	Fallback string `json:"fallback_provider"`
	Revision int64  `json:"revision"`
}

type Target struct {
	Provider string
	Model    string
	Client   Completer
	Prices   *Prices
}

func ResolveEnvRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if v := os.Getenv(ref); v != "" {
		return v
	}
	if strings.Contains(ref, "/") {
		return ref
	}
	return ""
}

func ProviderConfigured(p Provider) bool {
	path := ResolveEnvRef(p.CredentialRef)
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func ProviderTargetFromDB(ctx context.Context, db *sql.DB, id string) (*Target, error) {
	var p Provider
	err := db.QueryRowContext(ctx, `SELECT id,kind,label,model,credential_ref,endpoint_ref,price_ref,enabled,revision,updated_at FROM provider WHERE id=$1`, id).Scan(&p.ID, &p.Kind, &p.Label, &p.Model, &p.CredentialRef, &p.EndpointRef, &p.PriceRef, &p.Enabled, &p.Revision, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("provider_missing")
	}
	if err != nil {
		return nil, errors.New("provider_lookup_failed")
	}
	if p.Kind != "model" || !p.Enabled {
		return nil, errors.New("provider_unavailable")
	}
	keyFile := ResolveEnvRef(p.CredentialRef)
	if keyFile == "" {
		return nil, ErrNotConfigured
	}
	baseURL := ""
	if p.EndpointRef != "" {
		baseURL = ResolveEnvRef(p.EndpointRef)
	}
	var prices *Prices
	if p.PriceRef != "" {
		if path := ResolveEnvRef(p.PriceRef); path != "" {
			if loaded, loadErr := LoadPrices(path); loadErr == nil {
				prices = loaded
			}
		}
	}
	return &Target{Provider: p.ID, Model: p.Model, Client: NewOpenAICompatible(keyFile, p.Model, baseURL), Prices: prices}, nil
}

func TaskTemplateVersion(task string) string {
	switch task {
	case "standard_analysis":
		return "analysis.v1"
	case "relevance":
		return "relevance.v1"
	case "event_compare":
		return "event.v1"
	case "deep_analysis":
		return "deep.v1"
	case "brief":
		return "brief.v1"
	case "topic_draft":
		return "draft.v1"
	case "search_plan":
		return "search.v1"
	default:
		return "m1.v1"
	}
}
