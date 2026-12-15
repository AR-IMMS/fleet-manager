package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

const maxBundleItems = 10

type instantiatedFragment struct {
	templateID         string
	doc                domain.ComposerDocument
	requiredComponents []domain.ComponentRef
}

// InstantiateBundle instantiates multiple starter integration templates and deterministically
// merges them into a single Copy-on-Create Composer JSON snapshot.
func (r *EmbeddedRepository) InstantiateBundle(ctx context.Context, items []port.TemplateBundleItem) (port.InstantiatedDraft, error) {
	if len(items) == 0 {
		return port.InstantiatedDraft{}, fmt.Errorf("%w: at least one template item is required", domain.ErrInvalidRequest)
	}
	if len(items) > maxBundleItems {
		return port.InstantiatedDraft{}, fmt.Errorf("%w: at most %d template items are allowed per bundle", domain.ErrInvalidRequest, maxBundleItems)
	}

	seenTemplates := make(map[string]struct{}, len(items))
	fragments := make([]instantiatedFragment, 0, len(items))
	var allRequired []domain.ComponentRef

	for idx, item := range items {
		tid := strings.TrimSpace(item.TemplateID)
		if tid == "" {
			return port.InstantiatedDraft{}, fmt.Errorf("%w: items[%d].template_id is required", domain.ErrInvalidRequest, idx)
		}
		if _, dup := seenTemplates[tid]; dup {
			return port.InstantiatedDraft{}, fmt.Errorf("%w: duplicate template_id %q in bundle", domain.ErrInvalidRequest, tid)
		}
		seenTemplates[tid] = struct{}{}

		inst, err := r.Instantiate(ctx, tid, item.ParamsJSON)
		if err != nil {
			return port.InstantiatedDraft{}, err
		}
		var doc domain.ComposerDocument
		if err := json.Unmarshal([]byte(inst.DraftJSON), &doc); err != nil {
			return port.InstantiatedDraft{}, fmt.Errorf("decode instantiated draft for %q: %w", tid, err)
		}
		fragments = append(fragments, instantiatedFragment{
			templateID:         tid,
			doc:                doc,
			requiredComponents: inst.RequiredComponents,
		})
		allRequired = append(allRequired, inst.RequiredComponents...)
	}

	extSlices := make([][]domain.ComposerComponent, len(fragments))
	procSlices := make([][]domain.ComposerComponent, len(fragments))
	expSlices := make([][]domain.ComposerComponent, len(fragments))
	for i, frag := range fragments {
		extSlices[i] = frag.doc.Extensions
		procSlices[i] = frag.doc.Processors
		expSlices[i] = frag.doc.Exporters
	}

	extensions, err := mergeSharedComponents(domain.KindExtension, extSlices)
	if err != nil {
		return port.InstantiatedDraft{}, err
	}
	processors, err := mergeSharedComponents(domain.KindProcessor, procSlices)
	if err != nil {
		return port.InstantiatedDraft{}, err
	}
	exporters, err := mergeSharedComponents(domain.KindExporter, expSlices)
	if err != nil {
		return port.InstantiatedDraft{}, err
	}

	receivers, pipelines, err := mergeReceiversAndPipelines(fragments)
	if err != nil {
		return port.InstantiatedDraft{}, err
	}

	mergedDoc := domain.ComposerDocument{
		SchemaVersion: domain.ComposerSchemaVersionV1,
		Extensions:    extensions,
		Receivers:     receivers,
		Processors:    processors,
		Exporters:     exporters,
		Pipelines:     pipelines,
	}
	encoded, err := json.Marshal(mergedDoc)
	if err != nil {
		return port.InstantiatedDraft{}, fmt.Errorf("encode merged bundle draft: %w", err)
	}

	return port.InstantiatedDraft{
		DraftJSON:          string(encoded),
		RequiredComponents: domain.CanonicalizeComponents(allRequired),
	}, nil
}

