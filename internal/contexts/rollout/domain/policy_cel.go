package domain

import (
	"fmt"
	"strings"
	"sync"

	"cel.dev/cel-go/cel"
)

const (
	MaxPolicyCELLength       = 512
	MinPolicyPriority  int32 = -1000
	MaxPolicyPriority  int32 = 10000
	policyCELCostLimit       = uint64(1000)
)

var (
	policyCELEnvOnce sync.Once
	policyCELEnv     *cel.Env
	policyCELEnvErr  error
	policyCELCache   sync.Map // expr -> cel.Program
)

func getPolicyCELEnv() (*cel.Env, error) {
	policyCELEnvOnce.Do(func() {
		policyCELEnv, policyCELEnvErr = cel.NewEnv(
			cel.Variable("os", cel.StringType),
			cel.Variable("arch", cel.StringType),
			cel.Variable("env", cel.StringType),
			cel.Variable("hostname", cel.StringType),
			cel.Variable("tags", cel.MapType(cel.StringType, cel.StringType)),
		)
	})
	return policyCELEnv, policyCELEnvErr
}

func compileSelectorCEL(expr string) (cel.Program, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" || len(trimmed) > MaxPolicyCELLength {
		return nil, fmt.Errorf("%w: selector_cel must be 1..%d characters", ErrInvalidRequest, MaxPolicyCELLength)
	}
	if cached, ok := policyCELCache.Load(trimmed); ok {
		return cached.(cel.Program), nil
	}
	env, err := getPolicyCELEnv()
	if err != nil {
		return nil, fmt.Errorf("%w: initialize CEL environment: %v", ErrStoreUnavailable, err)
	}
	ast, issues := env.Compile(trimmed)
	if issues != nil && issues.Err() != nil {
		return nil, fmt.Errorf("%w: invalid selector_cel: %v", ErrInvalidRequest, issues.Err())
	}
	if ast.OutputType() != cel.BoolType {
		return nil, fmt.Errorf("%w: selector_cel must evaluate to bool, got %s", ErrInvalidRequest, ast.OutputType())
	}
	prg, err := env.Program(ast, cel.CostLimit(policyCELCostLimit))
	if err != nil {
		return nil, fmt.Errorf("%w: build selector_cel program: %v", ErrInvalidRequest, err)
	}
	actual, _ := policyCELCache.LoadOrStore(trimmed, prg)
	return actual.(cel.Program), nil
}

// ValidateSelectorCEL checks syntax, type (must return bool), and cost bounds of a CEL policy selector.
func ValidateSelectorCEL(expr string) error {
	_, err := compileSelectorCEL(expr)
	return err
}

// EvalSelectorCEL evaluates a compiled CEL selector against normalized Agent attributes.
func EvalSelectorCEL(expr string, labels AgentLabels) (bool, error) {
	prg, err := compileSelectorCEL(expr)
	if err != nil {
		return false, err
	}
	tags := labels.HostTags
	if tags == nil {
		tags = map[string]string{}
	}
	out, _, err := prg.Eval(map[string]any{
		"os":       labels.OS,
		"arch":     labels.Arch,
		"env":      labels.Env,
		"hostname": labels.Hostname,
		"tags":     tags,
	})
	if err != nil {
		return false, err
	}
	matched, ok := out.Value().(bool)
	if !ok {
		return false, fmt.Errorf("%w: selector_cel evaluated to non-bool", ErrInvalidRequest)
	}
	return matched, nil
}
