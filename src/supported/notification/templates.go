// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
// SPDX-License-Identifier: LicenseRef-NSLv1
//
// This file is part of the Supported (Supporter) edition of db-backup and is
// licensed under the Nfrastack Supporter License v1 (NSLv1).
// It is excluded from the Community build. !community.

//go:build !community

package notification

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"text/template"

	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
	core "github.com/nfrastack/db-backup/internal/notification"
)

func validateDestinationTemplate(cfg map[string]any) error {
	value, exists := cfg["template"]
	if !exists || value == nil {
		return nil
	}
	raw, ok := value.(string)
	if !ok || raw == "" {
		return fmt.Errorf("destination template must be a non-empty string")
	}
	_, err := template.New("notification").Option("missingkey=error").Funcs(template.FuncMap{
		"json": func(value any) (string, error) {
			data, err := json.Marshal(value)
			return string(data), err
		},
	}).Parse(raw)
	return err
}

var communityTemplateWarned sync.Once

func destinationText(cfg map[string]any, item journal.Notification) (string, error) {
	data := notificationTemplateData(cfg, item)
	value, exists := cfg["template"]
	if !exists || value == nil {
		return data["Text"].(string), nil
	}
	if license.Edition() == "community" {
		communityTemplateWarned.Do(func() {
			log.Warn("notifications", "community ignores custom destination templates: they require a Supporter license")
		})
		return data["Text"].(string), nil
	}
	raw, ok := value.(string)
	if !ok || raw == "" {
		return "", fmt.Errorf("destination template must be a non-empty string")
	}
	messageTemplate, err := template.New("notification").Option("missingkey=error").Funcs(template.FuncMap{
		"json": func(value any) (string, error) {
			data, err := json.Marshal(value)
			return string(data), err
		},
	}).Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse destination template: %w", err)
	}
	var rendered bytes.Buffer
	if err := messageTemplate.Execute(&rendered, data); err != nil {
		return "", fmt.Errorf("render destination template: %w", err)
	}
	text := rendered.String()
	if payload, ok := data["Payload"].(map[string]any); ok {
		text = core.ExpandPlaceholders(text, item.Channel, core.PlaceholderDataFor(item, payload))
	}
	var testFlag struct {
		Test bool `json:"test"`
	}
	_ = json.Unmarshal([]byte(item.PayloadJSON), &testFlag)
	if trailer := core.TrailerText(testFlag.Test); trailer != "" && !strings.Contains(text, trailer) {
		text += "\n\n" + trailer
	}
	return text, nil
}
