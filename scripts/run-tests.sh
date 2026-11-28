#!/bin/sh
# Copyright (c) 2026 Antonio Vega Alvarez
# Licensed under the Apache License, Version 2.0.
# https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com
#
# Runs `go vet` and the complete test suite, including the 100 MiB PRNG
# compress/decompress integrity test, and ALWAYS prints a results banner,
# whether every test passed or some failed. The exit status is non-zero when
# vet or any test fails, so callers stop before compiling anything.
#
# Environment variables:
#   TEST_TIMEOUT          go test timeout (default 30m)
#   NAR_INTEGRITY_BYTES   size of the PRNG integrity sample (default 104857600)
#   TESTS_PASSED_MARKER   file created only when everything passed

set -u

cd "$(dirname "$0")/.." || exit 1

timeout="${TEST_TIMEOUT:-30m}"
work="$(mktemp -d "${TMPDIR:-/tmp}/nitro-archive-live-tests.XXXXXX")" || exit 1
trap 'rm -rf "${work}"' EXIT
log="${work}/go-test.log"
status_file="${work}/go-test.status"
started="$(date +%s)"

echo "==> $(go version)"
echo "==> go vet ./..."
if go vet ./...; then
    vet_status=0
    vet_result="PASSED"
else
    vet_status=1
    vet_result="FAILED"
fi

echo "==> go test -v -count=1 -timeout ${timeout} ./..."
{
    go test -v -count=1 -timeout "${timeout}" ./... 2>&1
    echo "$?" >"${status_file}"
} | tee "${log}"
test_status="$(cat "${status_file}" 2>/dev/null || echo 1)"

count() {
    n="$(grep -c -E -e "$1" "${log}" 2>/dev/null)"
    echo "${n:-0}"
}

tests_passed="$(count '^[[:space:]]*--- PASS')"
tests_failed="$(count '^[[:space:]]*--- FAIL')"
tests_skipped="$(count '^[[:space:]]*--- SKIP')"
pkgs_ok="$(count '^ok[[:space:]]')"
pkgs_failed="$(count '^FAIL[[:space:]]')"
pkgs_notest="$(count '^\?[[:space:]]')"
build_failed="$(count '\[(build|setup) failed\]')"

integrity_test="TestIntegrity100MBPRNGRoundTrip"
if grep -q -e "--- PASS: ${integrity_test}" "${log}" 2>/dev/null; then
    integrity_result="PASSED"
elif grep -q -e "--- FAIL: ${integrity_test}" "${log}" 2>/dev/null; then
    integrity_result="FAILED"
elif grep -q -e "--- SKIP: ${integrity_test}" "${log}" 2>/dev/null; then
    integrity_result="SKIPPED"
else
    integrity_result="NOT RUN"
fi

if [ "${vet_status}" -eq 0 ] && [ "${test_status}" -eq 0 ]; then
    status=0
    overall="ALL TESTS PASSED"
else
    status=1
    overall="TESTS FAILED"
fi

finished="$(date +%s)"
elapsed=$((finished - started))

line="================================================================"
echo
echo "${line}"
echo "  nitro-archive-live test results"
echo "${line}"
printf '  %-38s %s\n' "go vet:" "${vet_result}"
printf '  %-38s %s\n' "packages passed:" "${pkgs_ok}"
printf '  %-38s %s\n' "packages failed:" "${pkgs_failed}"
printf '  %-38s %s\n' "packages without tests:" "${pkgs_notest}"
if [ "${build_failed}" -gt 0 ]; then
    printf '  %-38s %s\n' "packages that failed to build:" "${build_failed}"
fi
printf '  %-38s %s\n' "tests passed (including subtests):" "${tests_passed}"
printf '  %-38s %s\n' "tests failed:" "${tests_failed}"
printf '  %-38s %s\n' "tests skipped:" "${tests_skipped}"
printf '  %-38s %s\n' "100 MiB PRNG integrity round trip:" "${integrity_result}"
if grep -q -e 'integrity: ' "${log}" 2>/dev/null; then
    grep -e 'integrity: ' "${log}" | sed 's/.*integrity: /      /'
fi
if [ "${tests_failed}" -gt 0 ]; then
    echo "  failed tests:"
    grep -e '--- FAIL' "${log}" | sed 's/^[[:space:]]*--- FAIL: /    - /'
fi
printf '  %-38s %ss\n' "elapsed:" "${elapsed}"
echo "${line}"
echo "  RESULT: ${overall}"
echo "${line}"

if [ "${status}" -eq 0 ] && [ -n "${TESTS_PASSED_MARKER:-}" ]; then
    : >"${TESTS_PASSED_MARKER}" || status=1
fi
exit "${status}"
