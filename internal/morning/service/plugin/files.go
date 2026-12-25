package plugin

import (
	"context"
	"crypto/sha256"
	stderrors "errors"
	"fmt"
	"path/filepath"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func bundleDigest(b model.PluginBundle) string {
	filtered := b
	if len(b.Files) > 0 {
		hasIgnored := false
		for p := range b.Files {
			if scan.IsIgnoredPackagePath(p) {
				hasIgnored = true
				break
			}
		}
		if hasIgnored {
			clean := make(map[string][]byte, len(b.Files))
			for p, data := range b.Files {
				if !scan.IsIgnoredPackagePath(p) {
					clean[p] = data
				}
			}
			filtered.Files = clean
		}
	}
	raw, _ := sqltype.EncodeJSON(filtered)
	return fmt.Sprintf("%x", sha256.Sum256(raw.Bytes()))
}

var errBundleDigestMismatch = stderrors.New("package digest mismatch")

func (s *Service) readBundle(row model.PluginPackage) (model.PluginBundle, error) {
	b, _, err := s.readBundleWithDigest(row)
	return b, err
}

func (s *Service) readBundleWithDigest(row model.PluginPackage) (model.PluginBundle, string, error) {
	if row.Builtin {
		builtins, _, _, err := s.builtins()
		if err != nil {
			return model.PluginBundle{}, "", err
		}
		embedded, ok := builtins[row.Name]
		if !ok {
			return model.PluginBundle{}, "", errors.ErrNotFound.New("Built-in plugin not found: " + row.Name)
		}
		return embedded.bundle, embedded.row.Digest, nil
	}
	directory := filepath.Join(s.directory, row.Name)
	if row.DevDirectory != "" {
		directory = row.DevDirectory
	}
	b, err := ReadDirectory(directory)
	if err != nil {
		if row.IsLiveDirectory() {
			return b, "", err
		}
		return b, "", errors.ErrUnavailable.Wrap(err, "Plugin files are missing or unreadable: "+row.Name+"; reinstall the package")
	}
	if b.Manifest.Name != row.Name {
		return b, "", errors.ErrConflict.New("Plugin directory identity changed")
	}
	digest := bundleDigest(b)
	if !row.IsLiveDirectory() && digest != row.Digest {
		return b, "", errors.ErrUnavailable.Wrap(errBundleDigestMismatch, "Plugin content does not match installed metadata; reinstall "+row.Name)
	}
	manifest, err := sqltype.EncodeJSON(b.Manifest)
	if err != nil {
		return b, "", err
	}
	b.Manifest, err = manifest.Decode[model.PluginManifest]()
	return b, digest, err
}

func (s *Service) codes(ctx context.Context, row model.PluginPackage, b model.PluginBundle, digest string) (map[string]string, error) {
	codes, _, err := s.compiledBackend(ctx, row, b, digest)
	return codes, err
}

func (s *Service) compiledBackend(ctx context.Context, row model.PluginPackage, b model.PluginBundle, digest string) (map[string]string, map[string]model.PluginUIServerHandler, error) {
	if row.Builtin {
		builtins, _, _, err := s.builtins()
		if err != nil {
			return nil, nil, err
		}
		embedded, ok := builtins[row.Name]
		if !ok {
			return nil, nil, errors.ErrNotFound.New("Built-in plugin not found: " + row.Name)
		}
		return embedded.codes, embedded.cached.serverHandlers, nil
	}
	if digest == "" {
		digest = bundleDigest(b)
	}
	s.codeMu.Lock()
	defer s.codeMu.Unlock()
	if cached, ok := s.compiled[row.Name]; ok && cached.digest == digest {
		return cached.codes, cached.serverHandlers, nil
	}
	res, err := bundleBackend(ctx, b)
	if err == nil {
		s.compiled[row.Name] = compiledPackage{digest: digest, codes: res.codes, serverHandlers: res.serverHandlers}
	}
	return res.codes, res.serverHandlers, err
}

type compiledPackage struct {
	digest         string
	codes          map[string]string
	serverHandlers map[string]model.PluginUIServerHandler
}
