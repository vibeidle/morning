package plugin

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	dirMetaFileName      = ".morning-meta.json"
	dirMetaSchemaVersion = 1
	maxDirMetaBytes      = 16 << 10
	maxDirMetaFieldLen   = 2048
)

type dirMetaSource struct {
	Spec        string    `json:"spec,omitempty"`
	Revision    string    `json:"revision,omitempty"`
	Integrity   string    `json:"integrity,omitempty"`
	InstalledAt time.Time `json:"installedAt,omitzero"`
}

type dirMeta struct {
	SchemaVersion int                     `json:"schemaVersion"`
	Name          string                  `json:"name"`
	Origin        string                  `json:"origin"`
	Digest        string                  `json:"digest,omitempty"`
	Source        *dirMetaSource          `json:"source,omitempty"`
	ForkedFrom    *model.PluginForkedFrom `json:"forkedFrom,omitempty"`
}

func hasGitEntry(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

func validDirMetaNoControl(value string) bool {
	return !strings.ContainsAny(value, "\x00\r\n")
}

func validDirMetaText(value string) bool {
	return len(value) <= maxDirMetaFieldLen && validDirMetaNoControl(value)
}

func validForkedFrom(ff model.PluginForkedFrom) bool {
	return id.ValidPackageName(ff.Name) && validDirMetaNoControl(ff.SourceSpec) && validDirMetaText(ff.Revision)
}

func isLowerHexSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func dirMetaForRow(row model.PluginPackage, digest string) (dirMeta, bool) {
	if row.Builtin || row.DevDirectory != "" {
		return dirMeta{}, false
	}
	origin := row.EffectiveOrigin()
	switch origin {
	case model.PluginOriginInstalled:
		meta := dirMeta{
			SchemaVersion: dirMetaSchemaVersion,
			Name:          row.Name,
			Origin:        model.PluginOriginInstalled,
			Digest:        digest,
		}
		if row.Source.Spec != "" {
			if _, pErr := parseSource(row.Source.Spec); pErr == nil && validDirMetaText(row.Source.Revision) && validDirMetaText(row.Source.Integrity) {
				src := &dirMetaSource{
					Spec:      row.Source.Spec,
					Revision:  row.Source.Revision,
					Integrity: row.Source.Integrity,
				}
				if !row.Source.InstalledAt.IsZero() {
					src.InstalledAt = sqltype.NormalizeTime(row.Source.InstalledAt)
				}
				meta.Source = src
			}
		}
		return meta, true
	case model.PluginOriginLocal:
		meta := dirMeta{
			SchemaVersion: dirMetaSchemaVersion,
			Name:          row.Name,
			Origin:        model.PluginOriginLocal,
		}
		if len(row.ForkedFromJSON.Bytes()) > 0 {
			if decoded, err := row.ForkedFromJSON.Decode[model.PluginForkedFrom](); err == nil && validForkedFrom(decoded) {
				ff := decoded
				meta.ForkedFrom = &ff
			}
		}
		return meta, true
	default:
		return dirMeta{}, false
	}
}

func marshalDirMeta(meta dirMeta) ([]byte, error) {
	data, err := json.Marshal(meta, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	if len(data) > maxDirMetaBytes {
		return nil, errors.ErrResourceExhausted.New("Plugin directory metadata exceeds size limit")
	}
	return data, nil
}

func readDirMetaFile(pkgDir string) (raw []byte, perm os.FileMode, missing bool, reason string) {
	root, err := os.OpenRoot(pkgDir)
	if err != nil {
		return nil, 0, false, "unreadable_meta"
	}
	defer root.Close()
	linfo, err := root.Lstat(dirMetaFileName)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, true, ""
		}
		return nil, 0, false, "unreadable_meta"
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, 0, false, "symlink_meta"
	}
	if !linfo.Mode().IsRegular() {
		return nil, 0, false, "non_regular_meta"
	}
	f, err := root.Open(dirMetaFileName)
	if err != nil {
		return nil, 0, false, "unreadable_meta"
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return nil, 0, false, "non_regular_meta"
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDirMetaBytes+1))
	if err != nil {
		return nil, 0, false, "unreadable_meta"
	}
	if len(data) > maxDirMetaBytes {
		return nil, 0, false, "meta_too_large"
	}
	return data, finfo.Mode().Perm(), false, ""
}

func recoverDirMeta(pkgDir, dirName, diskDigest string) (origin string, source model.PluginSource, forkedFromJSON sqltype.JSON, warnReason string) {
	raw, _, missing, readReason := readDirMetaFile(pkgDir)
	if missing {
		return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, ""
	}
	if readReason != "" {
		return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, readReason
	}
	var meta dirMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, "invalid_json"
	}
	if meta.SchemaVersion != dirMetaSchemaVersion {
		return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, "unsupported_schema_version"
	}
	if !id.ValidPackageName(meta.Name) || strings.Contains(meta.Name, "/") || model.ReservedPackageNamespace(meta.Name) || meta.Name != dirName {
		return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, "name_mismatch"
	}
	switch meta.Origin {
	case model.PluginOriginInstalled:
		if hasGitEntry(pkgDir) {
			return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, "has_git"
		}
		if !isLowerHexSHA256(meta.Digest) || meta.Digest != diskDigest {
			return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, "digest_mismatch"
		}
		var src model.PluginSource
		if meta.Source != nil && meta.Source.Spec != "" {
			if _, err := parseSource(meta.Source.Spec); err != nil {
				return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, "invalid_source"
			}
			if !validDirMetaText(meta.Source.Revision) || !validDirMetaText(meta.Source.Integrity) {
				return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, "invalid_source"
			}
			src = model.PluginSource{
				Spec:      meta.Source.Spec,
				Revision:  meta.Source.Revision,
				Integrity: meta.Source.Integrity,
			}
			if !meta.Source.InstalledAt.IsZero() {
				src.InstalledAt = sqltype.NormalizeTime(meta.Source.InstalledAt)
			}
		}
		return model.PluginOriginInstalled, src, sqltype.JSON{}, ""
	case model.PluginOriginLocal:
		if meta.ForkedFrom != nil && meta.ForkedFrom.Name != "" {
			if !validForkedFrom(*meta.ForkedFrom) {
				return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, "invalid_forked_from"
			}
			ff := model.PluginForkedFrom{
				Name:       meta.ForkedFrom.Name,
				SourceSpec: meta.ForkedFrom.SourceSpec,
				Revision:   meta.ForkedFrom.Revision,
			}
			if encoded, err := sqltype.EncodeJSON(ff); err == nil {
				return model.PluginOriginLocal, model.PluginSource{}, encoded, ""
			}
		}
		return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, ""
	default:
		return model.PluginOriginLocal, model.PluginSource{}, sqltype.JSON{}, "invalid_origin"
	}
}

