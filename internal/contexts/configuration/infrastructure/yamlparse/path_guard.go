package yamlparse

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"gopkg.in/yaml.v3"
)

const collectorStorageEnvRef = "${env:AR_IMMS_COLLECTOR_STORAGE_DIR}"

var forbiddenEnvVarsInFilelog = []string{
	"${env:AR_IMMS_OTLP_TOKEN_FILE}",
	"${env:AR_IMMS_OTLP_CA_FILE}",
	"${env:AR_IMMS_COLLECTOR_STORAGE_DIR}",
}

var blockedLinuxPrefixes = []string{
	"/etc/shadow",
	"/etc/gshadow",
	"/etc/passwd",
	"/etc/sudoers",
	"/etc/ssl/private",
	"/etc/ssh",
	"/root",
	"/proc",
	"/sys",
	"/dev",
	"/var/lib/ar-imms/telemetry-agent/credentials",
	"/var/lib/ar-imms-agent/credentials",
}

var blockedWindowsPrefixes = []string{
	"c:/windows/system32/config",
	"c:/programdata/ar-imms/telemetry agent/credentials",
	"c:/programdata/ar-imms-agent/credentials",
}

// PathGuard walks OTel YAML ASTs to enforce host filesystem path safety on
// file_log/filelog receivers and file_storage extensions.
type PathGuard struct{}

// NewPathGuard constructs an AST-based PathGuard.
func NewPathGuard() PathGuard {
	return PathGuard{}
}

// Check rejects unsafe file_log paths/globs and confines file_storage.directory
// to ${env:AR_IMMS_COLLECTOR_STORAGE_DIR}.
func (PathGuard) Check(normalizedYAML string) error {
	root, err := parseSingleYAMLDocument(normalizedYAML)
	if err != nil {
		return err
	}
	if root.Kind != yaml.MappingNode {
		return nil
	}

	if receivers := findMappingValue(root, "receivers"); receivers != nil && receivers.Kind == yaml.MappingNode {
		if err := inspectFilelogReceivers(receivers); err != nil {
			return err
		}
	}
	if extensions := findMappingValue(root, "extensions"); extensions != nil && extensions.Kind == yaml.MappingNode {
		if err := inspectFileStorageExtensions(extensions); err != nil {
			return err
		}
	}
	return nil
}

