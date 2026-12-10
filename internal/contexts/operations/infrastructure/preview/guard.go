// Package preview enforces sandbox YAML guards and executes isolated zero-network previews.
package preview

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	"gopkg.in/yaml.v3"
)

var (
	confmapRefPattern    = regexp.MustCompile(`\$\{([A-Za-z0-9_.-]+):([^}]*)\}`)
	envVarNamePattern    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	pemKeyPattern        = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	authHeaderLiteralPat = regexp.MustCompile(`(?i)^(bearer|basic|token)\s+\S+`)
	dsnPasswordPattern   = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*://[^/:@\s]+:([^/@\s]+)@`)
)

var forbiddenStatefulProcessors = map[string]struct{}{
	"groupbytrace":      {},
	"groupbyattrs":      {},
	"tail_sampling":     {},
	"cumulativetodelta": {},
	"deltatocumulative": {},
	"spanmetrics":       {},
	"servicegraph":      {},
	"count":             {},
	"routing":           {},
}

var forbiddenDraftIDs = map[string]struct{}{
	"arimms_snapshot":    {},
	"arimms_preview_in":  {},
	"arimms_preview_out": {},
}

var sensitiveKeys = map[string]struct{}{
	"password":         {},
	"passwd":           {},
	"secret":           {},
	"token":            {},
	"apikey":           {},
	"accesskey":        {},
	"privatekey":       {},
	"clientsecret":     {},
	"authorization":    {},
	"xapikey":          {},
	"credential":       {},
	"credentials":      {},
	"bearertoken":      {},
	"dsn":              {},
	"connectionstring": {},
}

type validatedDraft struct {
	processorIDs  []string
	processorsAST *yaml.Node
	envVarNames   []string
}

// inspectDraftProcessorYAML verifies that draftYAML declares only stateless OTel processors,
// rejects full-pipeline/network blocks and plaintext secrets, and returns the ordered processor IDs.
func inspectDraftProcessorYAML(normalizedYAML string) (validatedDraft, error) {
	root, err := parseSingleYAMLMapping(normalizedYAML)
	if err != nil {
		return validatedDraft{}, err
	}

	var processorsNode *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		key := strings.TrimSpace(root.Content[i].Value)
		if key != "processors" {
			return validatedDraft{}, domain.ErrFullPipelineSandboxReplay(fmt.Sprintf("top-level %q block is forbidden", key))
		}
		processorsNode = root.Content[i+1]
	}

	if processorsNode == nil || processorsNode.Kind != yaml.MappingNode || len(processorsNode.Content) == 0 {
		return validatedDraft{}, fmt.Errorf("%w: draft_processor_yaml must contain a non-empty processors map", domain.ErrInvalidDraftYAML)
	}

	envSet := make(map[string]struct{})
	if err := inspectSecretsAST(processorsNode, envSet); err != nil {
		return validatedDraft{}, err
	}

	procIDs := make([]string, 0, len(processorsNode.Content)/2)
	for i := 0; i+1 < len(processorsNode.Content); i += 2 {
		id := strings.TrimSpace(processorsNode.Content[i].Value)
		if id == "" {
			return validatedDraft{}, fmt.Errorf("%w: empty processor identifier", domain.ErrInvalidDraftYAML)
		}
		typ, _, _ := strings.Cut(id, "/")
		typ = strings.TrimSpace(typ)
		if _, blocked := forbiddenDraftIDs[typ]; blocked {
			return validatedDraft{}, domain.ErrFullPipelineSandboxReplay(fmt.Sprintf("internal component %q is forbidden", id))
		}
		if _, stateful := forbiddenStatefulProcessors[typ]; stateful {
			return validatedDraft{}, domain.ErrStatefulMultiBatchPreview(fmt.Sprintf("processor %q is stateful/multi-batch", id))
		}
		procIDs = append(procIDs, id)
	}

	var envVars []string
	for k := range envSet {
		envVars = append(envVars, k)
	}
	slices.Sort(envVars)

	return validatedDraft{
		processorIDs:  procIDs,
		processorsAST: processorsNode,
		envVarNames:   envVars,
	}, nil
}

