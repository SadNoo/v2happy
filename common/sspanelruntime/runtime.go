package sspanelruntime

import (
	"context"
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

type connectionAdmissionHook interface {
	TryAdmitConnection(email string, sourceIP string, address string, port uint16) (string, func())
}

var (
	access     sync.RWMutex
	activeHook Hook
)

type hookContextKey struct{}

type contextHook struct {
	hook Hook
}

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
	recordAliveIP(hook, email, remoteAddr)
}

// RecordAliveIPFromContext records activity against the same hook bound to
// the physical connection, falling back to the current hook when unbound.
func RecordAliveIPFromContext(ctx context.Context, email string, remoteAddr string) {
	if hook, bound := hookFromContext(ctx); bound {
		recordAliveIP(hook, email, remoteAddr)
		return
	}
	RecordAliveIP(email, remoteAddr)
}

func recordAliveIP(hook Hook, email string, remoteAddr string) {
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

// TryAdmitConnection lets a hook validate and account for a connection using
// one consistent authorization snapshot. Older hooks retain the previous
// source, destination, and connection-limit behavior as a compatibility path.
func TryAdmitConnection(email string, remoteAddr string, address string, port uint16) (string, func()) {
	access.RLock()
	hook := activeHook
	access.RUnlock()
	return tryAdmitConnection(hook, email, remoteAddr, address, port)
}

// ContextWithCurrentHook binds the hook that accepted a physical connection
// to its context. Mux logical sessions can then keep using the same authority
// even if the process-wide hook is replaced during a reload.
func ContextWithCurrentHook(ctx context.Context) context.Context {
	if _, bound := hookFromContext(ctx); bound {
		return ctx
	}
	access.RLock()
	hook := activeHook
	access.RUnlock()
	return ContextWithHook(ctx, hook)
}

// ContextWithHook binds a specific authority to listeners and connections.
func ContextWithHook(ctx context.Context, hook Hook) context.Context {
	return context.WithValue(ctx, hookContextKey{}, contextHook{hook: hook})
}

// TryAdmitConnectionFromContext uses a hook bound to the physical connection,
// falling back to the current global hook for callers without such a binding.
func TryAdmitConnectionFromContext(ctx context.Context, email string, remoteAddr string, address string, port uint16) (string, func()) {
	if hook, bound := hookFromContext(ctx); bound {
		if hook == nil {
			return "service_unavailable", nil
		}
		return tryAdmitConnection(hook, email, remoteAddr, address, port)
	}
	return TryAdmitConnection(email, remoteAddr, address, port)
}

func hookFromContext(ctx context.Context) (Hook, bool) {
	if ctx == nil {
		return nil, false
	}
	bound, ok := ctx.Value(hookContextKey{}).(contextHook)
	if !ok {
		return nil, false
	}
	return bound.hook, true
}

func tryAdmitConnection(hook Hook, email string, remoteAddr string, address string, port uint16) (string, func()) {
	if hook == nil {
		return "", nil
	}
	ip := remoteIP(remoteAddr)
	if admissionHook, ok := hook.(connectionAdmissionHook); ok {
		return admissionHook.TryAdmitConnection(email, ip, address, port)
	}
	if ip != "" {
		if reasonHook, ok := hook.(sourceRejectHook); ok {
			if reason := reasonHook.RejectSourceIP(email, ip); reason != "" {
				return reason, nil
			}
		} else if hook.ShouldReject(email, ip) {
			return "disconnect_ip", nil
		}
	}
	if reasonHook, ok := hook.(destinationRejectHook); ok {
		if reason := reasonHook.RejectDestination(email, address, port); reason != "" {
			return reason, nil
		}
	}
	if limitHook, ok := hook.(connectionLimitHook); ok {
		if reason := limitHook.TryRecordConnectionOpen(email); reason != "" {
			return reason, nil
		}
		var releaseOnce sync.Once
		return "", func() {
			releaseOnce.Do(func() {
				limitHook.RecordConnectionClose(email)
			})
		}
	}
	if connHook, ok := hook.(connectionHook); ok {
		connHook.RecordConnectionOpen(email)
		var releaseOnce sync.Once
		return "", func() {
			releaseOnce.Do(func() {
				connHook.RecordConnectionClose(email)
			})
		}
	}
	return "", nil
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
