//go:build !confonly
// +build !confonly

package inbound

import (
	"testing"

	"v2ray.com/core/common/protocol"
)

func TestTCPOnlyRequestCommand(t *testing.T) {
	tests := []struct {
		name    string
		command protocol.RequestCommand
		allowed bool
	}{
		{name: "tcp", command: protocol.RequestCommandTCP, allowed: true},
		{name: "mux", command: protocol.RequestCommandMux, allowed: true},
		{name: "udp", command: protocol.RequestCommandUDP, allowed: false},
		{name: "unknown", command: protocol.RequestCommand(0xff), allowed: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isTCPOnlyRequestCommand(test.command); got != test.allowed {
				t.Fatalf("isTCPOnlyRequestCommand(%d)=%v, want %v", test.command, got, test.allowed)
			}
		})
	}
}