func inspectFilelogReceivers(receivers *yaml.Node) error {
	for i := 0; i+1 < len(receivers.Content); i += 2 {
		compID := strings.TrimSpace(receivers.Content[i].Value)
		if !isComponentType(compID, "file_log") && !isComponentType(compID, "filelog") {
			continue
		}
		cfg := derefAlias(receivers.Content[i+1])
		if cfg == nil || cfg.Kind != yaml.MappingNode {
			continue
		}
		for _, field := range []string{"include", "exclude"} {
			seq := derefAlias(findMappingValue(cfg, field))
			if seq == nil {
				continue
			}
			keyPath := fmt.Sprintf("receivers.%s.%s", compID, field)
			if seq.Kind != yaml.SequenceNode {
				return fmt.Errorf("%w: %s must be a path list", domain.ErrInvalidConfig, keyPath)
			}
			for idx, item := range seq.Content {
				item = derefAlias(item)
				if item == nil || item.Kind != yaml.ScalarNode {
					return fmt.Errorf("%w: %s[%d] must be a string path", domain.ErrInvalidConfig, keyPath, idx)
				}
				if err := validateFilelogPattern(item.Value, fmt.Sprintf("%s[%d]", keyPath, idx)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func inspectFileStorageExtensions(extensions *yaml.Node) error {
	for i := 0; i+1 < len(extensions.Content); i += 2 {
		compID := strings.TrimSpace(extensions.Content[i].Value)
		if !isComponentType(compID, "file_storage") {
			continue
		}
		cfg := derefAlias(extensions.Content[i+1])
		keyPath := fmt.Sprintf("extensions.%s.directory", compID)
		if cfg == nil || cfg.Kind != yaml.MappingNode {
			return fmt.Errorf("%w: %s is required and must reside under %s", domain.ErrUnsafePathDetected, keyPath, collectorStorageEnvRef)
		}
		dirNode := derefAlias(findMappingValue(cfg, "directory"))
		if dirNode == nil || dirNode.Kind != yaml.ScalarNode {
			return fmt.Errorf("%w: %s is required and must reside under %s", domain.ErrUnsafePathDetected, keyPath, collectorStorageEnvRef)
		}
		if err := validateFileStorageDirectory(dirNode.Value, keyPath); err != nil {
			return err
		}
	}
	return nil
}

func validateFilelogPattern(raw, keyPath string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%w: empty path at %s", domain.ErrUnsafePathDetected, keyPath)
	}
	lower := strings.ToLower(trimmed)
	for _, forbiddenEnv := range forbiddenEnvVarsInFilelog {
		if strings.Contains(lower, strings.ToLower(forbiddenEnv)) {
			return fmt.Errorf("%w: sensitive env reference %s at %s", domain.ErrUnsafePathDetected, forbiddenEnv, keyPath)
		}
	}
	slash := strings.ReplaceAll(lower, "\\", "/")
	if hasTraversalSegment(slash) {
		return fmt.Errorf("%w: path traversal is forbidden at %s", domain.ErrUnsafePathDetected, keyPath)
	}
	cleaned := cleanKeepDrive(slash)
	if isOverlyBroadGlob(cleaned) {
		return fmt.Errorf("%w: overly broad glob at %s", domain.ErrUnsafePathDetected, keyPath)
	}
	for _, prefix := range blockedLinuxPrefixes {
		if matchesBlockedPrefix(cleaned, prefix) {
			return fmt.Errorf("%w: protected path at %s", domain.ErrUnsafePathDetected, keyPath)
		}
	}
	for _, prefix := range blockedWindowsPrefixes {
		if matchesBlockedPrefix(cleaned, prefix) {
			return fmt.Errorf("%w: protected Windows path at %s", domain.ErrUnsafePathDetected, keyPath)
		}
	}
	if strings.HasPrefix(cleaned, "c:/users/") && containsPathSegment(cleaned, "appdata") {
		return fmt.Errorf("%w: protected Windows user AppData path at %s", domain.ErrUnsafePathDetected, keyPath)
	}
	return nil
}

func validateFileStorageDirectory(raw, keyPath string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%w: %s cannot be empty", domain.ErrUnsafePathDetected, keyPath)
	}
	if trimmed == collectorStorageEnvRef {
		return nil
	}
	if !strings.HasPrefix(trimmed, collectorStorageEnvRef) {
		return fmt.Errorf("%w: %s must equal or be a direct subdirectory of %s", domain.ErrUnsafePathDetected, keyPath, collectorStorageEnvRef)
	}
	rest := trimmed[len(collectorStorageEnvRef):]
	if rest == "" {
		return nil
	}
	if rest[0] != '/' && rest[0] != '\\' {
		return fmt.Errorf("%w: invalid subpath separator at %s", domain.ErrUnsafePathDetected, keyPath)
	}
	sub := strings.ReplaceAll(rest[1:], "\\", "/")
	if sub == "" || strings.Contains(sub, "${") || hasTraversalSegment(sub) {
		return fmt.Errorf("%w: unsafe subpath at %s", domain.ErrUnsafePathDetected, keyPath)
	}
	for _, seg := range strings.Split(sub, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: invalid subpath segment at %s", domain.ErrUnsafePathDetected, keyPath)
		}
	}
	return nil
}

func isComponentType(compID, expectedType string) bool {
	typ, _, _ := strings.Cut(compID, "/")
	return strings.TrimSpace(typ) == expectedType
}

func derefAlias(node *yaml.Node) *yaml.Node {
	for depth := 0; node != nil && node.Kind == yaml.AliasNode && depth < 16; depth++ {
		node = node.Alias
	}
	return node
}

func hasTraversalSegment(slashPath string) bool {
	return slices.Contains(strings.Split(slashPath, "/"), "..")
}

func cleanKeepDrive(slashPath string) string {
	if len(slashPath) >= 2 && slashPath[1] == ':' && slashPath[0] >= 'a' && slashPath[0] <= 'z' {
		drive := slashPath[:2]
		rest := slashPath[2:]
		if !strings.HasPrefix(rest, "/") {
			rest = "/" + rest
		}
		return drive + path.Clean(rest)
	}
	return path.Clean(slashPath)
}

func isOverlyBroadGlob(cleaned string) bool {
	switch cleaned {
	case "/", "/*", "/**", "/etc", "/etc/*", "/etc/**", "c:/", "c:/*", "c:/**":
		return true
	}
	return false
}

func matchesBlockedPrefix(cleaned, prefix string) bool {
	if cleaned == prefix || strings.HasPrefix(cleaned, prefix+"/") {
		return true
	}
	// Block wildcard patterns like /etc/shadow* or c:/windows/system32/config*
	if strings.HasPrefix(cleaned, prefix+"*") {
		return true
	}
	return false
}

func containsPathSegment(cleaned, target string) bool {
	return slices.Contains(strings.Split(cleaned, "/"), target)
}