func parseSingleYAMLMapping(raw string) (*yaml.Node, error) {
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: empty YAML document", domain.ErrInvalidDraftYAML)
		}
		return nil, fmt.Errorf("%w: invalid YAML syntax: %v", domain.ErrInvalidDraftYAML, err)
	}
	var trailing yaml.Node
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: multiple YAML documents are not supported", domain.ErrInvalidDraftYAML)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: draft YAML must be a mapping", domain.ErrInvalidDraftYAML)
	}
	return doc.Content[0], nil
}

const (
	maxDraftYAMLDepth        = 64
	maxDraftYAMLVisitedNodes = 10000
)

func inspectSecretsAST(node *yaml.Node, envSet map[string]struct{}) error {
	visited := 0
	return walkSecrets(node, "", "", envSet, 0, &visited)
}

func walkSecrets(node *yaml.Node, path, lastKey string, envSet map[string]struct{}, depth int, visited *int) error {
	if node == nil {
		return nil
	}
	if depth > maxDraftYAMLDepth {
		return fmt.Errorf("%w: YAML nesting depth exceeds maximum of %d at %s", domain.ErrInvalidDraftYAML, maxDraftYAMLDepth, path)
	}
	*visited++
	if *visited > maxDraftYAMLVisitedNodes {
		return fmt.Errorf("%w: YAML expanded node count exceeds maximum of %d", domain.ErrInvalidDraftYAML, maxDraftYAMLVisitedNodes)
	}
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := strings.TrimSpace(node.Content[i].Value)
			nextPath := k
			if path != "" {
				nextPath = path + "." + k
			}
			if err := walkSecrets(node.Content[i+1], nextPath, k, envSet, depth+1, visited); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for idx, item := range node.Content {
			if err := walkSecrets(item, fmt.Sprintf("%s[%d]", path, idx), lastKey, envSet, depth+1, visited); err != nil {
				return err
			}
		}
	case yaml.AliasNode:
		return walkSecrets(node.Alias, path, lastKey, envSet, depth+1, visited)
	case yaml.ScalarNode:
		return checkScalarSecret(node.Value, path, lastKey, envSet)
	}
	return nil
}

func checkScalarSecret(value, path, lastKey string, envSet map[string]struct{}) error {
	for _, m := range confmapRefPattern.FindAllStringSubmatch(value, -1) {
		scheme := strings.TrimSpace(m[1])
		if scheme != "env" {
			return fmt.Errorf("%w: disallowed confmap scheme %q at %s", domain.ErrInvalidDraftYAML, scheme, path)
		}
		varName, _, _ := strings.Cut(m[2], ":-")
		if !envVarNamePattern.MatchString(varName) {
			return fmt.Errorf("%w: invalid env reference %q at %s", domain.ErrInvalidDraftYAML, varName, path)
		}
		envSet[varName] = struct{}{}
	}
	if pemKeyPattern.MatchString(value) || authHeaderLiteralPat.MatchString(strings.TrimSpace(value)) {
		if !isEnvWrappedAuthHeader(strings.TrimSpace(value)) {
			return fmt.Errorf("%w: plaintext secret literal forbidden at %s", domain.ErrInvalidDraftYAML, path)
		}
	}
	if m := dsnPasswordPattern.FindStringSubmatch(strings.TrimSpace(value)); len(m) == 2 && !isPureEnvRef(m[1]) {
		return fmt.Errorf("%w: plaintext DSN secret forbidden at %s", domain.ErrInvalidDraftYAML, path)
	}
	if _, sens := sensitiveKeys[normalizeKey(lastKey)]; sens {
		trimmed := strings.TrimSpace(value)
		if trimmed != "" && !isPureEnvRef(trimmed) && !isEnvWrappedAuthHeader(trimmed) {
			return fmt.Errorf("%w: plaintext secret literal forbidden at %s", domain.ErrInvalidDraftYAML, path)
		}
	}
	return nil
}

func normalizeKey(key string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(key) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isEnvWrappedAuthHeader(s string) bool {
	fields := strings.Fields(s)
	return len(fields) == 2 && isPureEnvRef(fields[1])
}

func isPureEnvRef(s string) bool {
	if !strings.HasPrefix(s, "${env:") || !strings.HasSuffix(s, "}") {
		return false
	}
	inner := s[len("${env:") : len(s)-1]
	if strings.Contains(inner, "{") || strings.Contains(inner, "}") {
		return false
	}
	varName, defaultVal, hasDefault := strings.Cut(inner, ":-")
	return envVarNamePattern.MatchString(varName) && (!hasDefault || strings.TrimSpace(defaultVal) == "")
}
