// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
// SPDX-License-Identifier: LicenseRef-NSLv1
//
// This file is part of the Supported (Supporter) edition of db-backup and is
// licensed under the Nfrastack Supporter License v1 (NSLv1).
// It is excluded from the Community build. !community.

//go:build !community

package notification

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/database/common"
	core "github.com/nfrastack/db-backup/internal/notification"
	"github.com/nfrastack/db-backup/internal/log"
	"gopkg.in/yaml.v3"
)

type httpDestinationConfig struct {
	URL     string            `yaml:"url"`
	Method  string            `yaml:"method"`
	Headers map[string]string `yaml:"headers"`
	Body    string            `yaml:"body"`
	TLS     *config.TLSConfig `yaml:"tls"`
	Timeout string            `yaml:"timeout"`
}

func decodeHTTPConfig(cfg map[string]any) (*httpDestinationConfig, error) {
	var decoded httpDestinationConfig
	if err := decodeDestination(cfg, &decoded); err != nil {
		return nil, err
	}
	return &decoded, nil
}

func decodeDestination(cfg map[string]any, destination any) error {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("encode notification destination: %w", err)
	}
	if err := yaml.Unmarshal(data, destination); err != nil {
		return fmt.Errorf("decode notification destination: %w", err)
	}
	return nil
}

func newHTTPClient(cfg *httpDestinationConfig) (*http.Client, error) {
	timeout := 10 * time.Second
	if cfg.Timeout != "" {
		parsed, err := time.ParseDuration(cfg.Timeout)
		if err != nil || parsed <= 0 {
			return nil, errors.New("notification timeout must be a positive duration")
		}
		timeout = parsed
	}
	client, err := common.HTTPClient(cfg.TLS, timeout)
	if err != nil {
		return nil, fmt.Errorf("build notification HTTP client: %w", err)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		return nil, errors.New("notification HTTP transport is unavailable")
	}
	transport.DialContext = guardedDialContext
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			return errors.New("cross-origin notification redirect rejected")
		}
		return nil
	}
	return client, nil
}

func guardedDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, errors.New("notification destination resolved to no addresses")
	}
	for _, ip := range ips {
		if err := validateNotificationIP(ip.IP); err != nil {
			return nil, err
		}
	}
	dialer := &net.Dialer{}
	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func validateNotificationIP(ip net.IP) error {
	for _, blocked := range []string{"169.254.169.254", "100.100.100.200", "fd00:ec2::254"} {
		if ip.Equal(net.ParseIP(blocked)) {
			return errors.New("notification destination uses a blocked metadata address")
		}
	}
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return errors.New("notification destination uses a blocked address")
	}
	return nil
}

func performHTTPRequest(ctx context.Context, client *http.Client, req *http.Request) error {
	started := time.Now()
	safeURL := req.URL.String()
	if parsed, err := url.Parse(req.URL.String()); err == nil {
		parsed.RawQuery = ""
		parsed.ForceQuery = false
		safeURL = parsed.String()
	}
	base := []any{"method", req.Method, "url", safeURL}
	var trace *core.HTTPTrace
	if core.TraceEnabled() {
		var tctx context.Context
		tctx, trace = core.TraceContext(ctx)
		ctx = tctx
	}
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		fields := append(append([]any{}, base...), "duration_ms", time.Since(started).Milliseconds())
		fields = append(fields, traceFields(trace)...)
		if urlErr, ok := err.(*url.Error); ok {
			fields = append(fields, "error", urlErr.Err.Error())
			log.Trace("notifications", "delivery request failed", fields...)
			return errors.New(urlErr.Err.Error())
		}
		fields = append(fields, "error", err.Error())
		log.Trace("notifications", "delivery request failed", fields...)
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fields := append(append([]any{}, base...), "status", resp.StatusCode)
		fields = append(fields, traceFields(trace)...)
		log.Trace("notifications", "delivery request rejected", fields...)
		return fmt.Errorf("notification endpoint returned %s", resp.Status)
	}
	fields := append(append([]any{}, base...), "status", resp.StatusCode)
	fields = append(fields, traceFields(trace)...)
	log.Trace("notifications", "delivery request ok", fields...)
	return nil
}

func traceFields(trace *core.HTTPTrace) []any {
	if trace == nil {
		return nil
	}
	return trace.Fields()
}
