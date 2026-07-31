package mux

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"v2ray.com/core/common/buf"
	"v2ray.com/core/common/net"
	"v2ray.com/core/common/protocol"
	"v2ray.com/core/common/session"
	"v2ray.com/core/common/sspanelruntime"
	"v2ray.com/core/features/routing"
	"v2ray.com/core/transport"
)

type interruptOnlyReader struct {
	started       chan struct{}
	interrupted   chan struct{}
	startOnce     sync.Once
	interruptOnce sync.Once
}

func newInterruptOnlyReader() *interruptOnlyReader {
	return &interruptOnlyReader{
		started:     make(chan struct{}),
		interrupted: make(chan struct{}),
	}
}

func (r *interruptOnlyReader) ReadMultiBuffer() (buf.MultiBuffer, error) {
	r.startOnce.Do(func() { close(r.started) })
	<-r.interrupted
	return nil, io.ErrClosedPipe
}

func (r *interruptOnlyReader) Interrupt() {
	r.interruptOnce.Do(func() { close(r.interrupted) })
}

type closeTrackingWriter struct {
	closed chan struct{}
	once   sync.Once
}

func newCloseTrackingWriter() *closeTrackingWriter {
	return &closeTrackingWriter{closed: make(chan struct{})}
}

func (w *closeTrackingWriter) WriteMultiBuffer(mb buf.MultiBuffer) error {
	buf.ReleaseMulti(mb)
	return nil
}

func (w *closeTrackingWriter) Close() error {
	w.once.Do(func() { close(w.closed) })
	return nil
}

type testDispatcher struct {
	dispatch func(context.Context, net.Destination) (*transport.Link, error)
}

type sourceRejectingHook struct {
	rejectedIP string
}

func (*sourceRejectingHook) RecordAliveIP(string, string) {}

func (h *sourceRejectingHook) ShouldReject(_ string, ip string) bool {
	return ip == h.rejectedIP
}

func (d *testDispatcher) Dispatch(ctx context.Context, dest net.Destination) (*transport.Link, error) {
	return d.dispatch(ctx, dest)
}

func (*testDispatcher) Start() error      { return nil }
func (*testDispatcher) Close() error      { return nil }
func (*testDispatcher) Type() interface{} { return routing.DispatcherType() }

func TestServerWorkerCancelClosesPhysicalLink(t *testing.T) {
	input := newInterruptOnlyReader()
	output := newCloseTrackingWriter()
	ctx, cancel := context.WithCancel(context.Background())
	worker, err := NewServerWorker(ctx, &testDispatcher{}, &transport.Link{
		Reader: input,
		Writer: output,
	})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case <-input.started:
	case <-time.After(time.Second):
		t.Fatal("server worker did not start reading")
	}

	cancel()

	select {
	case <-input.interrupted:
	case <-time.After(time.Second):
		t.Fatal("server worker did not interrupt its input")
	}
	select {
	case <-output.closed:
	case <-time.After(time.Second):
		t.Fatal("server worker did not close its output")
	}
	if !worker.Closed() {
		t.Fatal("server worker did not close its session manager")
	}
}

