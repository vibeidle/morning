package plugin

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

var (
	errSourceChanged  = errors.Define("plugin.source_changed", errors.Conflict, "The tracked source now offers a different plugin; check the source", "")
	errDigestMismatch = errors.Define("plugin.digest_mismatch", errors.Conflict, "Plugin content changed since preview; preview again before installing", "Re-run plugin validation to inspect the latest package digest and capabilities.")
)

type sourceCheck struct {
	installed    model.PluginPackage
	update       model.PluginUpdate
	etag         string
	lastModified string
	checkedAt    time.Time
}

func sameInstallation(first, second model.PluginPackage) bool {
	return first.Epoch == second.Epoch && first.Digest == second.Digest &&
		first.Source.Spec == second.Source.Spec && first.Source.Revision == second.Source.Revision &&
		first.Source.Integrity == second.Source.Integrity && first.Source.InstalledAt.Equal(second.Source.InstalledAt)
}

func attachApprovedDigest(ctx context.Context, bundle model.PluginBundle, approvedDigest string) (context.Context, error) {
	actualDigest := bundleDigest(bundle)
	if approvedDigest != actualDigest {
		return nil, errDigestMismatch
	}
	actualCaps := ExtractCapabilities(bundle, actualDigest, scanBundle(bundle), nil)
	capsBytes, err := json.Marshal(actualCaps, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	approver := auth.LocalAdmin
	if principal := auth.FromContext(ctx); principal != nil && principal.Subject != "" {
		approver = principal.Subject
	}
	return morningtool.WithHostApprovedPluginTargets(ctx, approver, []model.ApprovedPluginTarget{{
		Name:         bundle.Manifest.Name,
		Digest:       actualDigest,
		Capabilities: jsontext.Value(capsBytes),
	}}), nil
}

func (s *Service) InstallSource(ctx context.Context, spec string) (model.PluginManifest, error) {
	return s.InstallSourceWithOptions(ctx, spec, model.PluginInstallSourceOptions{})
}

// InstallSourceWithOptions installs a plugin source or mounts a local directory in dev mode,
// optionally overwriting an existing installed plugin or applying host-reviewed approvedDigest.
func (s *Service) InstallSourceWithOptions(ctx context.Context, rawSpec string, opts model.PluginInstallSourceOptions) (model.PluginManifest, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginManifest{}, err
	}
	mode := cmp.Or(strings.TrimSpace(opts.Mode), "install")
	if mode != "install" && mode != "dev" {
		return model.PluginManifest{}, errors.ErrInvalidArgument.New("Unsupported install mode; expected install or dev")
	}
	if mode == "dev" {
		spec, err := parseSource(rawSpec)
		if err != nil {
			return model.PluginManifest{}, err
		}
		if spec.kind != "local" {
			return model.PluginManifest{}, errors.ErrInvalidArgument.New("Dev mode requires an existing local absolute directory")
		}
		absDir, err := expandLocalSourcePath(spec.name)
		if err != nil {
			return model.PluginManifest{}, err
		}
		info, err := os.Stat(absDir)
		if err != nil || !info.IsDir() {
			return model.PluginManifest{}, errors.ErrInvalidArgument.New("Dev mode directory does not exist: " + absDir)
		}
		bundle, err := ReadDirectory(absDir)
		if err != nil {
			return model.PluginManifest{}, errors.ErrInvalidArgument.Wrap(err, "Cannot read server package directory")
		}
		if opts.ApprovedDigest != "" {
			installCtx, err := attachApprovedDigest(ctx, bundle, opts.ApprovedDigest)
			if err != nil {
				return model.PluginManifest{}, err
			}
			return s.installWithOptions(installCtx, bundle, absDir, model.PluginSource{}, nil, installOptions{forceEnableOnHostApproval: true})
		}
		return s.Install(ctx, model.PluginBundle{}, absDir)
	}
	bundle, source, err := s.sources.resolve(ctx, rawSpec)
	if err != nil {
		return model.PluginManifest{}, err
	}
	if parsed, pErr := parseSource(rawSpec); pErr == nil && parsed.kind == "github" && parsed.ref != "" && !parsed.pinned && commitSHA.MatchString(source.Revision) {
		if isRel, relErr := s.isGitHubReleaseTag(ctx, parsed, parsed.ref); relErr == nil && isRel {
			subdir := s.resolveGitHubSwitchSubdir(ctx, parsed)
			baseSpec := "github:" + parsed.name
			if subdir != "" {
				baseSpec += "/" + subdir
			}
			source.Spec = baseSpec + "#" + strings.ToLower(source.Revision)
		}
	}
	installCtx := ctx
	forceEnable := false
	if opts.ApprovedDigest != "" {
		installCtx, err = attachApprovedDigest(ctx, bundle, opts.ApprovedDigest)
		if err != nil {
			return model.PluginManifest{}, err
		}
		forceEnable = true
	}
	return s.installWithOptions(installCtx, bundle, "", source, nil, installOptions{
		overwrite:                 opts.Overwrite,
		forceEnableOnHostApproval: forceEnable,
	})
}

