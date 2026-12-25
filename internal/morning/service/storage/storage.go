// Package storage manages persisted object storage configuration: startup environment injection, UI management, write probes, and write-target switching.
package storage

import (
	"bytes"
	"cmp"
	"context"
	jsonv1 "encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	objstore "github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// LocalID is the built-in local storage ID.
const LocalID = "local"

// probeTimeout bounds a single write probe's duration.
const probeTimeout = 30 * time.Second

// Service owns the storages table and running storage backends; writes are serialized, and the whole backend set is replaced atomically.
type Service struct {
	store   *db.Store
	objects *objstore.Service
	mu      sync.Mutex
	// tests holds the process's latest probe results, cleared on restart.
	tests map[string]model.StorageTest
}

// New creates the storage domain service; backends can be read only after Initialize.
func New(store *db.Store) *Service {
	return &Service{store: store, tests: map[string]model.StorageTest{}}
}

// Objects returns the running storage backend set, or nil before Initialize.
func (s *Service) Objects() *objstore.Service { return s.objects }

// Initialize runs once per startup: inject environment entries and built-in local storage, process MORNING_STORAGE_DEFAULT, then load all storage.
func (s *Service) Initialize(ctx context.Context, cfg baseconf.StorageConfig, localPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	log := zerolog.Ctx(ctx)
	items := slices.Clone(cfg.Items)
	if !slices.ContainsFunc(items, func(v baseconf.StorageItem) bool { return v.ID == LocalID }) {
		items = append(items, baseconf.StorageItem{ID: LocalID, Type: objstore.TypeLocal, Config: map[string]any{"base_path": localPath}})
	}
	seen := map[string]bool{}
	for _, item := range items {
		if !id.ValidSemantic(item.ID) {
			return errors.ErrInvalidArgument.New("MORNING_STORAGE_ITEMS contains an invalid storage ID.")
		}
		if seen[item.ID] {
			return errors.ErrInvalidArgument.Newf("MORNING_STORAGE_ITEMS contains duplicate storage ID %q.", item.ID)
		}
		seen[item.ID] = true
		if err := s.injectItem(ctx, item); err != nil {
			return errors.Wrap(err, "inject storage "+item.ID)
		}
	}
	rows, err := s.store.Storages(ctx)
	if err != nil {
		return err
	}
	now := sqltype.NormalizeTime(time.Now())
	for _, row := range rows {
		if row.Source != model.StorageSourceEnv || seen[row.ID] {
			continue
		}
		row.Source, row.UpdatedAt = model.StorageSourceWeb, now
		if err := s.store.UpdateStorage(ctx, &row); err != nil {
			return err
		}
		log.Info().Str("storageID", row.ID).Msg("Storage removed from MORNING_STORAGE_ITEMS is kept and now managed by the console")
	}
	active, err := s.initActive(ctx, cfg.Default, seen)
	if err != nil {
		return err
	}
	all, err := s.store.Storages(ctx)
	if err != nil {
		return err
	}
	return s.apply(all, active)
}

// injectItem inserts, skips, or overwrites one environment entry by configuration Hash; logs contain only field names.
func (s *Service) injectItem(ctx context.Context, item baseconf.StorageItem) error {
	log := zerolog.Ctx(ctx)
	next, err := storageRow(item.ID, item)
	if err != nil {
		return err
	}
	next.Source = model.StorageSourceEnv
	row, err := s.store.Storage(ctx, item.ID)
	if errors.Is(err, errors.ErrNotFound) {
		next.CreatedAt = next.UpdatedAt
		return s.store.CreateStorage(ctx, &next)
	}
	if err != nil {
		return err
	}
	if row.ConfigHash == next.ConfigHash && row.Source == model.StorageSourceEnv {
		return nil
	}
	changed := changedFields(row, next)
	if len(changed) > 0 {
		files, err := s.store.StorageFileCount(ctx, item.ID)
		if err != nil {
			return err
		}
		if files > 0 && slices.Contains(changed, "type") {
			return errors.ErrConflict.Newf("Storage %q type cannot change while files reference it.", item.ID)
		}
		if files > 0 && (slices.Contains(changed, "bucket_name") || slices.Contains(changed, "base_path")) {
			log.Warn().Str("storageID", item.ID).Int64("files", files).Strs("fields", changed).Msg("Storage location changed while files reference it; existing objects must be present at the new location")
		}
	}
	next.Name, next.CreatedAt = row.Name, row.CreatedAt
	if err := s.store.UpdateStorage(ctx, &next); err != nil {
		return err
	}
	log.Info().Str("storageID", item.ID).Strs("fields", changed).Str("previousSource", row.Source).Msg("Storage overwritten from MORNING_STORAGE_ITEMS")
	return nil
}

// initActive handles MORNING_STORAGE_DEFAULT: override the UI choice only when it differs from the last injected value; use local when neither is set.
func (s *Service) initActive(ctx context.Context, envDefault string, envIDs map[string]bool) (string, error) {
	values, err := s.store.SettingValues(ctx, []string{model.SettingActiveStorageID, model.SettingStorageEnvDefault})
	if err != nil {
		return "", err
	}
	active := values[model.SettingActiveStorageID]
	updates := map[string]string{}
	if envDefault != values[model.SettingStorageEnvDefault] {
		if envDefault != "" {
			if !envIDs[envDefault] {
				return "", errors.ErrInvalidArgument.New("MORNING_STORAGE_DEFAULT must reference a storage in MORNING_STORAGE_ITEMS.")
			}
			active = envDefault
			updates[model.SettingActiveStorageID] = active
		}
		updates[model.SettingStorageEnvDefault] = envDefault
	}
	if active == "" {
		active = LocalID
		updates[model.SettingActiveStorageID] = active
	} else if _, err := s.store.Storage(ctx, active); errors.Is(err, errors.ErrNotFound) {
		zerolog.Ctx(ctx).Warn().Str("storageID", active).Msg("Active storage no longer exists; falling back to local")
		active = LocalID
		updates[model.SettingActiveStorageID] = active
	} else if err != nil {
		return "", err
	}
	if len(updates) > 0 {
		if err := s.store.SaveSettings(ctx, updates, false); err != nil {
			return "", err
		}
	}
	return active, nil
}

// List returns all storage with reference counts, write status, and latest probe results.
func (s *Service) List(ctx context.Context) ([]model.StorageInfo, error) {
	rows, err := s.store.Storages(ctx)
	if err != nil {
		return nil, err
	}
	usages, err := s.store.StorageUsages(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]model.StorageUsage{}
	for _, u := range usages {
		byID[u.StorageID] = u
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]model.StorageInfo, 0, len(rows))
	for _, row := range rows {
		info, err := s.info(row)
		if err != nil {
			return nil, err
		}
		info.Files, info.Bytes = byID[row.ID].Files, byID[row.ID].Bytes
		out = append(out, info)
	}
	return out, nil
}

