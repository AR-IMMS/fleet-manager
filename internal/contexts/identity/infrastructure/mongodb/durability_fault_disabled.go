//go:build !fm11fault

package mongodb

import "context"

// durabilityFault compiles to a no-op in normal builds; no file or environment
// inspection, waiting, failure injection or control endpoint exists there.
func durabilityFault(context.Context, string, string, string, string) error { return nil }

func durabilityOutboxFault(context.Context, string, string, string) error { return nil }
