package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	configport "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	configcatalog "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/catalog"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/nats-io/nats.go/jetstream"
)

type catalogTemplateRecommender struct {
	catalog *configcatalog.EmbeddedRepository
}

func (r catalogTemplateRecommender) Recommend(ctx context.Context, stacks []string, osPlatform string) ([]domain.RecommendedTemplate, error) {
	if r.catalog == nil || len(stacks) == 0 {
		return nil, nil
	}
	page, err := r.catalog.ListTemplates(ctx, configport.TemplateListQuery{Limit: 100})
	if err != nil {
		return nil, err
	}
	wanted := make(map[string]bool, len(stacks))
	for _, s := range stacks {
		wanted[strings.ToLower(strings.TrimSpace(s))] = true
	}
	targetOS := strings.ToLower(strings.TrimSpace(osPlatform))
	var out []domain.RecommendedTemplate
	for _, tpl := range page.Items {
		if !wanted[strings.ToLower(strings.TrimSpace(tpl.Stack))] {
			continue
		}
		if !templateMatchesPlatform(tpl.Platforms, targetOS) {
			continue
		}
		out = append(out, domain.RecommendedTemplate{
			TemplateID: tpl.TemplateID,
			Name:       tpl.Name,
			Stack:      tpl.Stack,
			Signal:     tpl.Signal,
		})
	}
	return out, nil
}

func templateMatchesPlatform(platforms []string, targetOS string) bool {
	if len(platforms) == 0 {
		return true
	}
	if targetOS == "" {
		hasLinux := slices.ContainsFunc(platforms, func(p string) bool {
			return strings.EqualFold(strings.TrimSpace(p), "linux")
		})
		hasWindows := slices.ContainsFunc(platforms, func(p string) bool {
			return strings.EqualFold(strings.TrimSpace(p), "windows")
		})
		return hasLinux && hasWindows
	}
	return slices.ContainsFunc(platforms, func(p string) bool {
		return strings.EqualFold(strings.TrimSpace(p), targetOS)
	})
}

type natsUninstallEventPublisher struct {
	natsClient *platformnats.Client
}

func (p natsUninstallEventPublisher) PublishAgentUninstalled(ctx context.Context, evt port.UninstallEventRecord) error {
	if p.natsClient == nil {
		return nil
	}
	msg, err := platformnats.BuildAgentUninstalledEvent(platformnats.AgentUninstalledPayload{
		AgentID:      evt.AgentID,
		EnrollmentID: evt.EnrollmentID,
		NodeID:       evt.NodeID,
		Reason:       evt.Reason,
		AgentVersion: evt.AgentVersion,
		Purge:        evt.Purge,
	}, evt.OccurredAt)
	if err != nil {
		return err
	}
	pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return p.natsClient.PublishAgentUninstalled(pubCtx, msg)
}

func agentDiscoveryEmitFunc(natsClient *platformnats.Client, logger *slog.Logger) func(context.Context, domain.AgentID, domain.AgentDiscovery) {
	return func(ctx context.Context, agentID domain.AgentID, disc domain.AgentDiscovery) {
		if natsClient == nil {
			return
		}
		stacks := make([]platformnats.DiscoveryStackPayload, 0, len(disc.DetectedStacks))
		for _, s := range disc.DetectedStacks {
			stacks = append(stacks, platformnats.DiscoveryStackPayload{
				Stack:         s.Stack,
				Supported:     s.Supported,
				Source:        s.Source,
				Confidence:    s.Confidence,
				RuntimeEnv:    s.RuntimeEnv,
				Signals:       slices.Clone(s.Signals),
				RuleID:        s.RuleID,
				Priority:      s.Priority,
				TemplateHint:  s.TemplateHint,
				Name:          s.Name,
				Image:         s.Image,
				ContainerName: s.ContainerName,
				EndpointHint:  s.EndpointHint,
				Ports:         slices.Clone(s.Ports),
			})
		}
		recs := make([]platformnats.DiscoveryTemplateRef, 0, len(disc.RecommendedTemplates))
		for _, t := range disc.RecommendedTemplates {
			recs = append(recs, platformnats.DiscoveryTemplateRef{
				TemplateID: t.TemplateID,
				Name:       t.Name,
				Stack:      t.Stack,
				Signal:     t.Signal,
			})
		}
		msg, err := platformnats.BuildAgentDiscoveryEvent(platformnats.AgentDiscoveryData{
			AgentID:              agentID.String(),
			DockerAccess:         disc.DockerAccess,
			DetectedStacks:       stacks,
			RecommendedTemplates: recs,
		}, disc.ScannedAt)
		if err != nil {
			if logger != nil {
				logger.Warn("failed to build discovery updated event", "agent_id", agentID.String(), "error", err)
			}
			return
		}
		pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if pubErr := natsClient.PublishAgentDiscoveryUpdated(pubCtx, msg); pubErr != nil && logger != nil {
			logger.Warn("failed to publish fleet.agent.discovery_updated", "agent_id", agentID.String(), "error", pubErr)
		}
	}
}

func agentStaleEmitFunc(
	natsClient *platformnats.Client,
	audit func(context.Context, string, string, string, map[string]string),
	logger *slog.Logger,
) func(context.Context, domain.StaleAgentRecord) {
	return func(ctx context.Context, rec domain.StaleAgentRecord) {
		if audit != nil {
			audit(ctx, "fleet.agent.marked_stale", "fleet.agent", rec.AgentID, map[string]string{
				"stale_since": rec.StaleSince.UTC().Format(time.RFC3339Nano),
			})
		}
		if natsClient == nil {
			return
		}
		eventID := "stale:" + rec.AgentID + ":" + rec.StaleSince.UTC().Format(time.RFC3339Nano)
		payload, err := json.Marshal(map[string]any{
			"event_id":       eventID,
			"event_type":     platformnats.SubjectAgentStale,
			"schema_version": 1,
			"occurred_at":    rec.StaleSince.UTC().Format(time.RFC3339Nano),
			"data": map[string]any{
				"agent_id":     rec.AgentID,
				"last_seen_at": rec.LastSeenAt,
				"stale_since":  rec.StaleSince.UTC().Format(time.RFC3339Nano),
			},
		})
		if err != nil {
			if logger != nil {
				logger.Warn("failed to marshal fleet.agent.stale event", "agent_id", rec.AgentID, "error", err)
			}
			return
		}
		pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if _, pubErr := natsClient.JetStream().Publish(pubCtx, platformnats.SubjectAgentStale, payload, jetstream.WithMsgID(eventID)); pubErr != nil && logger != nil {
			logger.Warn("failed to publish fleet.agent.stale", "agent_id", rec.AgentID, "error", pubErr)
		}
	}
}