// Get reads one storage entry with credentials redacted.
func (s *Service) Get(ctx context.Context, storageID string) (model.StorageInfo, error) {
	row, err := s.store.Storage(ctx, storageID)
	if err != nil {
		return model.StorageInfo{}, err
	}
	usages, err := s.store.StorageUsages(ctx)
	if err != nil {
		return model.StorageInfo{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := s.info(row)
	if err != nil {
		return info, err
	}
	for _, u := range usages {
		if u.StorageID == storageID {
			info.Files, info.Bytes = u.Files, u.Bytes
		}
	}
	return info, nil
}

// Create creates UI-managed storage, persisting only after backend construction succeeds, without changing the write target.
func (s *Service) Create(ctx context.Context, storageID string, in model.StorageInput) (model.StorageInfo, error) {
	if !id.ValidSemantic(storageID) {
		return model.StorageInfo{}, errors.ErrInvalidArgument.New("Storage ID must start with a lowercase letter and contain only a-z, 0-9, _ or -, at most 64 bytes.")
	}
	s.mu.Lock()
	row, err := storageRow(storageID, baseconf.StorageItem{ID: storageID, Type: in.Type, PublicDomain: in.PublicDomain, Config: in.Config})
	if err != nil {
		s.mu.Unlock()
		return model.StorageInfo{}, err
	}
	row.Name, row.Source, row.CreatedAt = in.Name, model.StorageSourceWeb, row.UpdatedAt
	if _, err := s.store.Storage(ctx, storageID); err == nil {
		s.mu.Unlock()
		return model.StorageInfo{}, errors.ErrConflict.New("Storage ID already exists.")
	} else if !errors.Is(err, errors.ErrNotFound) {
		s.mu.Unlock()
		return model.StorageInfo{}, err
	}
	err = s.save(ctx, row, func() error { return s.store.CreateStorage(ctx, &row) })
	s.mu.Unlock()
	if err != nil {
		return model.StorageInfo{}, err
	}
	return s.Get(ctx, storageID)
}

// Update replaces UI-managed storage; omitted or still-masked credentials in Config retain their old values. Environment-injected entries are read-only.
func (s *Service) Update(ctx context.Context, storageID string, in model.StorageInput) (model.StorageInfo, error) {
	s.mu.Lock()
	old, err := s.store.Storage(ctx, storageID)
	if err != nil {
		s.mu.Unlock()
		return model.StorageInfo{}, err
	}
	if old.Source == model.StorageSourceEnv {
		s.mu.Unlock()
		return model.StorageInfo{}, errors.ErrConflict.New("Storage is managed by MORNING_STORAGE_ITEMS; change it in the environment.")
	}
	row, err := s.updatedRow(ctx, old, in)
	if err != nil {
		s.mu.Unlock()
		return model.StorageInfo{}, err
	}
	err = s.save(ctx, row, func() error { return s.store.UpdateStorage(ctx, &row) })
	if err == nil {
		delete(s.tests, storageID)
	}
	s.mu.Unlock()
	if err != nil {
		return model.StorageInfo{}, err
	}
	return s.Get(ctx, storageID)
}

// updatedRow merges retained credentials and checks type and address change constraints.
// A saved credential cannot follow an endpoint change; the caller must explicitly supply the credentials for the new address.
func (s *Service) updatedRow(ctx context.Context, old model.Storage, in model.StorageInput) (model.Storage, error) {
	oldConfig, err := old.Config.Decode[map[string]any]()
	if err != nil {
		return old, err
	}
	config := maps.Clone(in.Config)
	if config == nil {
		config = map[string]any{}
	}
	if in.Type == old.Type {
		for _, key := range objstore.SecretFields(old.Type) {
			value, ok := config[key]
			stored, _ := oldConfig[key].(string)
			if !ok || (stored != "" && value == model.MaskKey(stored)) {
				if stored != "" && config["endpoint"] != oldConfig["endpoint"] {
					return old, errors.ErrInvalidArgument.New("Changing the storage endpoint requires entering the credentials again.")
				}
				config[key] = stored
			}
		}
	} else {
		files, err := s.store.StorageFileCount(ctx, old.ID)
		if err != nil {
			return old, err
		}
		if files > 0 {
			return old, errors.ErrConflict.New("Storage type cannot change while files reference it.")
		}
	}
	row, err := storageRow(old.ID, baseconf.StorageItem{ID: old.ID, Type: in.Type, PublicDomain: in.PublicDomain, Config: config})
	if err != nil {
		return old, err
	}
	row.Name, row.Source, row.CreatedAt = in.Name, model.StorageSourceWeb, old.CreatedAt
	return row, nil
}

// Delete removes UI-managed storage only when unreferenced and not the write target.
func (s *Service) Delete(ctx context.Context, storageID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, err := s.store.Storage(ctx, storageID)
	if err != nil {
		return err
	}
	if row.Source == model.StorageSourceEnv {
		return errors.ErrConflict.New("Storage is managed by MORNING_STORAGE_ITEMS; remove it from the environment first.")
	}
	if s.objects.ActiveID() == storageID {
		return errors.ErrConflict.New("The active storage cannot be deleted.")
	}
	if err := s.store.DeleteStorage(ctx, storageID); err != nil {
		return err
	}
	delete(s.tests, storageID)
	return s.reload(ctx, s.objects.ActiveID())
}

// Test probes writes using saved configuration: upload, Stat, and delete, then record the result.
func (s *Service) Test(ctx context.Context, storageID string) (model.StorageTest, error) {
	row, err := s.store.Storage(ctx, storageID)
	if err != nil {
		return model.StorageTest{}, err
	}
	item, err := rowItem(row)
	if err != nil {
		return model.StorageTest{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	result := model.StorageTest{OK: true, TestedAt: time.Now()}
	if err := objstore.Probe(ctx, item); err != nil {
		r := errors.Describe(err)
		result.OK, result.Error = false, cmp.Or(r.Detail, r.Message)
	}
	s.mu.Lock()
	s.tests[storageID] = result
	s.mu.Unlock()
	return result, nil
}

// Settings returns the current write target.
func (s *Service) Settings(context.Context) (model.StorageSettings, error) {
	return model.StorageSettings{ActiveStorageID: s.objects.ActiveID()}, nil
}

// UpdateSettings applies partial updates; switching write targets requires a successful write probe, and existing files still read from their original storage.
func (s *Service) UpdateSettings(ctx context.Context, activeID *string) (model.StorageSettings, error) {
	if activeID != nil && *activeID != s.objects.ActiveID() {
		result, err := s.Test(ctx, *activeID)
		if err != nil {
			return model.StorageSettings{}, err
		}
		if !result.OK {
			return model.StorageSettings{}, errors.ErrConflict.New("Storage write probe failed; fix the storage before making it active.")
		}
	}
	s.mu.Lock()
	err := s.updateSettings(ctx, activeID)
	s.mu.Unlock()
	if err != nil {
		return model.StorageSettings{}, err
	}
	return s.Settings(ctx)
}

func (s *Service) updateSettings(ctx context.Context, activeID *string) error {
	values := map[string]string{}
	active := s.objects.ActiveID()
	if activeID != nil && *activeID != active {
		if _, err := s.store.Storage(ctx, *activeID); err != nil {
			return err
		}
		active = *activeID
		values[model.SettingActiveStorageID] = active
	}
	if len(values) == 0 {
		return nil
	}
	if err := s.store.SaveSettings(ctx, values, false); err != nil {
		return err
	}
	return s.reload(ctx, active)
}

// save constructs backends from the complete changed set first, then persists and replaces them on success; any failure retains the old backends.
func (s *Service) save(ctx context.Context, row model.Storage, persist func() error) error {
	rows, err := s.store.Storages(ctx)
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(v model.Storage) bool { return v.ID == row.ID })
	rows = append(rows, row)
	items, err := rowItems(rows)
	if err != nil {
		return err
	}
	if _, err := objstore.NewService(baseconf.StorageConfig{Default: s.objects.ActiveID(), Items: items}); err != nil {
		return err
	}
	if err := persist(); err != nil {
		return err
	}
	return s.objects.Reload(baseconf.StorageConfig{Default: s.objects.ActiveID(), Items: items})
}

// reload reloads all storage from the database and atomically replaces backends.
func (s *Service) reload(ctx context.Context, active string) error {
	rows, err := s.store.Storages(ctx)
	if err != nil {
		return err
	}
	return s.apply(rows, active)
}

// apply constructs backends from the given records, creating Service on first use and replacing atomically afterward.
func (s *Service) apply(rows []model.Storage, active string) error {
	items, err := rowItems(rows)
	if err != nil {
		return err
	}
	cfg := baseconf.StorageConfig{Default: active, Items: items}
	if s.objects == nil {
		s.objects, err = objstore.NewService(cfg)
		return err
	}
	return s.objects.Reload(cfg)
}

// info assembles redacted display data; the caller holds mu.
func (s *Service) info(row model.Storage) (model.StorageInfo, error) {
	config, err := row.Config.Decode[map[string]any]()
	if err != nil {
		return model.StorageInfo{}, err
	}
	for _, key := range objstore.SecretFields(row.Type) {
		if v, ok := config[key].(string); ok {
			config[key] = model.MaskKey(v)
		}
	}
	info := model.StorageInfo{Storage: row, Config: config, Active: s.objects.ActiveID() == row.ID}
	if t, ok := s.tests[row.ID]; ok {
		info.Test = &t
	}
	return info, nil
}

// storageRow normalizes configuration and computes Hash, returning a record to save without name, origin, or creation time.
func storageRow(storageID string, item baseconf.StorageItem) (model.Storage, error) {
	item.ID = storageID
	normalized, err := objstore.Normalize(item)
	if err != nil {
		return model.Storage{}, err
	}
	hash, err := objstore.Hash(normalized)
	if err != nil {
		return model.Storage{}, err
	}
	config, err := sqltype.EncodeJSON(normalized.Config)
	if err != nil {
		return model.Storage{}, err
	}
	return model.Storage{ID: storageID, Type: normalized.Type, PublicDomain: normalized.PublicDomain, Config: config, ConfigHash: hash, UpdatedAt: sqltype.NormalizeTime(time.Now())}, nil
}

// rowItem restores backend configuration from a record.
func rowItem(row model.Storage) (baseconf.StorageItem, error) {
	config, err := row.Config.Decode[map[string]any]()
	if err != nil {
		return baseconf.StorageItem{}, err
	}
	return baseconf.StorageItem{ID: row.ID, Type: row.Type, PublicDomain: row.PublicDomain, Config: config}, nil
}

func rowItems(rows []model.Storage) ([]baseconf.StorageItem, error) {
	items := make([]baseconf.StorageItem, 0, len(rows))
	for _, row := range rows {
		item, err := rowItem(row)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

// changedFields lists changed field names (type, public_domain, and config keys), never their values.
func changedFields(old, next model.Storage) []string {
	var out []string
	if old.Type != next.Type {
		out = append(out, "type")
	}
	if old.PublicDomain != next.PublicDomain {
		out = append(out, "public_domain")
	}
	a, _ := old.Config.Decode[map[string]any]()
	b, _ := next.Config.Decode[map[string]any]()
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		x, _ := jsonv1.Marshal(a[k])
		y, _ := jsonv1.Marshal(b[k])
		if !bytes.Equal(x, y) {
			out = append(out, k)
		}
	}
	return out
}
