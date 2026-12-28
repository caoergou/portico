//go:build race

package guardrails

// raceEnabled lets latency budgets scale under the race detector, which slows this code roughly 10x.
const raceEnabled = true