func (s *Service) ValidateSource(ctx context.Context, spec string) error {
	_, err := s.PreviewSource(ctx, spec)
	return err
}

// PreviewSource resolves and validates a plugin source without mutating the database or filesystem.
func (s *Service) PreviewSource(ctx context.Context, spec string) (model.PluginPreview, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginPreview{}, err
	}
	bundle, source, resolvedSubdir, ignored, err := s.sources.resolveWithDetails(ctx, spec)
	if err != nil {
		return model.PluginPreview{}, err
	}
	if err := s.ValidatePackage(ctx, bundle); err != nil {
		return model.PluginPreview{}, err
	}
	uiDigest := ""
	if bundle.Manifest.UI.HasViews() {
		if snap, snapErr := uiSnapshot(bundle); snapErr == nil {
			uiDigest = snap.digest
		}
	}
	preview := buildPluginPreview(bundle, bundleDigest(bundle), &source, uiDigest, ignored, scanBundle(bundle))
	if preview.Source != nil && resolvedSubdir != "" {
		preview.Source.Subdir = resolvedSubdir
	}
	if parsed, pErr := parseSource(spec); pErr == nil && (parsed.kind == "http" || parsed.kind == "npm" || parsed.kind == "github") {
		reqCtx, cancel := context.WithTimeout(ctx, sourceTimeout)
		channels, versions, directArchive, vErr := s.listSourceVersions(reqCtx, parsed, bundle.Manifest.Name, bundle.Manifest.Version, source.Revision)
		cancel()
		if vErr == nil && !directArchive {
			if len(channels) > 0 {
				preview.Channels = channels
			}
			if len(versions) > 0 {
				preview.AvailableVersions = versions
				if preview.Changelog == "" {
					for _, ver := range versions {
						if ver.Current && strings.TrimSpace(ver.Changelog) != "" {
							preview.Changelog = strings.TrimSpace(ver.Changelog)
							break
						}
					}
				}
			}
		}
	}
	preview.Conflict = s.detectInstallConflict(ctx, bundle.Manifest.Name, spec)
	return preview, nil
}

// PreviewBundle validates an inline plugin bundle without mutating the database or filesystem.
func (s *Service) PreviewBundle(ctx context.Context, bundle model.PluginBundle) (model.PluginPreview, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginPreview{}, err
	}
	if err := s.ValidatePackage(ctx, bundle); err != nil {
		return model.PluginPreview{}, err
	}
	uiDigest := ""
	if bundle.Manifest.UI.HasViews() {
		if snap, snapErr := uiSnapshot(bundle); snapErr == nil {
			uiDigest = snap.digest
		}
	}
	preview := buildPluginPreview(bundle, bundleDigest(bundle), nil, uiDigest, 0, scanBundle(bundle))
	preview.Conflict = s.detectInstallConflict(ctx, bundle.Manifest.Name, "")
	return preview, nil
}

// PreviewBundleJSON validates a raw JSON plugin bundle object without mutating the database or filesystem.
func (s *Service) PreviewBundleJSON(ctx context.Context, raw jsontext.Value) (model.PluginPreview, error) {
	if _, err := s.manager(ctx); err != nil {
		return model.PluginPreview{}, err
	}
	if len(raw) == 0 || !raw.IsValid() || raw.Kind() != '{' {
		return model.PluginPreview{}, errors.ErrInvalidArgument.New("Bundle must be a JSON object")
	}
	var sent struct {
		Manifest jsontext.Value `json:"manifest"`
	}
	if json.Unmarshal(raw, &sent) == nil && len(sent.Manifest) > 0 {
		if err := checkEnginesBeforeShape(sent.Manifest); err != nil {
			return model.PluginPreview{}, err
		}
		if err := validateManifestShape(sent.Manifest); err != nil {
			return model.PluginPreview{}, err
		}
	}
	var bundle model.PluginBundle
	if err := json.Unmarshal(raw, &bundle, json.RejectUnknownMembers(true)); err != nil {
		return model.PluginPreview{}, errors.ErrInvalidArgument.Wrap(err, "Invalid plugin bundle")
	}
	return s.PreviewBundle(ctx, bundle)
}

