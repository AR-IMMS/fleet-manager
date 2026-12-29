package usecase

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// DiscoveryStore persists validated discovery reports and loads agent OS metadata.
type DiscoveryStore interface {
	SaveDiscovery(ctx context.Context, agentID domain.AgentID, discovery domain.AgentDiscovery) error
	LoadAgentOS(ctx context.Context, agentID domain.AgentID) (string, error)
}

// TemplateRecommender returns catalog templates matching detected stacks and OS platform.
type TemplateRecommender interface {
	Recommend(ctx context.Context, stacks []string, osPlatform string) ([]domain.RecommendedTemplate, error)
}

// RecordDiscoveryResult is returned to the Agent after recording discovery.
type RecordDiscoveryResult struct {
	Recorded             bool                         `json:"recorded"`
	SupportedCount       int                          `json:"supported_count"`
	UnknownCount         int                          `json:"unknown_count"`
	RecommendedTemplates []domain.RecommendedTemplate `json:"recommended_templates"`
}

// RecordDiscoveryUseCase validates host stack discovery, computes recommended
// templates, persists the snapshot, and emits fleet.agent.discovery_updated.
type RecordDiscoveryUseCase struct {
	Store       DiscoveryStore
	Recommender TemplateRecommender
	OnUpdated   func(ctx context.Context, agentID domain.AgentID, discovery domain.AgentDiscovery)
	Now         func() time.Time
}

// Execute validates, enriches, stores, and broadcasts a host stack discovery report.
func (u RecordDiscoveryUseCase) Execute(ctx context.Context, agentID domain.AgentID, raw domain.AgentDiscovery) (RecordDiscoveryResult, error) {
	if ctx == nil || !agentID.Valid() {
		return RecordDiscoveryResult{}, domain.ErrInvalidDiscovery
	}
	if u.Store == nil {
		return RecordDiscoveryResult{}, domain.ErrEnrollmentUnavailable
	}
	nowFn := u.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	normalized, err := domain.NormalizeAndValidateDiscovery(raw, nowFn())
	if err != nil {
		return RecordDiscoveryResult{}, err
	}

	osPlatform := normalizePlatformOS(normalized.OS)
	if osPlatform == "" {
		if detectedOS, osErr := u.Store.LoadAgentOS(ctx, agentID); osErr == nil {
			osPlatform = normalizePlatformOS(detectedOS)
		}
	}

	supportedStacks := normalized.SupportedStacks()
	if u.Recommender != nil && len(supportedStacks) > 0 {
		if recs, recErr := u.Recommender.Recommend(ctx, supportedStacks, osPlatform); recErr == nil {
			slices.SortFunc(recs, func(a, b domain.RecommendedTemplate) int {
				if c := strings.Compare(a.Stack, b.Stack); c != 0 {
					return c
				}
				return strings.Compare(a.TemplateID, b.TemplateID)
			})
			normalized.RecommendedTemplates = recs
		}
	}

	if err := u.Store.SaveDiscovery(ctx, agentID, normalized); err != nil {
		return RecordDiscoveryResult{}, err
	}

	if u.OnUpdated != nil {
		u.OnUpdated(ctx, agentID, normalized)
	}

	supportedCount, unknownCount := 0, 0
	for _, s := range normalized.DetectedStacks {
		if s.Supported {
			supportedCount++
		} else {
			unknownCount++
		}
	}
	return RecordDiscoveryResult{
		Recorded:             true,
		SupportedCount:       supportedCount,
		UnknownCount:         unknownCount,
		RecommendedTemplates: normalized.RecommendedTemplates,
	}, nil
}

func normalizePlatformOS(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(lower, "win"):
		return "windows"
	case strings.Contains(lower, "linux"):
		return "linux"
	case strings.Contains(lower, "darwin") || strings.Contains(lower, "mac"):
		return "darwin"
	default:
		return ""
	}
}
