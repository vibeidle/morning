// Package setting reads and updates persisted global settings.
package setting

import (
	"context"
	stderrors "errors"
	"strconv"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// SettingService reads current persisted values directly, without a settings cache or version.
type SettingService struct {
	db *db.Store
	// active holds the startup signing key solely to detect whether restart is required.
	active model.SystemSettings
}

// New creates the settings service.
func New(db *db.Store) *SettingService { return &SettingService{db: db} }

// Get reads the current value and returns missing-value or read errors directly.
func (s *SettingService) Get(ctx context.Context, key string) (string, error) {
	return s.db.SettingValue(ctx, key)
}

// Set saves a value; an empty description preserves the existing one.
func (s *SettingService) Set(ctx context.Context, key, value, description string) error {
	return s.db.SetSetting(ctx, key, value, description)
}

// SetMany saves multiple values atomically in one transaction, preserving existing descriptions and disabled flags.
func (s *SettingService) SetMany(ctx context.Context, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	return s.db.SaveSettings(ctx, values, false)
}

// Delete physically deletes a setting; missing settings count as success.
func (s *SettingService) Delete(ctx context.Context, key string) error {
	return s.db.DeleteSetting(ctx, key)
}

// List reads all current settings without filtering by IsDisabled.
func (s *SettingService) List(ctx context.Context) (map[string]string, error) {
	settings, err := s.db.Settings(ctx)
	if err != nil {
		return nil, err
	}
	result := make(map[string]string, len(settings))
	for _, st := range settings {
		result[st.Key] = st.Value
	}
	return result, nil
}

// GetInt reads an integer setting. Only a missing key supplies the default without an error.
func (s *SettingService) GetInt(ctx context.Context, key string, defaultValue int) (int, error) {
	value, err := s.Get(ctx, key)
	if err != nil {
		if stderrors.Is(err, errors.ErrNotFound) {
			return defaultValue, nil
		}
		return defaultValue, err
	}
	v, err := strconv.Atoi(value)
	if err != nil {
		return defaultValue, errors.ErrInternal.New("Stored setting is not an integer.")
	}
	return v, nil
}

// GetBool reads a boolean setting, defaulting when missing or malformed while returning other read errors.
func (s *SettingService) GetBool(ctx context.Context, key string, defaultValue bool) (bool, error) {
	value, err := s.Get(ctx, key)
	if err != nil {
		if stderrors.Is(err, errors.ErrNotFound) {
			return defaultValue, nil
		}
		return defaultValue, err
	}
	v, err := strconv.ParseBool(value)
	if err != nil {
		return defaultValue, nil
	}
	return v, nil
}