func localAdminBackgroundContext(ctx context.Context) context.Context {
	ctx = morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true})
	return auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
}

func (s *Service) hasActiveWork(pkg string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.active[pkg]) > 0 {
		return true
	}
	for _, job := range s.jobs[pkg] {
		if job != nil && job.Status == "running" {
			return true
		}
	}
	return false
}

func (s *Service) StartUpdateChecks(ctx context.Context) {
	s.mu.Lock()
	if s.closed || s.stopChecks != nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.stopChecks = cancel
	s.checksDone = done
	s.mu.Unlock()
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		s.watchUpdates(ctx, ticker.C)
	}()
}

func (s *Service) watchUpdates(ctx context.Context, ticks <-chan time.Time) {
	for ctx.Err() == nil {
		if err := s.runBackgroundUpdateTick(ctx); err != nil && ctx.Err() == nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Check plugin sources")
		}
		select {
		case <-ticks:
		case <-ctx.Done():
			return
		}
	}
}

// runBackgroundUpdateTick runs one periodic check + safe auto-update pass using explicit local admin authority.
func (s *Service) runBackgroundUpdateTick(ctx context.Context) error {
	adminCtx := localAdminBackgroundContext(ctx)
	settings := s.loadPluginSettings(adminCtx)
	if !settings.EffectiveCheckUpdatesEnabled() {
		return nil
	}
	updates, err := s.checkUpdates(adminCtx)
	if err != nil {
		return err
	}
	rows, err := s.packages(adminCtx)
	if err != nil {
		return err
	}
	defaultPolicy := settings.EffectiveDefaultAutoUpdate()
	for _, row := range rows {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		offer, ok := updates[row.Name]
		if !ok || offer.State != "available" || offer.ApprovalRequired {
			continue
		}
		effectivePolicy := cmp.Or(row.AutoUpdatePolicy, defaultPolicy)
		if effectivePolicy != "auto" {
			continue
		}
		if s.hasActiveWork(row.Name) {
			s.RecordLog(row.Name, model.PluginLogEntry{
				Source:  "update",
				Level:   "info",
				Message: "Deferred automatic update until active calls and background jobs finish",
			})
			continue
		}
		if err := s.ApplyUpdates(withDeferIfBusy(adminCtx), []string{row.Name}); err != nil && ctx.Err() == nil {
			if errors.Is(err, errAutoUpdateDeferred) {
				s.RecordLog(row.Name, model.PluginLogEntry{
					Source:  "update",
					Level:   "info",
					Message: "Deferred automatic update until active calls and background jobs finish",
				})
				continue
			}
			xlog.WithError(zerolog.Ctx(adminCtx).Warn().Str("plugin", row.Name), err).Msg("Automatic plugin update failed")
		}
	}
	return nil
}

func (s *Service) CheckUpdates(ctx context.Context) (map[string]model.PluginUpdate, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return nil, err
	}
	return s.checkUpdates(ctx)
}

