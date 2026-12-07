#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
proto_dir="${repo_root}/docs/shared/contracts/fleet-management/proto"
committed_dir="${repo_root}/internal/gen/fleet/v1"

if [[ ! -f "${proto_dir}/buf.yaml" ]]; then
  echo "Canonical proto directory not found: ${proto_dir}" >&2
  exit 1
fi

temp_root="$(mktemp -d)"
trap 'rm -rf "${temp_root}"' EXIT

cp -R "${proto_dir}" "${temp_root}/proto"
cat > "${temp_root}/buf.gen.go.yaml" <<'EOF'
version: v2
plugins:
  - local: protoc-gen-go
    out: gen/go
    opt:
      - module=github.com/AR-IMMS/fleet-manager
  - local: protoc-gen-go-grpc
    out: gen/go
    opt:
      - module=github.com/AR-IMMS/fleet-manager
EOF

(
  cd "${temp_root}/proto"
  buf lint
  buf build
  buf generate --template "${temp_root}/buf.gen.go.yaml"
)

diff -ruN "${committed_dir}" "${temp_root}/proto/gen/go/internal/gen/fleet/v1"
echo "Proto lint, build, and Go binding drift check PASS."
