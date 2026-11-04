#!/usr/bin/env bash
set -Eeuo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
output_dir="$(pwd -P)"

if ! command -v docker >/dev/null 2>&1; then
    echo "error: Docker is required to build nitroarchive" >&2
    exit 1
fi

echo "Building nitroarchive with Docker..."
docker build \
    --target artifact \
    --output "type=local,dest=${output_dir}" \
    "${script_dir}"

echo "Executable written to ${output_dir}/nitroarchive"
