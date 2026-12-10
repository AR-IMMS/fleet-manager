// Package yamlparse implements OTel YAML component extraction and secret inspection.
package yamlparse

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"gopkg.in/yaml.v3"
)

// Extractor parses normalized OTel YAML ASTs into canonical ComponentRef slices.
type Extractor struct{}

// NewExtractor constructs an OTel YAML ComponentExtractor.
func NewExtractor() Extractor {
	return Extractor{}
}

// Extract collects receivers, processors, exporters, connectors, and extensions
// referenced in service.pipelines and service.extensions. Components declared under
// the top-level connectors: block are classified with kind "connector".
func (Extractor) Extract(normalizedYAML string) ([]domain.ComponentRef, error) {
	root, err := parseSingleYAMLDocument(normalizedYAML)
	if err != nil {
		return nil, err
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: root YAML document must be a mapping", domain.ErrInvalidConfig)
	}

	declaredConnectors := collectMappingKeys(findMappingValue(root, "connectors"))
	serviceNode := findMappingValue(root, "service")
	if serviceNode == nil || serviceNode.Kind != yaml.MappingNode {
		return nil, nil
	}

	var refs []domain.ComponentRef

	if extNode := findMappingValue(serviceNode, "extensions"); extNode != nil {
		if extNode.Kind != yaml.SequenceNode {
			return nil, fmt.Errorf("%w: service.extensions must be a sequence", domain.ErrInvalidConfig)
		}
		for _, item := range extNode.Content {
			typ, ok := componentFactoryType(item)
			if !ok {
				return nil, fmt.Errorf("%w: invalid extension identifier in service.extensions", domain.ErrInvalidConfig)
			}
			refs = append(refs, domain.ComponentRef{Kind: domain.KindExtension, Type: typ})
		}
	}

	pipelinesNode := findMappingValue(serviceNode, "pipelines")
	if pipelinesNode == nil {
		return domain.CanonicalizeComponents(refs), nil
	}
	if pipelinesNode.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: service.pipelines must be a mapping", domain.ErrInvalidConfig)
	}

	for i := 0; i+1 < len(pipelinesNode.Content); i += 2 {
		pipelineBody := pipelinesNode.Content[i+1]
		if pipelineBody.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%w: pipeline entry must be a mapping", domain.ErrInvalidConfig)
		}
		refs = appendPipelineSection(refs, findMappingValue(pipelineBody, "receivers"), domain.KindReceiver, declaredConnectors)
		refs = appendPipelineSection(refs, findMappingValue(pipelineBody, "processors"), domain.KindProcessor, nil)
		refs = appendPipelineSection(refs, findMappingValue(pipelineBody, "exporters"), domain.KindExporter, declaredConnectors)
	}

	return domain.CanonicalizeComponents(refs), nil
}

func appendPipelineSection(
	refs []domain.ComponentRef,
	seqNode *yaml.Node,
	defaultKind string,
	declaredConnectors map[string]struct{},
) []domain.ComponentRef {
	if seqNode == nil || seqNode.Kind != yaml.SequenceNode {
		return refs
	}
	for _, item := range seqNode.Content {
		if item.Kind != yaml.ScalarNode {
			continue
		}
		id := strings.TrimSpace(item.Value)
		typ, _, _ := strings.Cut(id, "/")
		typ = strings.TrimSpace(typ)
		if typ == "" {
			continue
		}
		kind := defaultKind
		if _, isConnector := declaredConnectors[id]; isConnector {
			kind = domain.KindConnector
		}
		refs = append(refs, domain.ComponentRef{Kind: kind, Type: typ})
	}
	return refs
}

func componentFactoryType(node *yaml.Node) (string, bool) {
	if node == nil || node.Kind != yaml.ScalarNode {
		return "", false
	}
	typ, _, _ := strings.Cut(strings.TrimSpace(node.Value), "/")
	typ = strings.TrimSpace(typ)
	return typ, typ != ""
}

func parseSingleYAMLDocument(raw string) (*yaml.Node, error) {
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: empty YAML document", domain.ErrInvalidConfig)
		}
		return nil, fmt.Errorf("%w: invalid YAML syntax: %v", domain.ErrInvalidConfig, err)
	}
	var trailing yaml.Node
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: multiple YAML documents are not supported", domain.ErrInvalidConfig)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, fmt.Errorf("%w: malformed YAML document", domain.ErrInvalidConfig)
	}
	return doc.Content[0], nil
}

func findMappingValue(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func collectMappingKeys(mapping *yaml.Node) map[string]struct{} {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	keys := make(map[string]struct{}, len(mapping.Content)/2)
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key := strings.TrimSpace(mapping.Content[i].Value)
		if key != "" {
			keys[key] = struct{}{}
		}
	}
	return keys
}
