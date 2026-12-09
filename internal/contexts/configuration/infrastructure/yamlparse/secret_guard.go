package yamlparse

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"gopkg.in/yaml.v3"
)

var (
	confmapRefPattern    = regexp.MustCompile(`\$\{([A-Za-z0-9_.-]+):([^}]*)\}`)
	envVarNamePattern    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	pemKeyPattern        = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	authHeaderLiteralPat = regexp.MustCompile(`(?i)^(bearer|basic|token)\s+\S+`)
	dsnPasswordPattern   = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*://[^/:@\s]+:([^/@\s]+)@`)
)

var sensitiveExactKeys = map[string]struct{}{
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

var sensitiveSuffixes = []string{
	"password",
	"passwd",
	"secret",
	"token",
	"apikey",
	"privatekey",
	"accesskey",
}

const (
	maxYAMLWalkDepth    = 64
	maxYAMLVisitedNodes = 10000
)

// SecretGuard walks OTel YAML ASTs to allow only ${env:VAR} confmap references
// and reject plaintext secret literals without echoing sensitive values.
type SecretGuard struct{}

// NewSecretGuard constructs an AST-based SecretGuard.
func NewSecretGuard() SecretGuard {
	return SecretGuard{}
}

// Check inspects normalized YAML and returns sorted unique referenced ${env:VAR} names.
func (SecretGuard) Check(normalizedYAML string) ([]string, error) {
	root, err := parseSingleYAMLDocument(normalizedYAML)
	if err != nil {
		return nil, err
	}
	envSet := make(map[string]struct{})
	visited := 0
	if err := inspectNode(root, "", "", envSet, 0, &visited); err != nil {
		return nil, err
	}
	if len(envSet) == 0 {
		return nil, nil
	}
	vars := make([]string, 0, len(envSet))
	for name := range envSet {
		vars = append(vars, name)
	}
	slices.Sort(vars)
	return vars, nil
}

func inspectNode(node *yaml.Node, path, lastKey string, envSet map[string]struct{}, depth int, visited *int) error {
	if node == nil {
		return nil
	}
	if depth > maxYAMLWalkDepth {
		return fmt.Errorf("%w: YAML nesting depth exceeds maximum of %d at %s", domain.ErrInvalidConfig, maxYAMLWalkDepth, path)
	}
	*visited++
	if *visited > maxYAMLVisitedNodes {
		return fmt.Errorf("%w: YAML expanded node count exceeds maximum of %d", domain.ErrInvalidConfig, maxYAMLVisitedNodes)
	}
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := strings.TrimSpace(node.Content[i].Value)
			nextPath := k
			if path != "" {
				nextPath = path + "." + k
			}
			if err := inspectNode(node.Content[i+1], nextPath, k, envSet, depth+1, visited); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for idx, item := range node.Content {
			nextPath := fmt.Sprintf("%s[%d]", path, idx)
			if err := inspectNode(item, nextPath, lastKey, envSet, depth+1, visited); err != nil {
				return err
			}
		}
	case yaml.AliasNode:
		return inspectNode(node.Alias, path, lastKey, envSet, depth+1, visited)
	case yaml.ScalarNode:
		return inspectScalar(node.Value, path, lastKey, envSet)
	}
	return nil
}

func inspectScalar(value, path, lastKey string, envSet map[string]struct{}) error {
	if err := validateConfmapRefs(value, path, envSet); err != nil {
		return err
	}
	if pemKeyPattern.MatchString(value) {
		return domain.ErrSecretLiteralDetected(path)
	}
	if isSensitiveKey(lastKey) {
		if !isSafeSensitiveValue(value) {
			return domain.ErrSecretLiteralDetected(path)
		}
		return nil
	}
	if hasLiteralAuthHeader(value) || hasLiteralDSNPassword(value) {
		return domain.ErrSecretLiteralDetected(path)
	}
	return nil
}

func validateConfmapRefs(value, path string, envSet map[string]struct{}) error {
	matches := confmapRefPattern.FindAllStringSubmatch(value, -1)
	for _, m := range matches {
		scheme := strings.TrimSpace(m[1])
		rest := m[2]
		if scheme != "env" {
			return fmt.Errorf("%w: scheme %q at %s is not permitted; only ${env:VAR} is allowed", domain.ErrUnsupportedConfmapScheme, scheme, path)
		}
		varName, _, _ := strings.Cut(rest, ":-")
		if !envVarNamePattern.MatchString(varName) {
			return fmt.Errorf("%w: invalid environment variable name %q at %s", domain.ErrInvalidConfig, varName, path)
		}
		envSet[varName] = struct{}{}
	}
	return nil
}

func isSensitiveKey(key string) bool {
	norm := normalizeKey(key)
	if norm == "" {
		return false
	}
	if _, ok := sensitiveExactKeys[norm]; ok {
		return true
	}
	for _, suffix := range sensitiveSuffixes {
		if strings.HasSuffix(norm, suffix) {
			return true
		}
	}
	return false
}

func normalizeKey(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	for _, r := range strings.ToLower(key) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isSafeSensitiveValue allows empty strings, pure ${env:VAR} references (with
// optional Bearer/Basic/Token prefix), or DSN URIs whose password segment is a
// pure ${env:VAR} reference, provided no literal default is embedded.
func isSafeSensitiveValue(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true
	}
	if m := dsnPasswordPattern.FindStringSubmatch(trimmed); len(m) == 2 {
		return isPureEnvRefWithoutLiteralDefault(m[1])
	}
	for _, prefix := range []string{"Bearer ", "bearer ", "Basic ", "basic ", "Token ", "token "} {
		if strings.HasPrefix(trimmed, prefix) {
			trimmed = strings.TrimSpace(trimmed[len(prefix):])
			break
		}
	}
	return isPureEnvRefWithoutLiteralDefault(trimmed)
}

func isPureEnvRefWithoutLiteralDefault(s string) bool {
	if !strings.HasPrefix(s, "${env:") || !strings.HasSuffix(s, "}") {
		return false
	}
	inner := s[len("${env:") : len(s)-1]
	if strings.Contains(inner, "}") || strings.Contains(inner, "{") {
		return false
	}
	varName, defaultVal, hasDefault := strings.Cut(inner, ":-")
	if !envVarNamePattern.MatchString(varName) {
		return false
	}
	if hasDefault && strings.TrimSpace(defaultVal) != "" {
		return false
	}
	return true
}

func hasLiteralAuthHeader(value string) bool {
	trimmed := strings.TrimSpace(value)
	if !authHeaderLiteralPat.MatchString(trimmed) {
		return false
	}
	fields := strings.Fields(trimmed)
	if len(fields) != 2 {
		return true
	}
	return !isPureEnvRefWithoutLiteralDefault(fields[1])
}

func hasLiteralDSNPassword(value string) bool {
	m := dsnPasswordPattern.FindStringSubmatch(strings.TrimSpace(value))
	if len(m) != 2 {
		return false
	}
	return !isPureEnvRefWithoutLiteralDefault(m[1])
}
