// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
)

type Provider interface {
	Send(ctx context.Context, cfg map[string]any, item journal.Notification) error
}

type DecisionStore interface {
	HasSentNotification(ctx context.Context, channel, destinationKey, jobName, eventType string, since time.Time) (bool, error)
	LastSentNotification(ctx context.Context, channel, destinationKey, jobName string, since time.Time) (string, string, bool, error)
	CountSentNotifications(ctx context.Context, channel, destinationKey string, since time.Time) (int, error)
	EnsureDigestState(ctx context.Context, channel, destinationKey string, nextDigestAt time.Time) error
}

var (
	providerMu sync.RWMutex
	providers  = make(map[string]Provider)

	SupporterDestinations func(context.Context, *config.NotificationConfig, journal.NotificationEvent, DecisionStore) ([]journal.NotificationDestination, error)
)

func RegisterProvider(name string, provider Provider) {
	if name == "" || provider == nil {
		panic("notification provider name and implementation are required")
	}
	providerMu.Lock()
	defer providerMu.Unlock()
	if _, exists := providers[name]; exists {
		panic(fmt.Sprintf("notification provider %q is already registered", name))
	}
	providers[name] = provider
}

func ProviderExists(name string) bool {
	providerMu.RLock()
	defer providerMu.RUnlock()
	_, exists := providers[name]
	return exists
}

func SendProvider(ctx context.Context, name string, cfg map[string]any, item journal.Notification) error {
	providerMu.RLock()
	provider, exists := providers[name]
	providerMu.RUnlock()
	if exists {
		return provider.Send(ctx, cfg, item)
	}
	if strings.EqualFold(strings.TrimSpace(name), "smtp") {
		return sendBuiltinSMTP(ctx, cfg, item)
	}
	return fmt.Errorf("notification provider %q is not registered", name)
}
