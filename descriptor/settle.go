// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package descriptor

import (
	"fmt"
	"strings"
	"time"
)

// Settle says that a REST kind's resource is made (or changed) after the
// call answers, and is done only when a read's Field holds one of Ready:
// DigitalOcean's droplet create answers 202 with status new, and the
// droplet is active later; a database cluster goes from creating to
// online. Until then the object is not Ready (SettlingReason) and is read
// again soon; one of Failed fails the sync.
type Settle struct {
	// Field is where the read's answer holds the status, dotted inside
	// objects (status.state).
	Field string `json:"field"`
	// Ready are the statuses it is done in, compared ignoring case.
	Ready []string `json:"ready"`
	// Failed are statuses that end the wait as a failure.
	Failed []string `json:"failed,omitempty"`
	// Timeout: how long a live test waits for it (a Go duration; default
	// DefaultSettleTimeout).
	Timeout string `json:"timeout,omitempty"`
}

// StatusOf is the status in obs, a read's answer (unwrapped), as text.
func (s *Settle) StatusOf(obs map[string]any) string {
	return Text(Dig(obs, strings.ReplaceAll(s.Field, ".", "/")))
}

// TimeoutOf is Timeout, or its default.
func (s *Settle) TimeoutOf() time.Duration {
	if d, err := time.ParseDuration(s.Timeout); err == nil && d > 0 {
		return d
	}
	return DefaultSettleTimeout
}

func (k *Kind) validateSettle() error {
	s := k.Settle
	if s == nil {
		return nil
	}
	switch {
	case k.Shape != CRUD && k.Shape != Upsert && k.Shape != Settings:
		return fmt.Errorf("settle is for crud, upsert and settings kinds")
	case k.SQL != nil || k.Element != nil || k.Unread != "":
		return fmt.Errorf("settle is for REST kinds of their own that are read (sql kinds have sql.settle)")
	case s.Field == "" || len(s.Ready) == 0:
		return fmt.Errorf("settle needs field and ready")
	}
	if s.Timeout != "" {
		if d, err := time.ParseDuration(s.Timeout); err != nil || d <= 0 {
			return fmt.Errorf("settle.timeout %q is not a positive Go duration", s.Timeout)
		}
	}
	return nil
}
