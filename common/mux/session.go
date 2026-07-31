package mux

import (
	"sync"

	"v2ray.com/core/common"
	"v2ray.com/core/common/buf"
	"v2ray.com/core/common/protocol"
)

type SessionManager struct {
	sync.RWMutex
	sessions     map[uint16]*Session
	reservations map[uint16]struct{}
	count        uint16
	closed       bool
}

func NewSessionManager() *SessionManager {
	return &SessionManager{
		count:        0,
		sessions:     make(map[uint16]*Session, 16),
		reservations: make(map[uint16]struct{}, 16),
	}
}

func (m *SessionManager) Closed() bool {
	m.RLock()
	defer m.RUnlock()

	return m.closed
}

func (m *SessionManager) Size() int {
	m.RLock()
	defer m.RUnlock()

	return len(m.sessions)
}

func (m *SessionManager) Count() int {
	m.RLock()
	defer m.RUnlock()

	return int(m.count)
}

func (m *SessionManager) Allocate() *Session {
	m.Lock()
	defer m.Unlock()

	if m.closed {
		return nil
	}

	m.count++
	s := &Session{
		ID:     m.count,
		parent: m,
	}
	m.sessions[s.ID] = s
	return s
}

func (m *SessionManager) Add(s *Session) bool {
	m.Lock()
	defer m.Unlock()

	if m.closed {
		return false
	}
	if _, found := m.sessions[s.ID]; found {
		return false
	}
	if _, found := m.reservations[s.ID]; found {
		return false
	}

	m.count++
	s.parent = m
	m.sessions[s.ID] = s
	return true
}

// reserve prevents a remotely supplied session ID from being reused while the
// corresponding outbound link is being created.
func (m *SessionManager) reserve(id uint16) bool {
	m.Lock()
	defer m.Unlock()

	if m.closed {
		return false
	}
	if _, found := m.sessions[id]; found {
		return false
	}
	if _, found := m.reservations[id]; found {
		return false
	}

	m.reservations[id] = struct{}{}
	return true
}

// activate replaces a session ID reservation with the live session.
func (m *SessionManager) activate(s *Session) bool {
	m.Lock()
	defer m.Unlock()

	if m.closed {
		return false
	}
	if _, found := m.reservations[s.ID]; !found {
		return false
	}
	if _, found := m.sessions[s.ID]; found {
		return false
	}

	delete(m.reservations, s.ID)
	m.count++
	s.parent = m
	m.sessions[s.ID] = s
	return true
}

func (m *SessionManager) releaseReservation(id uint16) {
	m.Lock()
	defer m.Unlock()

	delete(m.reservations, id)
}

func (m *SessionManager) Remove(id uint16) {
	m.Lock()
	defer m.Unlock()

	if m.closed {
		return
	}

	delete(m.sessions, id)

	if len(m.sessions) == 0 {
		m.sessions = make(map[uint16]*Session, 16)
	}
}

func (m *SessionManager) Get(id uint16) (*Session, bool) {
	m.RLock()
	defer m.RUnlock()

	if m.closed {
		return nil, false
	}

	s, found := m.sessions[id]
	return s, found
}

func (m *SessionManager) CloseIfNoSession() bool {
	m.Lock()
	defer m.Unlock()

	if m.closed {
		return true
	}

	if len(m.sessions) != 0 || len(m.reservations) != 0 {
		return false
	}

	m.closed = true
	return true
}

func (m *SessionManager) Close() error {
	m.Lock()
	if m.closed {
		m.Unlock()
		return nil
	}

	m.closed = true
	sessions := m.sessions
	m.sessions = nil
	m.reservations = nil
	m.Unlock()

	for _, s := range sessions {
		_ = s.Close()
	}
	return nil
}

func interruptAndClose(object interface{}) {
	if interruptible, ok := object.(common.Interruptible); ok {
		interruptible.Interrupt()
	}
	if closable, ok := object.(common.Closable); ok {
		_ = closable.Close()
	}
}

// Session represents a client connection in a Mux connection.
type Session struct {
	input        buf.Reader
	output       buf.Writer
	parent       *SessionManager
	ID           uint16
	transferType protocol.TransferType
	closeOnce    sync.Once
}

// Close closes all resources associated with this session.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		interruptAndClose(s.input)
		interruptAndClose(s.output)
		if s.parent != nil {
			s.parent.Remove(s.ID)
		}
	})
	return nil
}

// NewReader creates a buf.Reader based on the transfer type of this Session.
func (s *Session) NewReader(reader *buf.BufferedReader) buf.Reader {
	if s.transferType == protocol.TransferTypeStream {
		return NewStreamReader(reader)
	}
	return NewPacketReader(reader)
}