func TestServerWorkerRejectsDuplicateSessionBeforeDispatch(t *testing.T) {
	var dispatches uint32
	outboundInput := newInterruptOnlyReader()
	dispatcher := &testDispatcher{
		dispatch: func(context.Context, net.Destination) (*transport.Link, error) {
			atomic.AddUint32(&dispatches, 1)
			return &transport.Link{Reader: outboundInput, Writer: buf.Discard}, nil
		},
	}
	worker := &ServerWorker{
		dispatcher:     dispatcher,
		link:           &transport.Link{Writer: buf.Discard},
		sessionManager: NewSessionManager(),
	}
	meta := &FrameMetadata{
		SessionID:     7,
		SessionStatus: SessionStatusNew,
		Target:        net.TCPDestination(net.DomainAddress("example.com"), 443),
	}

	if err := worker.handleStatusNew(context.Background(), meta, nil); err != nil {
		t.Fatal(err)
	}
	if err := worker.handleStatusNew(context.Background(), meta, nil); err != nil {
		t.Fatal(err)
	}

	if got := atomic.LoadUint32(&dispatches); got != 1 {
		t.Fatalf("duplicate session caused %d dispatches; want 1", got)
	}
	if got := worker.ActiveConnections(); got != 1 {
		t.Fatalf("active sessions = %d; want 1", got)
	}
	if err := worker.sessionManager.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestServerWorkerReleasesReservationAfterDispatchFailure(t *testing.T) {
	var dispatches uint32
	outboundInput := newInterruptOnlyReader()
	dispatcher := &testDispatcher{
		dispatch: func(context.Context, net.Destination) (*transport.Link, error) {
			if atomic.AddUint32(&dispatches, 1) == 1 {
				return nil, errors.New("dispatch failed")
			}
			return &transport.Link{Reader: outboundInput, Writer: buf.Discard}, nil
		},
	}
	worker := &ServerWorker{
		dispatcher:     dispatcher,
		link:           &transport.Link{Writer: buf.Discard},
		sessionManager: NewSessionManager(),
	}
	meta := &FrameMetadata{
		SessionID:     9,
		SessionStatus: SessionStatusNew,
		Target:        net.TCPDestination(net.DomainAddress("example.com"), 443),
	}

	if err := worker.handleStatusNew(context.Background(), meta, nil); err == nil {
		t.Fatal("first dispatch unexpectedly succeeded")
	}
	if err := worker.handleStatusNew(context.Background(), meta, nil); err != nil {
		t.Fatal(err)
	}

	if got := atomic.LoadUint32(&dispatches); got != 2 {
		t.Fatalf("dispatches = %d; want 2", got)
	}
	if err := worker.sessionManager.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestServerWorkerAllowsUDPTargetOverTCP(t *testing.T) {
	var dispatches uint32
	var dispatchedNetwork net.Network
	outboundInput := newInterruptOnlyReader()
	worker := &ServerWorker{
		dispatcher: &testDispatcher{dispatch: func(_ context.Context, dest net.Destination) (*transport.Link, error) {
			atomic.AddUint32(&dispatches, 1)
			dispatchedNetwork = dest.Network
			return &transport.Link{Reader: outboundInput, Writer: buf.Discard}, nil
		}},
		// The Mux physical link is a stream; UDP packet boundaries are preserved
		// by TransferTypePacket frames inside this TCP-carried link.
		link:           &transport.Link{Writer: buf.Discard},
		sessionManager: NewSessionManager(),
	}
	t.Cleanup(func() {
		if err := worker.sessionManager.Close(); err != nil {
			t.Error(err)
		}
	})
	meta := &FrameMetadata{
		SessionID:     10,
		SessionStatus: SessionStatusNew,
		Target:        net.UDPDestination(net.DomainAddress("example.com"), 53),
	}

	if err := worker.handleStatusNew(context.Background(), meta, nil); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadUint32(&dispatches); got != 1 {
		t.Fatalf("UDP-over-TCP target caused %d dispatches; want 1", got)
	}
	if dispatchedNetwork != net.Network_UDP {
		t.Fatalf("dispatched network = %s; want udp", dispatchedNetwork)
	}
	if got := worker.ActiveConnections(); got != 1 {
		t.Fatalf("active UDP-over-TCP sessions = %d; want 1", got)
	}
	s, found := worker.sessionManager.Get(meta.SessionID)
	if !found {
		t.Fatal("UDP-over-TCP session was not activated")
	}
	if s.transferType != protocol.TransferTypePacket {
		t.Fatalf("UDP-over-TCP transfer type = %d; want packet", s.transferType)
	}
}

func TestServerWorkerRejectsUnknownTargetBeforeDispatch(t *testing.T) {
	var dispatches uint32
	worker := &ServerWorker{
		dispatcher: &testDispatcher{dispatch: func(context.Context, net.Destination) (*transport.Link, error) {
			atomic.AddUint32(&dispatches, 1)
			return &transport.Link{Reader: newInterruptOnlyReader(), Writer: buf.Discard}, nil
		}},
		link:           &transport.Link{Writer: buf.Discard},
		sessionManager: NewSessionManager(),
	}
	meta := &FrameMetadata{
		SessionID:     11,
		SessionStatus: SessionStatusNew,
		Target: net.Destination{
			Network: net.Network_Unknown,
			Address: net.DomainAddress("example.com"),
			Port:    443,
		},
	}

	if err := worker.handleStatusNew(context.Background(), meta, nil); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadUint32(&dispatches); got != 0 {
		t.Fatalf("unknown target caused %d dispatches; want 0", got)
	}
	if got := worker.ActiveConnections(); got != 0 {
		t.Fatalf("unknown target created %d sessions; want 0", got)
	}
	if !worker.sessionManager.reserve(meta.SessionID) {
		t.Fatal("unknown target rejection left a session ID reservation behind")
	}
	worker.sessionManager.releaseReservation(meta.SessionID)
}

func TestServerWorkerRechecksSourceForNewMuxSession(t *testing.T) {
	const blockedIP = "203.0.113.10"
	hook := &sourceRejectingHook{rejectedIP: blockedIP}
	sspanelruntime.SetHook(hook)
	defer sspanelruntime.ClearHook(hook)

	var dispatches uint32
	worker := &ServerWorker{
		dispatcher: &testDispatcher{dispatch: func(context.Context, net.Destination) (*transport.Link, error) {
			atomic.AddUint32(&dispatches, 1)
			return &transport.Link{Reader: newInterruptOnlyReader(), Writer: buf.Discard}, nil
		}},
		link:           &transport.Link{Writer: buf.Discard},
		sessionManager: NewSessionManager(),
	}
	ctx := session.ContextWithInbound(context.Background(), &session.Inbound{
		Source: net.TCPDestination(net.ParseAddress(blockedIP), 12345),
		User:   &protocol.MemoryUser{Email: "sspanel-user-42"},
	})
	meta := &FrameMetadata{
		SessionID:     12,
		SessionStatus: SessionStatusNew,
		Target:        net.TCPDestination(net.DomainAddress("example.com"), 443),
	}

	if err := worker.handleStatusNew(ctx, meta, nil); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadUint32(&dispatches); got != 0 {
		t.Fatalf("blocked source caused %d dispatches; want 0", got)
	}
	if got := worker.ActiveConnections(); got != 0 {
		t.Fatalf("blocked source created %d sessions; want 0", got)
	}
}

func TestSessionManagerCloseInterruptsBlockingReader(t *testing.T) {
	manager := NewSessionManager()
	reader := newInterruptOnlyReader()
	session := &Session{ID: 11, input: reader, parent: manager}
	if !manager.Add(session) {
		t.Fatal("failed to add session")
	}

	done := make(chan struct{})
	go func() {
		_, _ = reader.ReadMultiBuffer()
		close(done)
	}()
	select {
	case <-reader.started:
	case <-time.After(time.Second):
		t.Fatal("reader did not block")
	}

	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("session manager did not wake interrupt-only reader")
	}
}

func TestSessionCloseInterruptsBlockingReaderAndIsIdempotent(t *testing.T) {
	manager := NewSessionManager()
	reader := newInterruptOnlyReader()
	writer := newCloseTrackingWriter()
	session := &Session{ID: 13, input: reader, output: writer}
	if !manager.Add(session) {
		t.Fatal("failed to add session")
	}

	done := make(chan struct{})
	go func() {
		_, _ = reader.ReadMultiBuffer()
		close(done)
	}()
	select {
	case <-reader.started:
	case <-time.After(time.Second):
		t.Fatal("reader did not block")
	}

	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("single session close did not wake interrupt-only reader")
	}
	select {
	case <-writer.closed:
	default:
		t.Fatal("single session close did not close its writer")
	}
	if got := manager.Size(); got != 0 {
		t.Fatalf("session manager retained %d closed sessions", got)
	}
}