func mergeSharedComponents(kind string, groups [][]domain.ComposerComponent) ([]domain.ComposerComponent, error) {
	byID := make(map[string]domain.ComposerComponent)
	for _, group := range groups {
		for _, comp := range group {
			comp.Type = strings.TrimSpace(comp.Type)
			comp.Name = strings.TrimSpace(comp.Name)
			id := comp.ID()
			if existing, exists := byID[id]; exists {
				if !reflect.DeepEqual(normalizedConfigMap(existing.Config), normalizedConfigMap(comp.Config)) {
					return nil, fmt.Errorf("%w: conflicting %s %q across bundled templates", domain.ErrTemplateBundleConflict, kind, id)
				}
				continue
			}
			byID[id] = comp.Clone()
		}
	}
	return sortedComposerComponents(byID), nil
}

func mergeReceiversAndPipelines(fragments []instantiatedFragment) ([]domain.ComposerComponent, []domain.ComposerPipeline, error) {
	configsByID := make(map[string]map[string]any)
	conflictingIDs := make(map[string]bool)

	for _, frag := range fragments {
		for _, rec := range frag.doc.Receivers {
			rec.Type = strings.TrimSpace(rec.Type)
			rec.Name = strings.TrimSpace(rec.Name)
			id := rec.ID()
			cfg := normalizedConfigMap(rec.Config)
			if prevCfg, exists := configsByID[id]; exists {
				if !reflect.DeepEqual(prevCfg, cfg) {
					conflictingIDs[id] = true
				}
			} else {
				configsByID[id] = cfg
			}
		}
	}

	mergedReceivers := make(map[string]domain.ComposerComponent)
	mergedPipelines := make(map[string]domain.ComposerPipeline)

	for _, frag := range fragments {
		renameMap := make(map[string]string)
		for _, rec := range frag.doc.Receivers {
			rec.Type = strings.TrimSpace(rec.Type)
			rec.Name = strings.TrimSpace(rec.Name)
			origID := rec.ID()
			cloned := rec.Clone()
			if conflictingIDs[origID] {
				if cloned.Name == "" {
					cloned.Name = frag.templateID
				} else {
					cloned.Name = cloned.Name + "-" + frag.templateID
				}
				newID := cloned.ID()
				renameMap[origID] = newID
				if _, dup := mergedReceivers[newID]; dup {
					return nil, nil, fmt.Errorf("%w: duplicate renamed receiver %q", domain.ErrTemplateBundleConflict, newID)
				}
				mergedReceivers[newID] = cloned
				continue
			}
			if _, exists := mergedReceivers[origID]; !exists {
				mergedReceivers[origID] = cloned
			}
		}

		for _, p := range frag.doc.Pipelines {
			clonedP := p.Clone()
			for idx, rID := range clonedP.Receivers {
				trimmed := strings.TrimSpace(rID)
				if renamed, ok := renameMap[trimmed]; ok {
					clonedP.Receivers[idx] = renamed
				} else {
					clonedP.Receivers[idx] = trimmed
				}
			}
			baseName := strings.TrimSpace(clonedP.Name)
			if baseName == "" {
				clonedP.Name = frag.templateID
			} else {
				clonedP.Name = baseName + "-" + frag.templateID
			}
			pid := clonedP.ID()
			if _, dup := mergedPipelines[pid]; dup {
				return nil, nil, fmt.Errorf("%w: duplicate pipeline %q in bundle", domain.ErrTemplateBundleConflict, pid)
			}
			mergedPipelines[pid] = clonedP
		}
	}

	pipelinesOut := make([]domain.ComposerPipeline, 0, len(mergedPipelines))
	for _, pid := range sortedMapKeys(mergedPipelines) {
		pipelinesOut = append(pipelinesOut, mergedPipelines[pid])
	}
	return sortedComposerComponents(mergedReceivers), pipelinesOut, nil
}

func sortedComposerComponents(byID map[string]domain.ComposerComponent) []domain.ComposerComponent {
	if len(byID) == 0 {
		return nil
	}
	out := make([]domain.ComposerComponent, 0, len(byID))
	for _, id := range sortedMapKeys(byID) {
		out = append(out, byID[id])
	}
	slices.SortFunc(out, func(a, b domain.ComposerComponent) int {
		return strings.Compare(a.ID(), b.ID())
	})
	return out
}

func normalizedConfigMap(cfg map[string]any) map[string]any {
	if cfg == nil {
		return map[string]any{}
	}
	return cfg
}
