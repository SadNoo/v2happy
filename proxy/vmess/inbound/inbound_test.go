//go:build !confonly
// +build !confonly

package inbound

import (
	"testing"

	"v2ray.com/core/common/net"
	"v2ray.com/core/common/protocol"
)

func TestHandlerDoesNotAdvertiseNativeUDP(t *testing.T) {
	networks := (&Handler{}).Network()
	if !net.HasNetwork(networks, net.Network_TCP) {
		t.Fatal("VMess inbound does not advertise its TCP carrier")
	}
	if net.HasNetwork(networks, net.Network_UDP) {
		t.Fatal("VMess inbound unexpectedly advertises a native UDP listener")
	}
}

func TestUDPRequestUsesPacketFraming(t *testing.T) {
	if got := protocol.RequestCommandUDP.TransferType(); got != protocol.TransferTypePacket {
		t.Fatalf("VMess UDP transfer type = %d; want packet", got)
	}
}

func TestSupportedRequestCommand(t *testing.T) {
	tests := []struct {
		name    string
		command protocol.RequestCommand
		allowed bool
	}{
		{name: "tcp", command: protocol.RequestCommandTCP, allowed: true},
		{name: "mux", command: protocol.RequestCommandMux, allowed: true},
		{name: "udp-over-tcp", command: protocol.RequestCommandUDP, allowed: true},
		{name: "unknown", command: protocol.RequestCommand(0xff), allowed: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isSupportedRequestCommand(test.command); got != test.allowed {
				t.Fatalf("isSupportedRequestCommand(%d)=%v, want %v", test.command, got, test.allowed)
			}
		})
	}
}