func (s *Service) checkUpdates(ctx context.Context) (map[string]model.PluginUpdate, error) {
	select {
	case s.checkGate <- struct{}{}:
		defer func() { <-s.checkGate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	rows, err := s.packages(ctx)
	if err != nil {
		return nil, err
	}
	s.checkMu.RLock()
	prevChecks := make(map[string]sourceCheck, len(s.checks))
	maps.Copy(prevChecks, s.checks)
	s.checkMu.RUnlock()

	checks := map[string]sourceCheck{}
	result := map[string]model.PluginUpdate{}
	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	checkedAt := nowFn().UTC()
	for _, row := range rows {
		if row.Source.Spec == "" {
			continue
		}
		var prev *sourceCheck
		if p, ok := prevChecks[row.Name]; ok && sameInstallation(p.installed, row) {
			pc := p
			prev = &pc
		}
		nextRow, check, err := s.checkSource(ctx, row, prev)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			report := errors.Describe(err)
			check.update.State, check.update.Message = "error", cmp.Or(report.Detail, report.Message)
			check.etag = ""
			check.lastModified = ""
		}
		check.installed = nextRow
		check.checkedAt = checkedAt
		checks[row.Name] = check
		result[row.Name] = check.update
	}
	s.checkMu.Lock()
	s.checks = checks
	s.checkMu.Unlock()
	return result, nil
}

func (s *Service) evaluateCandidateUpdate(ctx context.Context, row model.PluginPackage, bundle model.PluginBundle, revision string) (model.PluginUpdate, error) {
	update := model.PluginUpdate{Current: row.Source.Revision, State: "current"}
	if bundle.Manifest.Name != row.Name {
		return update, errors.ErrConflict.New("Source manifest name does not match the installed plugin")
	}
	if err := s.ValidatePackage(ctx, bundle); err != nil {
		return update, err
	}
	candDigest := bundleDigest(bundle)
	candCaps := ExtractCapabilities(bundle, candDigest, scanBundle(bundle), nil)
	approved := decodeApprovedCapabilities(row.ApprovedCapabilitiesJSON)
	update.State, update.Revision = "available", revision
	update.CandidateDigest = candDigest
	update.ApprovalRequired = !s.autoApproveEnabled() && CapabilitiesExceed(candCaps, approved, row.ApprovedBy == "")
	return update, nil
}

func (s *Service) checkSource(ctx context.Context, row model.PluginPackage, prev *sourceCheck) (model.PluginPackage, sourceCheck, error) {
	out := sourceCheck{
		installed: row,
		update:    model.PluginUpdate{Current: row.Source.Revision, State: "current"},
	}
	if prev != nil && prev.update.State != "error" {
		out.etag = prev.etag
		out.lastModified = prev.lastModified
	}
	spec, err := parseSource(row.Source.Spec)
	if err != nil {
		return row, out, err
	}
	if spec.pinned {
		out.update.State = "pinned"
		return row, out, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()

	switch spec.kind {
	case "http":
		res, err := s.sources.fetchConditional(reqCtx, "", spec.name, "application/json, application/gzip, application/zip, application/octet-stream", maxArchive, out.etag, out.lastModified)
		if err != nil {
			return row, out, err
		}
		if res.status == http.StatusNotModified {
			if prev != nil && prev.update.State != "error" {
				out.update = prev.update
			}
			out.etag = cmp.Or(res.etag, out.etag)
			out.lastModified = cmp.Or(res.lastModified, out.lastModified)
			return row, out, nil
		}
		nextETag, nextLM := res.etag, res.lastModified
		if isReleaseManifestPayload(res.data) {
			manifest, err := ParseReleaseManifestV1(res.data, spec.name)
			if err != nil {
				return row, out, err
			}
			if manifest.Name != row.Name {
				return row, out, errors.ErrConflict.New("Source manifest name does not match the installed plugin")
			}
			entry, err := manifest.selectVersion(spec.ref, spec.pinned, spec.explicitRef)
			if err != nil {
				return row, out, err
			}
			if entry.Version == row.Source.Revision && (row.Source.Integrity == "" || entry.Archive.Integrity == row.Source.Integrity) {
				out.update.State = "current"
				out.etag, out.lastModified = nextETag, nextLM
				return row, out, nil
			}
			archiveData, err := s.sources.getSource(reqCtx, "", entry.Archive.URL, "application/gzip, application/zip, application/octet-stream", maxArchive)
			if err != nil {
				return row, out, err
			}
			if !validIntegrity(archiveData, entry.Archive.Integrity) {
				return row, out, errors.ErrInvalidArgument.New("Downloaded plugin archive does not match release manifest integrity")
			}
			bundle, _, err := unpackUniversalArchive(reqCtx, archiveData)
			if err != nil {
				return row, out, err
			}
			if bundle.Manifest.Name != manifest.Name || bundle.Manifest.Version != entry.Version {
				return row, out, errors.ErrConflict.New("Unpacked plugin archive does not match release manifest entry")
			}
			if err := ValidateRemoteVersion(bundle.Manifest.Version); err != nil {
				return row, out, err
			}
			out.update, err = s.evaluateCandidateUpdate(ctx, row, bundle, entry.Version)
			if err == nil {
				out.etag, out.lastModified = nextETag, nextLM
			}
			return row, out, err
		}
		if spec.explicitRef {
			return row, out, errors.ErrInvalidArgument.New("Direct archive URL does not support #version or #channel fragments")
		}
		out.update.DirectArchive = true
		integrity := ComputeSRI256(res.data)
		if row.Source.Integrity != "" && integrity == row.Source.Integrity {
			out.update.State = "current"
			out.etag, out.lastModified = nextETag, nextLM
			return row, out, nil
		}
		bundle, _, err := unpackUniversalArchive(reqCtx, res.data)
		if err != nil {
			return row, out, err
		}
		if err := ValidateRemoteVersion(bundle.Manifest.Version); err != nil {
			return row, out, err
		}
		if bundle.Manifest.Version == row.Source.Revision && bundleDigest(bundle) == row.Digest {
			out.update.State = "current"
			out.etag, out.lastModified = nextETag, nextLM
			return row, out, nil
		}
		out.update, err = s.evaluateCandidateUpdate(ctx, row, bundle, bundle.Manifest.Version)
		out.update.DirectArchive = true
		if err == nil {
			out.etag, out.lastModified = nextETag, nextLM
		}
		return row, out, err

	case "github":
		sha, resolvedSubdir, notMod, nextETag, nextLM, err := s.sources.resolveGitHubHeadCommitConditional(reqCtx, spec, out.etag, out.lastModified)
		if err != nil {
			return row, out, err
		}
		if notMod {
			if prev != nil && prev.update.State != "error" {
				out.update = prev.update
			}
			out.etag = nextETag
			out.lastModified = nextLM
			return row, out, nil
		}
		if sha == row.Source.Revision {
			out.update.State = "current"
			out.etag, out.lastModified = nextETag, nextLM
			return row, out, nil
		}
		archiveHost := cmp.Or(s.sources.githubArchive, githubArchive)
		archiveData, err := s.sources.getSource(reqCtx, archiveHost, archiveHost+"/"+spec.name+"/tar.gz/"+sha, "application/gzip", maxArchive)
		if err != nil {
			return row, out, err
		}
		bundle, _, err := archiveBundle(reqCtx, archiveData, true, resolvedSubdir)
		if err != nil {
			return row, out, err
		}
		if err := ValidateRemoteVersion(bundle.Manifest.Version); err != nil {
			return row, out, err
		}
		if resolvedSubdir != "" && bundle.Manifest.Name == row.Name && bundleDigest(bundle) == row.Digest {
			if s.store != nil {
				_ = s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
					return tx.UpdatePluginSourceRevision(row.Name, sha)
				})
			}
			row.Source.Revision = sha
			out.update = model.PluginUpdate{Current: sha, State: "current"}
			out.etag, out.lastModified = nextETag, nextLM
			return row, out, nil
		}
		out.update, err = s.evaluateCandidateUpdate(ctx, row, bundle, sha)
		if err == nil {
			out.etag, out.lastModified = nextETag, nextLM
		}
		return row, out, err

	case "npm":
		registry := cmp.Or(s.sources.npmRegistry, npmRegistry)
		address := registry + "/" + url.PathEscape(spec.name)
		res, err := s.sources.fetchConditional(reqCtx, registry, address, "application/vnd.npm.install-v1+json", maxPackument, out.etag, out.lastModified)
		if err != nil {
			return row, out, err
		}
		if res.status == http.StatusNotModified {
			if prev != nil && prev.update.State != "error" {
				out.update = prev.update
			}
			out.etag = cmp.Or(res.etag, out.etag)
			out.lastModified = cmp.Or(res.lastModified, out.lastModified)
			return row, out, nil
		}
		nextETag, nextLM := res.etag, res.lastModified
		var metadata struct {
			Tags     map[string]string `json:"dist-tags"`
			Versions map[string]struct {
				Dist struct {
					Tarball   string `json:"tarball"`
					Integrity string `json:"integrity"`
				} `json:"dist"`
			} `json:"versions"`
		}
		if err := json.Unmarshal(res.data, &metadata); err != nil {
			return row, out, errors.ErrInvalidArgument.Wrap(err, "Invalid npm registry metadata")
		}
		version := metadata.Tags[spec.ref]
		entry, ok := metadata.Versions[version]
		if !ok || !npmVersion.MatchString(version) {
			return row, out, errors.ErrNotFound.New("npm package version or dist-tag not found")
		}
		if version == row.Source.Revision {
			out.update.State = "current"
			out.etag, out.lastModified = nextETag, nextLM
			return row, out, nil
		}
		tarData, err := s.sources.getSource(reqCtx, registry, entry.Dist.Tarball, "application/octet-stream", maxArchive)
		if err != nil {
			return row, out, err
		}
		if !validIntegrity(tarData, entry.Dist.Integrity) {
			return row, out, errors.ErrInvalidArgument.New("npm tarball does not match dist.integrity")
		}
		bundle, _, err := archiveBundle(reqCtx, tarData, false, "")
		if err != nil {
			return row, out, err
		}
		if err := ValidateRemoteVersion(bundle.Manifest.Version); err != nil {
			return row, out, err
		}
		out.update, err = s.evaluateCandidateUpdate(ctx, row, bundle, version)
		if err == nil {
			out.etag, out.lastModified = nextETag, nextLM
		}
		return row, out, err

	default:
		bundle, source, err := s.sources.resolve(ctx, row.Source.Spec)
		if err != nil {
			return row, out, err
		}
		if source.Revision == row.Source.Revision {
			out.update.State = "current"
			return row, out, nil
		}
		out.update, err = s.evaluateCandidateUpdate(ctx, row, bundle, source.Revision)
		return row, out, err
	}
}

