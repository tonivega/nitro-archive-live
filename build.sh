#!/usr/bin/env bash
set -Eeuo pipefail

ldd --version

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
output_dir="$(pwd -P)"

if ! command -v docker >/dev/null 2>&1; then
    echo "error: Docker is required to build nitro-archive-live" >&2
    exit 1
fi

echo "Building nitro-archive-live with Docker..."
docker build \
    --target artifact \
    --output "type=local,dest=${output_dir}" \
    "${script_dir}"

echo "Executable written to ${output_dir}/nitro-archive-live"
