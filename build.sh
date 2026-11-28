#!/usr/bin/env bash
# Copyright (c) 2026 Antonio Vega Alvarez
# Licensed under the Apache License, Version 2.0.
# https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com
#
# Builds nitro-archive-live inside Docker: the container runs `go vet` and the
# test suite, cross-compiles every supported platform, and leaves the resulting
# executables in ./bin (override with OUTPUT_DIR).
#
# Environment variables:
#   OUTPUT_DIR   destination directory for the executables (default ./bin)
#   VERSION      version stamped into the binaries (default: latest v* tag)
#   TEST_TIMEOUT go test timeout inside the container (default 30m)
#
# The test suite (go vet, every unit test, and the 100 MiB PRNG integrity
# round trip) always runs before anything is compiled, and a results banner is
# always printed. A failing test stops the build.
#   LOG_FILE     log destination (default ./build.log next to this script)
#
# All build output is streamed in full: BuildKit runs with plain progress and
# nothing is collapsed, truncated, or sent to /dev/null. Every byte written by
# this script (stdout and stderr alike) is emitted on stderr and simultaneously
# written to LOG_FILE, which is truncated and replaced on each run.
#
# The log writer is an explicit child process that is always waited for before
# the script exits, including on failure or interruption, so a failing build can
# never leave a truncated log behind. Every failing step also reports the exact
# command, line, and exit status.

set -Eeuo pipefail

# Never collapse or truncate BuildKit output.
export DOCKER_BUILDKIT="${DOCKER_BUILDKIT:-1}"
export BUILDKIT_PROGRESS=plain
export PROGRESS_NO_TRUNC=1

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
output_dir="${OUTPUT_DIR:-$(pwd -P)/bin}"
log_file="${LOG_FILE:-${script_dir}/build.log}"

# Replace any previous log, then send everything (stdout + stderr) to stderr and
# to the log file at the same time. A FIFO is used instead of a process
# substitution so the writer's PID is known and can be waited for on exit.
: >"${log_file}"
log_pipe="$(mktemp -u "${TMPDIR:-/tmp}/nitro-archive-live-log.XXXXXX")"
mkfifo "${log_pipe}"
tee -a "${log_file}" <"${log_pipe}" >&2 &
logger_pid=$!
exec >"${log_pipe}" 2>&1
rm -f "${log_pipe}"

flush_log() {
    local status=$?
    # Close the pipe so the writer sees EOF, then wait until it has flushed.
    exec 1>&- 2>&-
    wait "${logger_pid}" 2>/dev/null || true
    exit "${status}"
}
trap flush_log EXIT

report_error() {
    local status=$1 line=$2 command=$3
    echo "error: '${command}' failed with exit status ${status} (build.sh:${line})"
    echo "error: the complete build log is in ${log_file}"
}
trap 'report_error "$?" "${LINENO}" "${BASH_COMMAND}"' ERR
trap 'echo "build interrupted"; exit 130' INT TERM

run() {
    echo "+ $*"
    "$@"
}

if ! command -v docker >/dev/null 2>&1; then
    echo "error: Docker is required to build nitro-archive-live"
    exit 1
fi

if ! docker info >/dev/null 2>&1; then
    echo "error: the Docker daemon is not reachable; start Docker and try again"
    exit 1
fi

version="${VERSION:-}"
if [ -z "${version}" ]; then
    version="$(git -C "${script_dir}" describe --tags --match 'v*' --abbrev=0 2>/dev/null || true)"
fi
if [ -z "${version}" ]; then
    version="v1.0.0-dev"
fi
test_timeout="${TEST_TIMEOUT:-30m}"

# Prefer buildx when it is installed; fall back to the BuildKit-enabled
# `docker build`. Both support the stages used below.
build_command=(docker build)
if docker buildx version >/dev/null 2>&1; then
    build_command=(docker buildx build)
fi

build_help="$("${build_command[@]}" --help 2>&1 || true)"

if ! printf '%s\n' "${build_help}" | grep -q -- '--output'; then
    echo "error: this Docker installation cannot export build results (--output is unavailable)."
    echo "error: install Docker 23 or newer, or enable BuildKit/buildx, and try again."
    exit 1
fi

# --no-cache-filter is only available on recent builders. Using it
# unconditionally made older Docker releases abort before printing anything
# useful, which is why the previous log stopped right after the test banner.
no_cache_test=()
if printf '%s\n' "${build_help}" | grep -q -- '--no-cache-filter'; then
    no_cache_test=(--no-cache-filter test)
else
    echo "note: --no-cache-filter is unavailable; the test stage may be served from the build cache"
fi

echo "nitro-archive-live build ${version}"
echo "https://github.com/tonivega/nitro-archive-live"
echo "nar@nitrobutton.com"
echo "log file:      ${log_file}"
echo "build command: ${build_command[*]}"

if [ "${SKIP_TESTS:-0}" = "1" ]; then
    echo "note: SKIP_TESTS is no longer honored; the test suite always runs before compiling"
fi
echo "Running go vet, the test suite, and the 100 MiB PRNG integrity test in Docker..."
if ! run "${build_command[@]}" \
    --target test \
    --progress=plain \
    ${no_cache_test[@]+"${no_cache_test[@]}"} \
    --build-arg "VERSION=${version}" \
    --build-arg "TEST_TIMEOUT=${test_timeout}" \
    "${script_dir}"; then
    echo "error: the containerized test stage failed; nothing was compiled. See the banner above and ${log_file}"
    exit 1
fi

echo "Cross-compiling executables..."
mkdir -p "${output_dir}"
if ! run "${build_command[@]}" \
    --target artifact \
    --progress=plain \
    --build-arg "VERSION=${version}" \
    --build-arg "TEST_TIMEOUT=${test_timeout}" \
    --output "type=local,dest=${output_dir}" \
    "${script_dir}"; then
    echo "error: the cross-compilation stage failed; see the output above and ${log_file}"
    exit 1
fi

if [ -z "$(ls -A "${output_dir}" 2>/dev/null || true)" ]; then
    echo "error: no executables were produced in ${output_dir}"
    exit 1
fi

echo "Executables written to ${output_dir}:"
ls -lR "${output_dir}"
echo "Build log: ${log_file}"
