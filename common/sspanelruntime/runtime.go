package sspanelruntime

import (
	"net"
	"strings"
	"sync"
)

type Hook interface {
	RecordAliveIP(email string, ip string)
	ShouldReject(email string, ip string) bool
}

type sourceRejectHook interface {
	RejectSourceIP(email string, ip string) string
}

type destinationRejectHook interface {
	RejectDestination(email string, address string, port uint16) string
}

type connectionHook interface {
	RecordConnectionOpen(email string)
	RecordConnectionClose(email string)
}

type connectionLimitHook interface {
	TryRecordConnectionOpen(email string) string
	RecordConnectionClose(email string)
}

var (
	access     sync.RWMutex
	activeHook Hook
)

func SetHook(h Hook) {
	access.Lock()
	activeHook = h
	access.Unlock()
}

func ClearHook(h Hook) {
	access.Lock()
	if activeHook == h {
		activeHook = nil
	}
	access.Unlock()
}

func RecordAliveIP(email string, remoteAddr string) {
	access.RLock()
	hook := activeHook
	access.RUnlock()
	if hook == nil {
		return
	}
	ip := remoteIP(remoteAddr)
	if ip == "" {
		return
	}
	hook.RecordAliveIP(email, ip)
}

func RecordConnectionOpen(email string) {
	access.RLock()
	hook := activeHook
	access.RUnlock()
	if hook == nil {
		return
	}
	if connHook, ok := hook.(connectionHook); ok {
		connHook.RecordConnectionOpen(email)
	}
}

func TryRecordConnectionOpen(email string) string {
	access.RLock()
	hook := activeHook
	access.RUnlock()
	if hook == nil {
		return ""
	}
	if limitHook, ok := hook.(connectionLimitHook); ok {
		return limitHook.TryRecordConnectionOpen(email)
	}
	if connHook, ok := hook.(connectionHook); ok {
		connHook.RecordConnectionOpen(email)
	}
	return ""
}

func RecordConnectionClose(email string) {
	access.RLock()
	hook := activeHook
	access.RUnlock()
	if hook == nil {
		return
	}
	if connHook, ok := hook.(connectionHook); ok {
		connHook.RecordConnectionClose(email)
	}
}

func ShouldReject(email string, remoteAddr string) bool {
	return RejectSourceReason(email, remoteAddr) != ""
}

func RejectSourceReason(email string, remoteAddr string) string {
	access.RLock()
	hook := activeHook
	access.RUnlock()
	if hook == nil {
		return ""
	}
	ip := remoteIP(remoteAddr)
	if ip == "" {
		return ""
	}
	if reasonHook, ok := hook.(sourceRejectHook); ok {
		return reasonHook.RejectSourceIP(email, ip)
	}
	if hook.ShouldReject(email, ip) {
		return "disconnect_ip"
	}
	return ""
}

func RejectDestinationReason(email string, address string, port uint16) string {
	access.RLock()
	hook := activeHook
	access.RUnlock()
	if hook == nil {
		return ""
	}
	reasonHook, ok := hook.(destinationRejectHook)
	if !ok {
		return ""
	}
	return reasonHook.RejectDestination(email, address, port)
}

func remoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(remoteAddr, "[]")
}