func (s *Service) updateState(row model.PluginPackage) model.PluginUpdate {
	s.checkMu.RLock()
	check, ok := s.checks[row.Name]
	s.checkMu.RUnlock()
	if ok && sameInstallation(check.installed, row) {
		return check.update
	}
	state := "unchecked"
	if spec, _ := parseSource(row.Source.Spec); spec.pinned {
		state = "pinned"
	}
	return model.PluginUpdate{Current: row.Source.Revision, State: state}
}

// ApplyUpdates reinstalls the named packages from their tracked sources in order.
// Each source is resolved again and must still name the same package; packages already at the offered revision are left unchanged.
// Earlier successes remain installed if a later update fails.
func (s *Service) ApplyUpdates(ctx context.Context, names []string) error {
	return s.ApplyUpdatesWithApprovals(ctx, names, nil)
}

// ApplyUpdatesWithApprovals reinstalls the named packages from their tracked sources, honoring
// host-UI-reviewed per-package candidate digest pins for escalated capability updates.
func (s *Service) ApplyUpdatesWithApprovals(ctx context.Context, names []string, approvedDigests map[string]string) error {
	ctx, err := s.manager(ctx)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return errors.ErrInvalidArgument.New("Select at least one plugin to update")
	}
	approver := auth.LocalAdmin
	if principal := auth.FromContext(ctx); principal != nil && principal.Subject != "" {
		approver = principal.Subject
	}
	rows := make([]model.PluginPackage, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			return errors.ErrInvalidArgument.New("Each plugin can be selected only once")
		}
		seen[name] = true
		if err := checkHookReplacement(ctx, name); err != nil {
			return err
		}
		if err := s.reservedPackage(name); err != nil {
			return err
		}
		row, err := s.packageRow(ctx, name)
		if err != nil {
			return err
		}
		spec, err := parseSource(row.Source.Spec)
		if row.Source.Spec == "" || err != nil {
			return errors.ErrInvalidArgument.New("Plugin has no tracked source to update: " + name)
		}
		if spec.pinned {
			return errors.ErrInvalidArgument.New("Plugin source is pinned to a fixed revision: " + name)
		}
		rows = append(rows, row)
	}
	for _, row := range rows {
		bundle, source, err := s.sources.resolve(ctx, row.Source.Spec)
		if err != nil {
			return err
		}
		if bundle.Manifest.Name != row.Name {
			return errSourceChanged
		}
		installCtx := ctx
		if pinnedDigest := approvedDigests[row.Name]; pinnedDigest != "" {
			candDigest := bundleDigest(bundle)
			if candDigest != pinnedDigest {
				return errors.ErrConflict.New("Plugin source content changed since review; inspect again before updating: " + row.Name)
			}
			candCaps := ExtractCapabilities(bundle, candDigest, scanBundle(bundle), nil)
			capsBytes, err := json.Marshal(candCaps, json.Deterministic(true))
			if err != nil {
				return err
			}
			installCtx = morningtool.WithHostApprovedPluginTargets(ctx, approver, []model.ApprovedPluginTarget{{
				Name:         row.Name,
				Digest:       candDigest,
				Capabilities: jsontext.Value(capsBytes),
			}})
		}
		if source.Revision != row.Source.Revision || source.Integrity != row.Source.Integrity {
			if _, err := s.install(installCtx, bundle, "", source, &row); err != nil {
				return err
			}
		}
		s.checkMu.Lock()
		delete(s.checks, row.Name)
		s.checkMu.Unlock()
	}
	return nil
}
