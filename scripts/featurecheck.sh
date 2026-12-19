#!/usr/bin/env bash
# Runs the cross-runtime feature checks: handoffs, sub-agents, background
# tools, interrupts, steering, stop, tracing and summarization under the local
# runtime, Temporal's test environment and a real Restate server in Docker.
# They sit behind the featurecheck build tag, so `go test ./...` and CI skip
# them. Extra arguments go to go test, e.g. -v or -run 'Restate'.
set -euo pipefail
cd "$(dirname "$0")/.."
exec go test -tags featurecheck -run '^TestFeatureCheck' -count=1 -race -timeout 30m "$@" . ./pkg/...
