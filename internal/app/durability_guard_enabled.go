//go:build fm11fault

package app

import (
	"errors"
	"os"
)

// validateDurabilityBuild prevents a fault-enabled binary from starting outside
// the explicit local durability database and signed endpoint configuration.
func validateDurabilityBuild(cfg Config) error {
	if os.Getenv("FM11_FAULTS_ENABLED") != "true" ||
		cfg.Mongo.Database != "ar_imms_fleet_durability_test" ||
		cfg.Mongo.URI != "mongodb://mongodb:27017/?directConnection=true" ||
		!cfg.Restate.Enabled || cfg.Restate.AllowUnsignedRequests || len(cfg.Restate.IdentityKeys) == 0 {
		return errors.New("fault-enabled Fleet requires isolated durability configuration")
	}
	return nil
}
