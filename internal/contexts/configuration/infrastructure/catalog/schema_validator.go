// Package catalog provides embedded component catalog metadata, Copy-on-Create
// starter templates, schema validation, and 1-way deterministic Composer compilation.
package catalog

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

const maxSchemaDepth = 16

type jsonSchemaNode struct {
	Type                 string                     `json:"type,omitempty"`
	Required             []string                   `json:"required,omitempty"`
	Properties           map[string]*jsonSchemaNode `json:"properties,omitempty"`
	AdditionalProperties json.RawMessage            `json:"additionalProperties,omitempty"`
	Enum                 []any                      `json:"enum,omitempty"`
	Minimum              *float64                   `json:"minimum,omitempty"`
	Maximum              *float64                   `json:"maximum,omitempty"`
	MinLength            *int                       `json:"minLength,omitempty"`
	Items                *jsonSchemaNode            `json:"items,omitempty"`
}

func parseJSONSchema(raw string) (*jsonSchemaNode, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("schema JSON is empty")
	}
	var node jsonSchemaNode
	if err := json.Unmarshal([]byte(raw), &node); err != nil {
		return nil, fmt.Errorf("parse JSON schema: %w", err)
	}
	return &node, nil
}

// validateAgainstSchema checks value against a pure-Go JSON Schema subset.
// Unknown object properties return domain.ErrFallbackToRawYAML when fallbackOnExtra is true.
func validateAgainstSchema(schema *jsonSchemaNode, value any, path string, fallbackOnExtra bool) error {
	return validateNode(schema, value, path, 0, fallbackOnExtra)
}

func validateNode(schema *jsonSchemaNode, value any, path string, depth int, fallbackOnExtra bool) error {
	if schema == nil {
		return nil
	}
	if depth > maxSchemaDepth {
		return fmt.Errorf("%w: schema nesting exceeds depth %d at %s", domain.ErrInvalidConfig, maxSchemaDepth, path)
	}

	if err := checkType(schema.Type, value, path); err != nil {
		return err
	}
	if len(schema.Enum) > 0 && !containsJSONValue(schema.Enum, value) {
		return fmt.Errorf("%w: value at %s must be one of allowed enum options", domain.ErrInvalidConfig, path)
	}

	switch typed := value.(type) {
	case string:
		if schema.MinLength != nil && len([]rune(typed)) < *schema.MinLength {
			return fmt.Errorf("%w: %s must have length >= %d", domain.ErrInvalidConfig, path, *schema.MinLength)
		}
	case float64:
		if err := checkNumericBounds(schema, typed, path); err != nil {
			return err
		}
	case int:
		if err := checkNumericBounds(schema, float64(typed), path); err != nil {
			return err
		}
	case int64:
		if err := checkNumericBounds(schema, float64(typed), path); err != nil {
			return err
		}
	case map[string]any:
		return validateObjectNode(schema, typed, path, depth, fallbackOnExtra)
	case []any:
		if schema.Items != nil {
			for i, item := range typed {
				elemPath := fmt.Sprintf("%s[%d]", path, i)
				if err := validateNode(schema.Items, item, elemPath, depth+1, fallbackOnExtra); err != nil {
					return err
				}
			}
		}
	case []string:
		if schema.Items != nil {
			for i, item := range typed {
				elemPath := fmt.Sprintf("%s[%d]", path, i)
				if err := validateNode(schema.Items, item, elemPath, depth+1, fallbackOnExtra); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateObjectNode(schema *jsonSchemaNode, obj map[string]any, path string, depth int, fallbackOnExtra bool) error {
	for _, reqKey := range schema.Required {
		if _, ok := obj[reqKey]; !ok {
			return fmt.Errorf("%w: missing required field %s.%s", domain.ErrInvalidConfig, path, reqKey)
		}
	}
	allowExtra, extraSchema, err := parseAdditionalProperties(schema.AdditionalProperties)
	if err != nil {
		return fmt.Errorf("%w: invalid schema additionalProperties at %s: %v", domain.ErrInvalidConfig, path, err)
	}

	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	for _, key := range keys {
		childPath := path + "." + key
		val := obj[key]
		if propSchema, ok := schema.Properties[key]; ok {
			if err := validateNode(propSchema, val, childPath, depth+1, fallbackOnExtra); err != nil {
				return err
			}
			continue
		}
		if extraSchema != nil {
			if err := validateNode(extraSchema, val, childPath, depth+1, fallbackOnExtra); err != nil {
				return err
			}
			continue
		}
		if !allowExtra {
			if fallbackOnExtra {
				return domain.ErrFallbackToRawYAML(fmt.Sprintf("unsupported property %q at %s", key, path))
			}
			return fmt.Errorf("%w: unknown parameter %q at %s", domain.ErrInvalidRequest, key, path)
		}
	}
	return nil
}

func parseAdditionalProperties(raw json.RawMessage) (allow bool, subSchema *jsonSchemaNode, err error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return true, nil, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, nil, nil
	}
	var node jsonSchemaNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return false, nil, err
	}
	return true, &node, nil
}

func checkType(expected string, value any, path string) error {
	if expected == "" {
		return nil
	}
	switch expected {
	case "object":
		if _, ok := value.(map[string]any); !ok {
			return fmt.Errorf("%w: %s must be an object", domain.ErrInvalidConfig, path)
		}
	case "array":
		switch value.(type) {
		case []any, []string:
		default:
			return fmt.Errorf("%w: %s must be an array", domain.ErrInvalidConfig, path)
		}
	case "string":
		if _, ok := value.(string); !ok {
			return fmt.Errorf("%w: %s must be a string", domain.ErrInvalidConfig, path)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%w: %s must be a boolean", domain.ErrInvalidConfig, path)
		}
	case "integer":
		if !isWholeNumber(value) {
			return fmt.Errorf("%w: %s must be an integer", domain.ErrInvalidConfig, path)
		}
	case "number":
		if !isNumber(value) {
			return fmt.Errorf("%w: %s must be a number", domain.ErrInvalidConfig, path)
		}
	}
	return nil
}

func checkNumericBounds(schema *jsonSchemaNode, v float64, path string) error {
	if schema.Minimum != nil && v < *schema.Minimum {
		return fmt.Errorf("%w: %s must be >= %v", domain.ErrInvalidConfig, path, *schema.Minimum)
	}
	if schema.Maximum != nil && v > *schema.Maximum {
		return fmt.Errorf("%w: %s must be <= %v", domain.ErrInvalidConfig, path, *schema.Maximum)
	}
	return nil
}

func isNumber(v any) bool {
	switch v.(type) {
	case float64, int, int64:
		return true
	default:
		return false
	}
}

func isWholeNumber(v any) bool {
	switch n := v.(type) {
	case int, int64:
		return true
	case float64:
		return !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n
	default:
		return false
	}
}

func containsJSONValue(options []any, target any) bool {
	for _, opt := range options {
		if fmt.Sprintf("%T:%v", opt, opt) == fmt.Sprintf("%T:%v", target, target) {
			return true
		}
	}
	return false
}
