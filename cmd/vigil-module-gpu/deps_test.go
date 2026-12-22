package main

import (
	"testing"

	"github.com/ijcodelabs/vigil/internal/depcheck"
)

// A module is small and knows only the agent: none of the server, none of
// the agent's own machinery.
func TestModuleDependencies(t *testing.T) {
	depcheck.Forbid(t, append(depcheck.Server,
		"github.com/ijcodelabs/vigil/internal/agent",
		"github.com/ijcodelabs/vigil/internal/otlp",
		"github.com/cilium/ebpf",
		"google.golang.org/grpc")...)
}