func dirMetaSourceEqual(a, b *dirMetaSource) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.Spec != b.Spec || a.Revision != b.Revision || a.Integrity != b.Integrity {
		return false
	}
	if a.InstalledAt.IsZero() || b.InstalledAt.IsZero() {
		return a.InstalledAt.IsZero() && b.InstalledAt.IsZero()
	}
	return sqltype.NormalizeTime(a.InstalledAt).Equal(sqltype.NormalizeTime(b.InstalledAt))
}

func dirMetaForkedFromEqual(a, b *model.PluginForkedFrom) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func dirMetaEqual(a, b dirMeta) bool {
	return a.SchemaVersion == b.SchemaVersion &&
		a.Name == b.Name &&
		a.Origin == b.Origin &&
		a.Digest == b.Digest &&
		dirMetaSourceEqual(a.Source, b.Source) &&
		dirMetaForkedFromEqual(a.ForkedFrom, b.ForkedFrom)
}

func writeDirMetaAtomic(pkgDir string, data []byte) error {
	tmp, err := os.CreateTemp(pkgDir, dirMetaFileName+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	_, writeErr := tmp.Write(data)
	syncErr := tmp.Sync()
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(pkgDir, dirMetaFileName)); err != nil {
		return err
	}
	ok = true
	return nil
}

// convergeDirMetas idempotently backfills or refreshes .morning-meta.json for existing DB rows
// during startup reconciliation (tryLock == false, while holding s.transitions).
func (s *Service) convergeDirMetas(ctx context.Context, rows []model.PluginPackage, reservedBuiltins map[string]struct{}, devDirs []string) {
	for _, row := range rows {
		if row.Builtin || row.DevDirectory != "" {
			continue
		}
		origin := row.EffectiveOrigin()
		switch origin {
		case model.PluginOriginInstalled:
		case model.PluginOriginLocal:
			if len(row.ForkedFromJSON.Bytes()) == 0 {
				continue
			}
			decoded, err := row.ForkedFromJSON.Decode[model.PluginForkedFrom]()
			if err != nil || !validForkedFrom(decoded) {
				continue
			}
		default:
			continue
		}
		if !id.ValidPackageName(row.Name) || strings.Contains(row.Name, "/") || model.ReservedPackageNamespace(row.Name) {
			continue
		}
		if _, isBuiltin := reservedBuiltins[row.Name]; isBuiltin {
			continue
		}
		pkgDir := filepath.Join(s.directory, row.Name)
		if isProtectedByDevDir(pkgDir, devDirs) {
			continue
		}
		info, lstatErr := os.Lstat(pkgDir)
		if lstatErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		expected, ok := dirMetaForRow(row, row.Digest)
		if !ok {
			continue
		}
		expectedBytes, err := marshalDirMeta(expected)
		if err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("plugin", row.Name).Msg("Marshal expected .morning-meta.json failed during startup convergence")
			continue
		}
		ensureLocalExclude := func() {
			if origin == model.PluginOriginLocal && hasGitDir(pkgDir) {
				if exErr := ensureGitInfoExclude(pkgDir, dirMetaFileName); exErr != nil {
					xlog.WithError(zerolog.Ctx(ctx).Warn(), exErr).Str("plugin", row.Name).Msg("Update .git/info/exclude for .morning-meta.json failed during startup convergence")
				}
			}
		}
		existingRaw, existingPerm, missing, readReason := readDirMetaFile(pkgDir)
		if !missing && readReason == "" && existingPerm == 0o600 {
			if bytes.Equal(existingRaw, expectedBytes) {
				ensureLocalExclude()
				continue
			}
			var existingMeta dirMeta
			if json.Unmarshal(existingRaw, &existingMeta) == nil && dirMetaEqual(existingMeta, expected) {
				ensureLocalExclude()
				continue
			}
		}
		if origin == model.PluginOriginInstalled {
			if hasGitEntry(pkgDir) || !isLowerHexSHA256(row.Digest) {
				continue
			}
			b, readErr := ReadDirectory(pkgDir)
			if readErr != nil || b.Manifest.Name != row.Name || bundleDigest(b) != row.Digest {
				continue
			}
		}
		if writeErr := writeDirMetaAtomic(pkgDir, expectedBytes); writeErr != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), writeErr).Str("plugin", row.Name).Msg("Write .morning-meta.json failed during startup convergence")
			continue
		}
		ensureLocalExclude()
	}
}
