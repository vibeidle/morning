package channel

import (
	"context"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ChannelAuthorizer defines the consumer's required live Channel authorization methods.
type ChannelAuthorizer interface {
	ChannelAccess(context.Context, string) (*auth.Principal, error)
}

// New creates the service managing Channel connections, registration, and sync.
func New(limit int, config ToolConfig, store *db.Store, permissions ChannelAuthorizer, events EventService) (*Service, error) {
	if store == nil {
		return nil, errors.ErrInvalidArgument.New("Channel store is required.")
	}
	if _, err := store.EnsureMorning(context.Background()); err != nil {
		return nil, err
	}
	s, err := newConnections(limit, config, store.Channel, HeartbeatInterval)
	if err != nil {
		return nil, err
	}
	s.store, s.access, s.events = store, permissions, events
	return s, nil
}

// Register authorizes the reported identity before saving data and recording its accessor.
func (s *Service) Register(ctx context.Context, authorization string, socket bool, value model.Channel) (model.Registration, error) {
	if value.ChannelType == "morning" {
		return model.Registration{}, errors.ErrPermissionDenied.New("Builtin channel identities are server-owned")
	}
	if err := value.Validate(); err != nil {
		return model.Registration{}, errors.ErrInvalidArgument.New(err.Error())
	}
	if !base.ValidKey(value.Finger) {
		return model.Registration{}, errors.ErrInvalidArgument.New("Invalid fingerprint.")
	}
	p := &auth.Principal{Kind: auth.LocalAdmin}
	if !socket {
		if s.access == nil {
			return model.Registration{}, errors.ErrUnauthenticated
		}
		var err error
		p, err = s.access.ChannelAccess(ctx, authorization)
		if err != nil {
			return model.Registration{}, err
		}
	}
	value.Accessor = base.APIKeyID(p.APIKeyID)
	ctx = context.WithValue(ctx, registrationPrincipalKey{}, p)
	ctx = context.WithValue(ctx, credentialsKey{}, connectionCredentials{authorization, socket})
	return s.register(ctx, value, s.store.SaveInfo)
}

type registrationPrincipalKey struct{}
