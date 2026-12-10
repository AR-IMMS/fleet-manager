#!/usr/bin/env bash
set -euo pipefail

version="0.160.0"
archive="otelcol-contrib_${version}_linux_amd64.tar.gz"
checksums="otelcol-contrib_${version}_checksums.txt"
base="https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/v${version}"
work_dir="${RUNNER_TEMP:-${TMPDIR:-/tmp}}/otelcol-contrib-${version}"
mkdir -p "${work_dir}"

curl --proto '=https' --tlsv1.2 --fail --location --silent --show-error "${base}/${archive}" --output "${work_dir}/${archive}"
curl --proto '=https' --tlsv1.2 --fail --location --silent --show-error "${base}/${checksums}" --output "${work_dir}/${checksums}"

expected="$(awk -v file="${archive}" '$2 == file { print $1 }' "${work_dir}/${checksums}")"
if [[ ! "${expected}" =~ ^[[:xdigit:]]{64}$ ]]; then
	printf 'missing or invalid upstream checksum for %s\n' "${archive}" >&2
	exit 1
fi
actual="$(sha256sum "${work_dir}/${archive}" | awk '{ print $1 }')"
if [[ "${actual}" != "${expected}" ]]; then
	printf 'otelcol-contrib v%s checksum mismatch: got %s want %s\n' "${version}" "${actual}" "${expected}" >&2
	exit 1
fi

tar -xzf "${work_dir}/${archive}" -C "${work_dir}" otelcol-contrib
chmod 0755 "${work_dir}/otelcol-contrib"
if [[ -n "${GITHUB_ENV:-}" ]]; then
	printf 'FLEET_CUSTOM_COLLECTOR_BIN=%s/otelcol-contrib\n' "${work_dir}" >> "${GITHUB_ENV}"
	printf 'FLEET_TEST_OTELCOL_BIN=%s/otelcol-contrib\n' "${work_dir}" >> "${GITHUB_ENV}"
fi
printf 'Verified official otelcol-contrib v%s SHA-256 %s\n' "${version}" "${actual}"
