package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func writeAgentConfig(baseDir, hostname string, rawYAML []byte) error {
	cleanBase := strings.TrimSpace(baseDir)
	if cleanBase == "" {
		return nil
	}
	cleanHost := strings.TrimSpace(hostname)
	if cleanHost == "" || cleanHost == "." || cleanHost == ".." ||
		strings.ContainsAny(cleanHost, `/\`) || filepath.Base(cleanHost) != cleanHost {
		return fmt.Errorf("unsafe hostname %q for config dump", hostname)
	}

	agentDir := filepath.Join(cleanBase, cleanHost)
	if err := os.MkdirAll(agentDir, 0o750); err != nil {
		return fmt.Errorf("create agent config dump dir %q: %w", agentDir, err)
	}

	tmpFile, err := os.CreateTemp(agentDir, ".config-*.yaml.tmp")
	if err != nil {
		return fmt.Errorf("create temp config file in %q: %w", agentDir, err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(rawYAML); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write temp config file %q: %w", tmpPath, err)
	}
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("chmod temp config file %q: %w", tmpPath, err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp config file %q: %w", tmpPath, err)
	}

	targetPath := filepath.Join(agentDir, "config.yaml")
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return fmt.Errorf("rename %q -> %q: %w", tmpPath, targetPath, err)
	}
	cleanupTmp = false
	return nil
}

func cleanupConfigDumpDir(baseDir string) error {
	trimmed := strings.TrimSpace(baseDir)
	if trimmed == "" {
		return nil
	}
	cleaned := filepath.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || cleaned == string(filepath.Separator) || filepath.Dir(cleaned) == cleaned {
		return fmt.Errorf("refusing to remove unsafe config dump directory %q", baseDir)
	}
	return os.RemoveAll(cleaned)
}
