package yamlparse

import (
	"errors"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

func TestPathGuardAllowsSafeFilelogAndFileStorage(t *testing.T) {
	guard := NewPathGuard()
	yamlDoc := `extensions:
  file_storage/checkpoints:
    directory: ${env:AR_IMMS_COLLECTOR_STORAGE_DIR}/checkpoints
  file_storage/queue:
    directory: ${env:AR_IMMS_COLLECTOR_STORAGE_DIR}
receivers:
  filelog/demo:
    include:
      - /var/log/arimms-demo/*.log
      - C:\ProgramData\ar-imms-demo\logs\*.log
    exclude:
      - /var/log/arimms-demo/*.gz
    storage: file_storage/checkpoints
exporters:
  nop: {}
service:
  extensions: [file_storage/checkpoints, file_storage/queue]
  pipelines:
    logs:
      receivers: [filelog/demo]
      exporters: [nop]
`
	if err := guard.Check(yamlDoc); err != nil {
		t.Fatalf("expected safe YAML to pass PathGuard, got: %v", err)
	}
}

func TestPathGuardBlocksUnsafePaths(t *testing.T) {
	guard := NewPathGuard()
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "linux_etc_shadow",
			yaml: "receivers:\n  filelog:\n    include: [/etc/shadow]\n",
		},
		{
			name: "linux_double_slash_etc_passwd",
			yaml: "receivers:\n  filelog:\n    include: [/etc//./passwd]\n",
		},
		{
			name: "linux_agent_credentials",
			yaml: "receivers:\n  filelog/x:\n    include: [/var/lib/ar-imms/telemetry-agent/credentials/opamp.token]\n",
		},
		{
			name: "path_traversal",
			yaml: "receivers:\n  filelog:\n    include: [/var/log/../../etc/shadow]\n",
		},
		{
			name: "overly_broad_etc_glob",
			yaml: "receivers:\n  filelog:\n    include: [/etc/*]\n",
		},
		{
			name: "token_env_ref_in_filelog",
			yaml: "receivers:\n  filelog:\n    include: [\"${env:AR_IMMS_OTLP_TOKEN_FILE}\"]\n",
		},
		{
			name: "windows_sam_config_case_insensitive_backslash",
			yaml: "receivers:\n  filelog:\n    include: ['C:\\Windows\\System32\\config\\SAM']\n",
		},
		{
			name: "windows_credentials_forward_slash",
			yaml: "receivers:\n  filelog:\n    include: ['c:/ProgramData/AR-IMMS/Telemetry Agent/credentials/token']\n",
		},
		{
			name: "windows_user_appdata",
			yaml: "receivers:\n  filelog:\n    include: ['C:\\Users\\Alice\\AppData\\Local\\Temp\\*']\n",
		},
		{
			name: "linux_file_log_etc_shadow",
			yaml: "receivers:\n  file_log:\n    include: [/etc/shadow]\n",
		},
		{
			name: "windows_file_log_sam_config",
			yaml: "receivers:\n  file_log/app:\n    include: ['C:\\Windows\\System32\\config\\SAM']\n",
		},
		{
			name: "file_storage_missing_directory",
			yaml: "extensions:\n  file_storage:\n    timeout: 10s\n",
		},
		{
			name: "file_storage_outside_allowed_env",
			yaml: "extensions:\n  file_storage/q:\n    directory: /tmp/arbitrary-dir\n",
		},
		{
			name: "file_storage_traversal",
			yaml: "extensions:\n  file_storage/q:\n    directory: ${env:AR_IMMS_COLLECTOR_STORAGE_DIR}/../credentials\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := guard.Check(tc.yaml)
			if err == nil {
				t.Fatalf("expected PathGuard to reject %s", tc.name)
			}
			if !errors.Is(err, domain.ErrUnsafePathDetected) || !errors.Is(err, domain.ErrInvalidConfig) {
				t.Fatalf("expected ErrUnsafePathDetected/ErrInvalidConfig for %s, got: %v", tc.name, err)
			}
		})
	}
}
