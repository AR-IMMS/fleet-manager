package metrics

import (
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const defaultCollectionInterval = 15 * time.Second

// HostMetricsDirective describes whether host metrics emission is enabled by
// the node's latest $REMOTE_CONFIG and at what interval.
type HostMetricsDirective struct {
	Enabled            bool
	CollectionInterval time.Duration
}

type otelConfigDoc struct {
	Receivers map[string]struct {
		CollectionInterval string `yaml:"collection_interval"`
	} `yaml:"receivers"`
	Service struct {
		Pipelines map[string]struct {
			Receivers []string `yaml:"receivers"`
		} `yaml:"pipelines"`
	} `yaml:"service"`
}

// ParseHostMetricsConfig inspects raw Collector YAML for an enabled metrics
// pipeline using host_metrics or hostmetrics (including named suffixes).
func ParseHostMetricsConfig(rawYAML []byte) HostMetricsDirective {
	if len(rawYAML) == 0 {
		return HostMetricsDirective{}
	}
	var doc otelConfigDoc
	if err := yaml.Unmarshal(rawYAML, &doc); err != nil {
		return HostMetricsDirective{}
	}

	for pipelineName, pipeline := range doc.Service.Pipelines {
		if pipelineName != "metrics" && !strings.HasPrefix(pipelineName, "metrics/") {
			continue
		}
		for _, recvID := range pipeline.Receivers {
			factoryType, _, _ := strings.Cut(strings.TrimSpace(recvID), "/")
			if factoryType != "host_metrics" && factoryType != "hostmetrics" {
				continue
			}
			interval := defaultCollectionInterval
			if recvCfg, ok := doc.Receivers[recvID]; ok && strings.TrimSpace(recvCfg.CollectionInterval) != "" {
				if parsed, err := time.ParseDuration(strings.TrimSpace(recvCfg.CollectionInterval)); err == nil && parsed > 0 {
					interval = parsed
				}
			}
			return HostMetricsDirective{
				Enabled:            true,
				CollectionInterval: interval,
			}
		}
	}
	return HostMetricsDirective{}
}
