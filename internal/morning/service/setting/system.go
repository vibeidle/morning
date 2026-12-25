package setting

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Initialize fills missing instance keys before listening; inputs apply only to missing settings, so restarts do not overwrite persisted values.
func (s *SettingService) Initialize(ctx context.Context, initial model.SystemSettings) (model.SystemSettings, error) {
	values, err := s.db.SettingValues(ctx, []string{model.SettingJWTPrivateKey})
	if err != nil {
		return model.SystemSettings{}, err
	}
	missing := make(map[string]string)
	for key, seed := range map[string]string{
		model.SettingJWTPrivateKey: initial.JWTPrivateKey,
	} {
		if value, exists := values[key]; exists {
			if err := validateSystemSetting(key, value); err != nil {
				return model.SystemSettings{}, err
			}
			continue
		}
		if seed == "" {
			seed, err = generateSetting(key)
			if err != nil {
				return model.SystemSettings{}, err
			}
		}
		if err := validateSystemSetting(key, seed); err != nil {
			return model.SystemSettings{}, err
		}
		missing[key] = seed
	}
	if err := s.db.SaveSettings(ctx, missing, true); err != nil {
		return model.SystemSettings{}, err
	}
	s.active, err = s.System(ctx)
	return s.active, err
}

// System reads current persisted instance settings, returning errors when missing without automatic recovery or opening registration.
func (s *SettingService) System(ctx context.Context) (model.SystemSettings, error) {
	values, err := s.db.SettingValues(ctx, []string{model.SettingJWTPrivateKey})
	if err != nil {
		return model.SystemSettings{}, err
	}
	for _, key := range []string{model.SettingJWTPrivateKey} {
		if value, exists := values[key]; !exists || value == "" {
			return model.SystemSettings{}, errors.ErrUnavailable.New("System settings are incomplete.")
		}
	}
	return model.SystemSettings{JWTPrivateKey: values[model.SettingJWTPrivateKey]}, nil
}

// RestartRequired checks whether the persisted signing key differs from startup.
func (s *SettingService) RestartRequired(value model.SystemSettings) bool {
	return value.JWTPrivateKey != s.active.JWTPrivateKey
}

// UpdateSystem validates all fields before atomically saving partial updates; entry points check permissions.
func (s *SettingService) UpdateSystem(ctx context.Context, values map[string]string) error {
	for key, value := range values {
		if err := validateSystemSetting(key, value); err != nil {
			return err
		}
	}
	return s.db.SaveSettings(ctx, values, false)
}

// ResetSystem regenerates the specified instance key without changing other settings.
func (s *SettingService) ResetSystem(ctx context.Context, key string) error {
	value, err := generateSetting(key)
	if err != nil {
		return err
	}
	return s.UpdateSystem(ctx, map[string]string{key: value})
}

// validateSystemSetting accepts only supported system fields; errors contain no secret values.
func validateSystemSetting(key, value string) error {
	switch key {
	case model.SettingJWTPrivateKey:
		_, err := auth.ParsePrivateKey(value)
		return err
	default:
		return errors.ErrInvalidArgument.New("Unsupported system setting.")
	}
}

// generateSetting generates an independent random value for a supported instance key.
func generateSetting(key string) (string, error) {
	switch key {
	case model.SettingJWTPrivateKey:
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return "", err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return "", err
		}
		return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
	default:
		return "", errors.ErrNotFound.New("This setting does not support reset.")
	}
}
