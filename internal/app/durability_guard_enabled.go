//go:build fm11fault

package app

import (
	"errors"
	"os"
)

// validateDurabilityBuild prevents a fault-enabled binary from starting outside
// the explicit local durability database configuration.
func validateDurabilityBuild(cfg Config) error {
	if os.Getenv("FM11_FAULTS_ENABLED") != "true" ||
		cfg.Mongo.Database != "ar_imms_fleet_durability_test" ||
		cfg.Mongo.URI != "mongodb://mongodb:27017/?directConnection=true" {
		return errors.New("fault-enabled Fleet requires isolated durability configuration")
	}
	return nil
}
