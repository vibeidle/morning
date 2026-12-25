package model

import (
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// WebhookID identifies infrequently created forwarding configurations, not deliveries.
type WebhookID string

// NewWebhookID allocates a short random configuration ID.
func NewWebhookID() WebhookID { return WebhookID(id.New("wh")) }

// Validate checks the canonical short ID.
func (v WebhookID) Validate() error {
	if !id.ValidShort(string(v), "wh") {
		return errors.ErrInvalidArgument.New("Invalid webhook ID")
	}
	return nil
}

// WebhookCallID identifies an event delivery using a UUIDv7 TypeID.
type WebhookCallID string

// NewWebhookCallID allocates a delivery identity.
func NewWebhookCallID() WebhookCallID { return WebhookCallID(id.NewTypeID("whc")) }

// Validate checks the delivery identity.
func (v WebhookCallID) Validate() error {
	if !id.ValidTypeID(string(v), "whc") {
		return errors.ErrInvalidArgument.New("Invalid webhook call ID")
	}
	return nil
}

// WebhookDropID identifies a merged webhook queue-overflow drop window using a UUIDv7 TypeID.
type WebhookDropID string

// NewWebhookDropID allocates a webhook drop window identity.
func NewWebhookDropID() WebhookDropID { return WebhookDropID(id.NewTypeID("whd")) }

// Validate checks the drop window identity.
func (v WebhookDropID) Validate() error {
	if !id.ValidTypeID(string(v), "whd") {
		return errors.ErrInvalidArgument.New("Invalid webhook drop ID")
	}
	return nil
}
