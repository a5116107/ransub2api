//go:build integration || vipcreditintegration

package repository

import (
	"bufio"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// SMTPFixture captures mail on loopback only.
type SMTPFixture struct {
	listener   net.Listener
	wg         sync.WaitGroup
	fail       atomic.Bool
	mu         sync.Mutex
	messages   []string
	recipients []string
	accepted   chan struct{}
	release    chan struct{}
}

func (s *SMTPFixture) serve() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.handle(conn) }()
	}
}
func (s *SMTPFixture) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
	line := func(v string) { _, _ = rw.WriteString(v + "\r\n"); _ = rw.Flush() }
	line("220 localhost ESMTP")
	var recipient string
	for {
		v, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(v))
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			line("250-localhost\r\n250 AUTH PLAIN")
		case strings.HasPrefix(cmd, "AUTH"):
			line("235 authenticated")
		case strings.HasPrefix(cmd, "RCPT TO:"):
			recipient = strings.TrimSpace(v[len("RCPT TO:"):])
			line("250 recipient")
		case strings.HasPrefix(cmd, "DATA"):
			if s.fail.Swap(false) {
				line("451 fixture transient failure")
				continue
			}
			line("354 data")
			var body strings.Builder
			for {
				v, err = rw.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimSpace(v) == "." {
					break
				}
				_, _ = body.WriteString(v)
			}
			s.mu.Lock()
			s.messages = append(s.messages, body.String())
			s.recipients = append(s.recipients, recipient)
			accepted, release := s.accepted, s.release
			s.accepted, s.release = nil, nil
			s.mu.Unlock()
			if accepted != nil {
				close(accepted)
				<-release
			}
			line("250 accepted")
		case strings.HasPrefix(cmd, "QUIT"):
			line("221 bye")
			return
		default:
			line("250 ok")
		}
	}
}

func NewSMTPFixture(t *testing.T, settings service.SettingRepository) *SMTPFixture {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	smtp := &SMTPFixture{listener: listener}

	smtp.wg.Add(1)
	go smtp.serve()
	t.Cleanup(func() { _ = listener.Close(); smtp.wg.Wait() })

	host, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, settings.SetMultiple(t.Context(), map[string]string{
		service.SettingKeySMTPHost: host, service.SettingKeySMTPPort: port, service.SettingKeySMTPUsername: "fixture", service.SettingKeySMTPPassword: "fixture-only", service.SettingKeySMTPFrom: "sender@example.invalid", service.SettingKeySMTPFromName: "Fixture", service.SettingKeySMTPUseTLS: "false",
	}))
	return smtp
}
func (s *SMTPFixture) FailNext() { s.fail.Store(true) }
func (s *SMTPFixture) Received() ([]string, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.messages...), append([]string(nil), s.recipients...)
}
