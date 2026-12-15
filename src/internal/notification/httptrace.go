// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http/httptrace"
	"time"

	"github.com/nfrastack/db-backup/internal/log"
)

type HTTPTrace struct {
	DNSMS       int64
	ConnectMS   int64
	TLSMS       int64
	FirstByteMS int64
	TotalMS     int64
	TLSVersion  string
	TLSCipher   string
	Reused      bool
	RemoteAddr  string
	started     time.Time
	dnsStart    time.Time
	connStart   time.Time
	tlsStart    time.Time
}

func TraceEnabled() bool {
	return log.CurrentLevel() == log.LevelTrace
}

func TraceContext(ctx context.Context) (context.Context, *HTTPTrace) {
	t := &HTTPTrace{started: time.Now()}
	trace := &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) {
			t.dnsStart = time.Now()
		},
		DNSDone: func(httptrace.DNSDoneInfo) {
			if !t.dnsStart.IsZero() {
				t.DNSMS = time.Since(t.dnsStart).Milliseconds()
			}
		},
		ConnectStart: func(_, _ string) {
			t.connStart = time.Now()
		},
		ConnectDone: func(_, _ string, _ error) {
			if !t.connStart.IsZero() {
				t.ConnectMS = time.Since(t.connStart).Milliseconds()
			}
		},
		GotConn: func(info httptrace.GotConnInfo) {
			t.Reused = info.Reused
			if info.Conn != nil && info.Conn.RemoteAddr() != nil {
				t.RemoteAddr = info.Conn.RemoteAddr().String()
			}
		},
		TLSHandshakeStart: func() {
			t.tlsStart = time.Now()
		},
		TLSHandshakeDone: func(state tls.ConnectionState, _ error) {
			if !t.tlsStart.IsZero() {
				t.TLSMS = time.Since(t.tlsStart).Milliseconds()
			}
			t.TLSVersion = tlsVersionName(state.Version)
			t.TLSCipher = fmt.Sprintf("%04x", state.CipherSuite)
		},
		GotFirstResponseByte: func() {
			t.FirstByteMS = time.Since(t.started).Milliseconds()
		},
	}
	return httptrace.WithClientTrace(ctx, trace), t
}

func (t *HTTPTrace) Fields() []any {
	t.TotalMS = time.Since(t.started).Milliseconds()
	fields := []any{
		"dns_ms", t.DNSMS, "connect_ms", t.ConnectMS, "first_byte_ms", t.FirstByteMS,
		"total_ms", t.TotalMS, "reused", t.Reused,
	}
	if t.RemoteAddr != "" {
		fields = append(fields, "remote_addr", t.RemoteAddr)
	}
	if t.TLSVersion != "" {
		fields = append(fields, "tls", t.TLSVersion, "tls_ms", t.TLSMS, "cipher", t.TLSCipher)
	}
	return fields
}

func tlsVersionName(version uint16) string {
	switch version {
	case tls.VersionTLS10:
		return "1.0"
	case tls.VersionTLS11:
		return "1.1"
	case tls.VersionTLS12:
		return "1.2"
	case tls.VersionTLS13:
		return "1.3"
	default:
		return fmt.Sprintf("%04x", version)
	}
}
