package domain

import (
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

const (
	MaxSelectorKeys           = 16
	MaxPolicyNameLen          = 128
	DefaultDriftSweepInterval = 30 * time.Second
)

var (
	ErrPolicyNotFound     = errors.New("rollout policy not found")
	ErrPolicyNameConflict = errors.New("rollout policy name already exists")
)

// BRANCH[G07-P01-PolicyPriorityAndMergeEngine] rejects numeric priority ordering or multi-policy YAML merge.
func ErrPolicyPriorityAndMerge() error {
	return brancherr.NewDeferred(
		"POLICY_PRIORITY_MERGE_DEFERRED",
		"BRANCH[G07-P01-PolicyPriorityAndMergeEngine]",
		"policy priority weights and YAML merge engine are deferred; deterministic specificity tie-breaking applies",
	)
}

// BRANCH[G07-P01-ComplexCELSelector] rejects CEL expression selectors in favor of exact-match key-value selectors.
func ErrComplexCELSelector() error {
	return brancherr.NewDeferred(
		"COMPLEX_CEL_SELECTOR_DEFERRED",
		"BRANCH[G07-P01-ComplexCELSelector]",
		"CEL policy selectors are deferred; supply an exact-match key-value selector",
	)
}

// BRANCH[G07-P02-CustomRemediationScripts] rejects arbitrary remediation scripts during drift recovery.
func ErrCustomRemediationScripts() error {
	return brancherr.NewDeferred(
		"CUSTOM_REMEDIATION_SCRIPTS_DEFERRED",
		"BRANCH[G07-P02-CustomRemediationScripts]",
		"custom remediation scripts are deferred; drift recovery uses native OpAMP RemoteConfig",
	)
}

// Policy maps Agent selector labels and optional CEL expression to one validated Configuration Revision.
type Policy struct {
	PolicyID          string
	Name              string
	Selector          map[string]string
	SelectorCEL       string
	Priority          int32
	DesiredRevisionID string
	Enabled           bool
	CreatedBy         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// AgentLabels carries normalized selector attributes for exact-match and CEL Policy matching.
type AgentLabels struct {
	AgentID  string
	OS       string
	Arch     string
	Env      string
	Hostname string
	HostTags map[string]string
}

// Matches returns true iff all exact-match pairs and any CEL expression match the Agent's labels.
func (p Policy) Matches(labels AgentLabels) bool {
	if !p.Enabled || (len(p.Selector) == 0 && strings.TrimSpace(p.SelectorCEL) == "") {
		return false
	}
	for k, expected := range p.Selector {
		var actual string
		switch k {
		case "os":
			actual = labels.OS
		case "env":
			actual = labels.Env
		default:
			actual = labels.HostTags[k]
		}
		if actual == "" || actual != expected {
			return false
		}
	}
	if celExpr := strings.TrimSpace(p.SelectorCEL); celExpr != "" {
		ok, err := EvalSelectorCEL(celExpr, labels)
		if err != nil || !ok {
			return false
		}
	}
	return true
}

func (p Policy) specificity() int {
	score := len(p.Selector)
	if strings.TrimSpace(p.SelectorCEL) != "" {
		score++
	}
	return score
}

// ValidatePriority checks that Policy priority falls within [MinPolicyPriority, MaxPolicyPriority].
func ValidatePriority(priority int32) error {
	if priority < MinPolicyPriority || priority > MaxPolicyPriority {
		return fmt.Errorf("%w: priority must be between %d and %d", ErrInvalidRequest, MinPolicyPriority, MaxPolicyPriority)
	}
	return nil
}

// ValidateSelector validates exact-match selector constraints (1..16 keys, non-empty ASCII keys & values).
func ValidateSelector(selector map[string]string) (map[string]string, error) {
	if len(selector) == 0 || len(selector) > MaxSelectorKeys {
		return nil, fmt.Errorf("%w: selector must contain 1..%d exact-match pairs", ErrInvalidRequest, MaxSelectorKeys)
	}
	cleaned := make(map[string]string, len(selector))
	for rawK, rawV := range selector {
		k := strings.TrimSpace(rawK)
		v := strings.TrimSpace(rawV)
		if k == "" || v == "" || len(k) > 64 || len(v) > 256 {
			return nil, fmt.Errorf("%w: invalid selector entry %q=%q", ErrInvalidRequest, rawK, rawV)
		}
		cleaned[k] = v
	}
	return cleaned, nil
}

// NewPolicy validates inputs and constructs a default-priority exact-match Policy entity.
func NewPolicy(policyID, name string, selector map[string]string, desiredRevisionID string, enabled bool, actorID string, now time.Time) (Policy, error) {
	return NewPolicyWithOptions(policyID, name, selector, "", 0, desiredRevisionID, enabled, actorID, now)
}

// NewPolicyWithOptions validates exact-match selector and/or CEL expression + priority and constructs a Policy.
func NewPolicyWithOptions(
	policyID, name string,
	selector map[string]string,
	selectorCEL string,
	priority int32,
	desiredRevisionID string,
	enabled bool,
	actorID string,
	now time.Time,
) (Policy, error) {
	if !IsValidUUID(policyID) {
		return Policy{}, fmt.Errorf("%w: policy_id must be a canonical lowercase UUID", ErrInvalidRequest)
	}
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" || len(trimmedName) > MaxPolicyNameLen {
		return Policy{}, fmt.Errorf("%w: policy name must be 1..%d characters", ErrInvalidRequest, MaxPolicyNameLen)
	}
	if err := ValidatePriority(priority); err != nil {
		return Policy{}, err
	}
	trimmedCEL := strings.TrimSpace(selectorCEL)
	if len(selector) == 0 && trimmedCEL == "" {
		return Policy{}, fmt.Errorf("%w: either selector or selector_cel must be provided", ErrInvalidRequest)
	}
	cleanSelector := map[string]string{}
	if len(selector) > 0 {
		var err error
		cleanSelector, err = ValidateSelector(selector)
		if err != nil {
			return Policy{}, err
		}
	}
	if trimmedCEL != "" {
		if err := ValidateSelectorCEL(trimmedCEL); err != nil {
			return Policy{}, err
		}
	}
	if !IsValidUUID(desiredRevisionID) {
		return Policy{}, fmt.Errorf("%w: desired_revision_id must be a canonical lowercase UUID", ErrInvalidRequest)
	}
	if err := ValidateActorID(actorID); err != nil {
		return Policy{}, err
	}
	ts := now.UTC()
	return Policy{
		PolicyID:          policyID,
		Name:              trimmedName,
		Selector:          cleanSelector,
		SelectorCEL:       trimmedCEL,
		Priority:          priority,
		DesiredRevisionID: desiredRevisionID,
		Enabled:           enabled,
		CreatedBy:         actorID,
		CreatedAt:         ts,
		UpdatedAt:         ts,
	}, nil
}

// Clone returns a copy of Policy with an isolated Selector map.
func (p Policy) Clone() Policy {
	p.Selector = maps.Clone(p.Selector)
	return p
}

// PolicyOverrideWarning informs an operator when a more specific/newer Policy wins over the queried Policy.
type PolicyOverrideWarning struct {
	AgentID           string
	WinningPolicyID   string
	WinningPolicyName string
}

// PolicyResolution captures the deterministic winning Policy for one Agent across all enabled Policies.
type PolicyResolution struct {
	Matched         bool
	WinningPolicy   Policy
	MatchedPolicies []Policy
}

// ResolveWinningPolicy selects at most one enabled matching Policy using deterministic ordering:
// 1. Explicit priority (Priority DESC)
// 2. Selector specificity (specificity DESC)
// 3. Last update time (UpdatedAt DESC)
// 4. Policy ID (PolicyID ASC)
func ResolveWinningPolicy(labels AgentLabels, policies []Policy) PolicyResolution {
	var matched []Policy
	for _, p := range policies {
		if p.Matches(labels) {
			matched = append(matched, p)
		}
	}
	if len(matched) == 0 {
		return PolicyResolution{Matched: false}
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].Priority != matched[j].Priority {
			return matched[i].Priority > matched[j].Priority
		}
		if matched[i].specificity() != matched[j].specificity() {
			return matched[i].specificity() > matched[j].specificity()
		}
		if !matched[i].UpdatedAt.Equal(matched[j].UpdatedAt) {
			return matched[i].UpdatedAt.After(matched[j].UpdatedAt)
		}
		return matched[i].PolicyID < matched[j].PolicyID
	})
	return PolicyResolution{
		Matched:         true,
		WinningPolicy:   matched[0],
		MatchedPolicies: matched,
	}
}

// NewUUIDv4 generates a canonical lowercase UUID v4 using crypto/rand.
func NewUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate uuid: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
