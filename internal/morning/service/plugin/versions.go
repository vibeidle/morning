package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// ListPluginVersions queries the tracked source (HTTP(S) Release Manifest, GitHub Releases, or npm registry)
// for available versions, channels, and pinned/tracking status.
func (s *Service) ListPluginVersions(ctx context.Context, name string) (model.PluginVersionsResult, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginVersionsResult{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginVersionsResult{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + name)
	}
	row, err := s.packageRow(ctx, name)
	if err != nil {
		return model.PluginVersionsResult{}, err
	}
	if row.Source.Spec == "" {
		return model.PluginVersionsResult{}, errors.ErrInvalidArgument.New("Plugin has no tracked remote source: " + name)
	}
	spec, err := parseSource(row.Source.Spec)
	if err != nil {
		return model.PluginVersionsResult{}, err
	}
	currentManifest, _ := row.Manifest.Decode[model.PluginManifest]()
	res := model.PluginVersionsResult{
		Name:             row.Name,
		SourceKind:       spec.kind,
		SourceSpec:       row.Source.Spec,
		SupportsVersions: true,
		CurrentVersion:   currentManifest.Version,
		CurrentRev:       row.Source.Revision,
		Tracking:         spec.ref,
		Pinned:           spec.pinned,
		Channels:         map[string]string{},
		Versions:         []model.PluginVersionEntry{},
	}

	reqCtx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()

	channels, versions, directArchive, err := s.listSourceVersions(reqCtx, spec, row.Name, currentManifest.Version, row.Source.Revision, true)
	if err != nil {
		if spec.kind == "github" && isReleaseSemverTag(row.Source.Revision) && !errors.Is(err, errors.ErrInvalidArgument) {
			res.ProbeError = errorDetailOrMessage(err)
			s.applyGitHubVersionTracking(reqCtx, &res, row, spec)
			return res, nil
		}
		return model.PluginVersionsResult{}, err
	}
	if directArchive {
		res.SupportsVersions = false
		res.DirectArchive = true
		return res, nil
	}
	res.Channels = channels
	res.Versions = versions
	if spec.kind == "github" {
		s.applyGitHubVersionTracking(reqCtx, &res, row, spec)
	}
	return res, nil
}

func (s *Service) applyGitHubVersionTracking(ctx context.Context, res *model.PluginVersionsResult, row model.PluginPackage, spec sourceSpec) {
	if res.Channels == nil {
		res.Channels = map[string]string{}
	}
	if spec.pinned {
		res.Tracking = ""
		res.Pinned = true
		return
	}
	if spec.ref != "" && spec.ref != "latest" {
		branch := spec.ref
		if spec.tree != "" {
			api := cmp.Or(s.sources.githubAPI, githubAPI)
			repo := api + "/repos/" + spec.name
			if _, resolvedRef, _, err := s.sources.resolveGitHubRef(ctx, api, repo, spec.tree, spec.ref, spec.subdir); err == nil && resolvedRef != "" {
				branch = resolvedRef
			}
		}
		res.Tracking = branch
		res.Channels[branch] = row.Source.Revision
		return
	}
	if isReleaseSemverTag(row.Source.Revision) {
		res.Tracking = "latest"
		return
	}
	if res.Channels["latest"] != "" {
		res.Tracking = "latest"
		return
	}
	branch := s.cachedGitHubBranch(row.Name)
	if branch == "" {
		api := cmp.Or(s.sources.githubAPI, githubAPI)
		if b, err := s.sources.fetchGitHubDefaultBranch(ctx, api, api+"/repos/"+spec.name); err == nil {
			branch = b
		}
	}
	if branch != "" {
		res.Tracking = branch
		res.Channels[branch] = row.Source.Revision
	}
}

func (s *Service) cachedGitHubBranch(name string) string {
	s.checkMu.RLock()
	defer s.checkMu.RUnlock()
	if c, ok := s.checks[name]; ok {
		return c.resolvedBranch
	}
	return ""
}

func (s *Service) listSourceVersions(ctx context.Context, spec sourceSpec, expectedName, currentVersion, currentRev string, allowAPIWindowFallback bool) (map[string]string, []model.PluginVersionEntry, bool, error) {
	versions := []model.PluginVersionEntry{}

	switch spec.kind {
	case "http":
		data, directArchive, err := s.sources.fetchReleaseManifestCandidate(ctx, spec.name)
		if err != nil {
			return nil, nil, false, err
		}
		if directArchive {
			return nil, nil, true, nil
		}
		manifest, err := ParseReleaseManifestV1(data, spec.name)
		if err != nil {
			return nil, nil, false, err
		}
		if expectedName != "" && manifest.Name != expectedName {
			return nil, nil, false, errSourceChanged
		}
		channels := maps.Clone(manifest.Channels)
		if channels == nil {
			channels = map[string]string{}
		}
		if _, hasLatest := channels["latest"]; !hasLatest && len(manifest.Versions) > 0 {
			channels["latest"] = manifest.Versions[0].Version
		}
		channelsByVersion := map[string][]string{}
		for _, ch := range slices.Sorted(maps.Keys(channels)) {
			v := channels[ch]
			channelsByVersion[v] = append(channelsByVersion[v], ch)
		}
		for _, v := range manifest.Versions {
			versions = append(versions, model.PluginVersionEntry{
				Version:     v.Version,
				PublishedAt: v.PublishedAt,
				Engines:     v.Engines,
				Changelog:   v.Changelog,
				Channels:    channelsByVersion[v.Version],
				Current:     v.Version == currentRev || (currentRev == "" && v.Version == currentVersion),
			})
		}
		return channels, versions, false, nil

	case "npm":
		registry := cmp.Or(s.sources.npmRegistry, npmRegistry)
		address := registry + "/" + url.PathEscape(spec.name)
		data, err := s.sources.getSource(ctx, registry, address, "application/json", maxPackument)
		if err != nil {
			return nil, nil, false, err
		}
		var packument struct {
			Tags     map[string]string         `json:"dist-tags"`
			Time     map[string]string         `json:"time"`
			Versions map[string]map[string]any `json:"versions"`
		}
		if err := json.Unmarshal(data, &packument); err != nil {
			return nil, nil, false, errors.ErrInvalidArgument.Wrap(err, "Invalid npm registry metadata")
		}
		channels := maps.Clone(packument.Tags)
		if channels == nil {
			channels = map[string]string{}
		}
		channelsByVersion := map[string][]string{}
		for _, ch := range slices.Sorted(maps.Keys(channels)) {
			v := channels[ch]
			channelsByVersion[v] = append(channelsByVersion[v], ch)
		}
		vers := make([]string, 0, len(packument.Versions))
		for ver := range packument.Versions {
			if npmVersion.MatchString(ver) {
				vers = append(vers, ver)
			}
		}
		slices.SortFunc(vers, compareSemverDesc)
		for _, ver := range vers {
			versions = append(versions, model.PluginVersionEntry{
				Version:     ver,
				PublishedAt: packument.Time[ver],
				Channels:    channelsByVersion[ver],
				Current:     ver == currentRev,
			})
		}
		return channels, versions, false, nil

	case "github":
		return s.listGitHubVersions(ctx, spec, currentRev, allowAPIWindowFallback)

	default:
		return nil, nil, false, errors.ErrInvalidArgument.New("Source kind does not support version listing: " + spec.kind)
	}
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compareNumericStrings(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if c := cmp.Compare(len(a), len(b)); c != 0 {
		return c
	}
	return cmp.Compare(a, b)
}

// compareSemver compares two SemVer 2.0.0 version strings in ascending precedence order,
// ignoring an optional leading "v" prefix.
func compareSemver(a, b string) int {
	a = strings.TrimPrefix(a, "v")
	b = strings.TrimPrefix(b, "v")
	aNoBuild, _, _ := strings.Cut(a, "+")
	bNoBuild, _, _ := strings.Cut(b, "+")
	aCore, aPre, aHasPre := strings.Cut(aNoBuild, "-")
	bCore, bPre, bHasPre := strings.Cut(bNoBuild, "-")

	aParts := strings.Split(aCore, ".")
	bParts := strings.Split(bCore, ".")
	for i := range max(len(aParts), len(bParts)) {
		var ap, bp string
		if i < len(aParts) {
			ap = aParts[i]
		}
		if i < len(bParts) {
			bp = bParts[i]
		}
		if c := compareNumericStrings(ap, bp); c != 0 {
			return c
		}
	}

	if !aHasPre && !bHasPre {
		return 0
	}
	if !aHasPre {
		return 1
	}
	if !bHasPre {
		return -1
	}

	aIds := strings.Split(aPre, ".")
	bIds := strings.Split(bPre, ".")
	for i := range min(len(aIds), len(bIds)) {
		ai, bi := aIds[i], bIds[i]
		if ai == bi {
			continue
		}
		aNum, bNum := isASCIIDigits(ai), isASCIIDigits(bi)
		switch {
		case aNum && bNum:
			if c := compareNumericStrings(ai, bi); c != 0 {
				return c
			}
		case aNum:
			return -1
		case bNum:
			return 1
		default:
			return cmp.Compare(ai, bi)
		}
	}
	return cmp.Compare(len(aIds), len(bIds))
}

func compareSemverDesc(a, b string) int {
	if c := compareSemver(b, a); c != 0 {
		return c
	}
	return cmp.Compare(b, a)
}

func buildSwitchTargetSpec(currentSpec sourceSpec, target string) (string, error) {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n \t") {
		return "", errors.ErrInvalidArgument.New("target version or channel is required")
	}
	switch currentSpec.kind {
	case "http":
		if trimmed == "latest" {
			return currentSpec.name, nil
		}
		if !strictSemverPattern.MatchString(trimmed) && !releaseChannelPattern.MatchString(trimmed) {
			return "", errors.ErrInvalidArgument.New("Invalid HTTP(S) target version or channel: " + trimmed)
		}
		return currentSpec.name + "#" + trimmed, nil
	case "npm":
		next := "npm:" + currentSpec.name + "@" + trimmed
		if _, err := parseSource(next); err != nil {
			return "", err
		}
		return next, nil
	case "github":
		if trimmed == "latest" {
			next := formatCanonicalGitHubSpec(currentSpec.name, currentSpec.subdir, "")
			if !roundTripsGitHubSpec(next, currentSpec.name, currentSpec.subdir, "") {
				return "", errors.ErrInvalidArgument.New("Cannot switch to latest for GitHub subdirectory that requires a tree URL ref")
			}
			return next, nil
		}
		if !validGitHubRef(trimmed) {
			return "", errors.ErrInvalidArgument.New("Invalid GitHub target ref: " + trimmed)
		}
		targetRef := trimmed
		if commitSHA.MatchString(trimmed) {
			targetRef = strings.ToLower(trimmed)
		}
		return formatCanonicalGitHubSpec(currentSpec.name, currentSpec.subdir, targetRef), nil
	default:
		return "", errors.ErrInvalidArgument.New("Plugin source kind does not support version switching: " + currentSpec.kind)
	}
}

func computeSwitchDiff(oldRow model.PluginPackage, oldManifest, newManifest model.PluginManifest) (addedPerms, removedPerms, removedAutos, removedBots, unknownConfigKeys []string) {
	oldPerms := oldManifest.PermissionSet()
	newPerms := newManifest.PermissionSet()
	for _, p := range newManifest.SortedPermissions() {
		if !oldPerms.Has(p) {
			addedPerms = append(addedPerms, p)
		}
	}
	for _, p := range oldManifest.SortedPermissions() {
		if !newPerms.Has(p) {
			removedPerms = append(removedPerms, p)
		}
	}
	if oldManifest.Automation != nil {
		for _, r := range oldManifest.Automation.Rules {
			if _, ok := findManifestAutomationRule(newManifest, r.Key); !ok {
				removedAutos = append(removedAutos, r.Key)
			}
		}
		for _, b := range oldManifest.Automation.Bots {
			if !newManifest.HasAutomationBotKey(b.Key) {
				removedBots = append(removedBots, b.Key)
			}
		}
	}
	slices.Sort(removedAutos)
	slices.Sort(removedBots)

	if len(bytes.TrimSpace(oldRow.UserConfig.Bytes())) > 0 {
		if userMap, err := decodeConfigObject(oldRow.UserConfig.Bytes()); err == nil && len(userMap) > 0 {
			declared := map[string]bool{}
			if len(bytes.TrimSpace(newManifest.ConfigSchema)) > 0 {
				var schemaDoc struct {
					Properties map[string]any `json:"properties"`
				}
				if json.Unmarshal(newManifest.ConfigSchema, &schemaDoc) == nil {
					for k := range schemaDoc.Properties {
						declared[k] = true
					}
				}
			}
			for k := range userMap {
				if !declared[k] {
					unknownConfigKeys = append(unknownConfigKeys, k)
				}
			}
			slices.Sort(unknownConfigKeys)
		}
	}
	return addedPerms, removedPerms, removedAutos, removedBots, unknownConfigKeys
}

func (s *Service) listGitHubVersions(ctx context.Context, spec sourceSpec, currentRev string, allowAPIWindowFallback bool) (map[string]string, []model.PluginVersionEntry, bool, error) {
	webBase, err := s.sources.effectiveGitHubWeb()
	if err != nil {
		return nil, nil, false, err
	}
	latestTag, effRepo, noPluginRel, err := s.sources.detectGitHubLatestPluginRelease(ctx, spec.name)
	if err != nil {
		return nil, nil, false, err
	}
	channels := map[string]string{}
	if !noPluginRel && latestTag != "" {
		channels["latest"] = latestTag
	}

	byTag := map[string]model.PluginVersionEntry{}
	atomTotal := 0
	atomFilteredOut := 0
	atomOK := false

	atomData, atomErr := s.sources.getSource(ctx, webBase, webBase+"/"+effRepo+"/releases.atom", "application/atom+xml, application/xml, text/xml", maxAtomFeedBytes)
	if atomErr == nil {
		entries, total, pErr := parseGitHubReleasesAtom(atomData)
		if pErr == nil {
			atomOK = true
			atomTotal = total
			for _, e := range entries {
				if !isReleaseSemverTag(e.Tag) || !validGitHubRef(e.Tag) {
					atomFilteredOut++
					continue
				}
				if _, dup := byTag[e.Tag]; !dup {
					byTag[e.Tag] = model.PluginVersionEntry{
						Version:     e.Tag,
						PublishedAt: e.PublishedAt,
						Changelog:   e.Changelog,
					}
				}
			}
		}
	} else if !errors.Is(atomErr, sourceHTTPStatus(http.StatusNotFound)) {
		return nil, nil, false, atomErr
	}

	needWindowFill := allowAPIWindowFallback && ((atomTotal >= 10 && atomFilteredOut > 0) || len(byTag) == 0)
	if needWindowFill {
		api := cmp.Or(s.sources.githubAPI, githubAPI)
		data, apiErr := s.sources.getSource(ctx, api, api+"/repos/"+effRepo+"/releases?per_page=50", "application/vnd.github+json", maxPackument)
		if apiErr == nil {
			var releases []struct {
				TagName     string `json:"tag_name"`
				PublishedAt string `json:"published_at"`
				Body        string `json:"body"`
				Draft       bool   `json:"draft"`
			}
			if err := json.Unmarshal(data, &releases); err != nil {
				return nil, nil, false, errors.ErrInvalidArgument.Wrap(err, "Invalid GitHub releases response")
			}
			for _, rel := range releases {
				tag := strings.TrimSpace(rel.TagName)
				if rel.Draft || !isReleaseSemverTag(tag) || !validGitHubRef(tag) {
					continue
				}
				existing, exists := byTag[tag]
				if !exists {
					byTag[tag] = model.PluginVersionEntry{
						Version:     tag,
						PublishedAt: rel.PublishedAt,
						Changelog:   rel.Body,
					}
				} else {
					if existing.PublishedAt == "" {
						existing.PublishedAt = rel.PublishedAt
					}
					if existing.Changelog == "" {
						existing.Changelog = rel.Body
					}
					byTag[tag] = existing
				}
			}
		} else if atomOK && (errors.Is(apiErr, sourceHTTPStatus(http.StatusForbidden)) || errors.Is(apiErr, sourceHTTPStatus(http.StatusTooManyRequests))) {
			_ = apiErr
		} else if !atomOK && !errors.Is(apiErr, sourceHTTPStatus(http.StatusNotFound)) {
			return nil, nil, false, apiErr
		}
	}

	tags := slices.Collect(maps.Keys(byTag))
	slices.SortFunc(tags, compareSemverDesc)
	versions := make([]model.PluginVersionEntry, 0, len(tags))
	for _, tag := range tags {
		entry := byTag[tag]
		if channels["latest"] == tag {
			entry.Channels = []string{"latest"}
		}
		entry.Current = tag == currentRev
		versions = append(versions, entry)
	}
	return channels, versions, false, nil
}

func (s *Service) resolveGitHubSwitchSubdir(ctx context.Context, spec sourceSpec) string {
	if spec.kind != "github" || spec.tree == "" {
		return spec.subdir
	}
	reqCtx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	api := cmp.Or(s.sources.githubAPI, githubAPI)
	repo := api + "/repos/" + spec.name
	if _, _, resolvedSubdir, err := s.sources.resolveGitHubRef(reqCtx, api, repo, spec.tree, spec.ref, spec.subdir); err == nil {
		return resolvedSubdir
	}
	return spec.subdir
}

// SwitchPluginVersion previews (dryRun=true) or switches a source-tracked plugin to a target version or channel,
// updating source_spec to lock to a SemVer/SHA or track a channel.
func (s *Service) SwitchPluginVersion(ctx context.Context, name string, opts model.PluginSwitchVersionOptions) (model.PluginSwitchVersionResult, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginSwitchVersionResult{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginSwitchVersionResult{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + name)
	}
	if err := checkHookReplacement(ctx, name); err != nil {
		return model.PluginSwitchVersionResult{}, err
	}
	if err := s.reservedPackage(name); err != nil {
		return model.PluginSwitchVersionResult{}, err
	}
	row, err := s.packageRow(ctx, name)
	if err != nil {
		return model.PluginSwitchVersionResult{}, err
	}
	if row.Source.Spec == "" {
		return model.PluginSwitchVersionResult{}, errors.ErrInvalidArgument.New("Plugin has no tracked remote source: " + name)
	}
	currentSpec, err := parseSource(row.Source.Spec)
	if err != nil {
		return model.PluginSwitchVersionResult{}, err
	}
	if currentSpec.kind == "github" {
		currentSpec.subdir = s.resolveGitHubSwitchSubdir(ctx, currentSpec)
	}
	trimmedTarget := strings.TrimSpace(opts.Target)
	nextSpec, err := buildSwitchTargetSpec(currentSpec, trimmedTarget)
	if err != nil {
		return model.PluginSwitchVersionResult{}, err
	}
	disallowBranch := false
	if currentSpec.kind == "github" {
		disallowBranch = trimmedTarget == "latest" || isReleaseSemverTag(trimmedTarget)
	}

	res, err := s.sources.resolveWithOptions(ctx, nextSpec, resolveOptions{
		expectedName:           row.Name,
		disallowBranchFallback: disallowBranch,
		allowSourceFallback:    opts.DryRun || opts.ApprovedDigest != "",
	})
	if err != nil {
		return model.PluginSwitchVersionResult{}, err
	}
	if res.collection != nil {
		return model.PluginSwitchVersionResult{}, formatCollectionSourceError(res.collection)
	}
	bundle, source, ignored := res.bundle, res.source, res.ignored
	if bundle.Manifest.Name != row.Name {
		return model.PluginSwitchVersionResult{}, errSourceChanged
	}
	if err := s.ValidatePackage(ctx, bundle); err != nil {
		return model.PluginSwitchVersionResult{}, err
	}

	oldManifest, _ := row.Manifest.Decode[model.PluginManifest]()
	candDigest := bundleDigest(bundle)
	scanRes := scanBundle(bundle)
	var serverHandlers map[string]model.PluginUIServerHandler
	if bundle.Manifest.HasServer() {
		if res, bErr := bundleBackend(ctx, bundle); bErr == nil {
			serverHandlers = res.serverHandlers
		}
	}
	candCaps := ExtractCapabilities(bundle, candDigest, scanRes, serverHandlers)
	oldApproved := decodeApprovedCapabilities(row.ApprovedCapabilitiesJSON)
	approvalRequired := !s.autoApproveEnabled() && (CapabilitiesExceed(candCaps, oldApproved, row.ApprovedBy == "") || pinnedGitHubTagDigestChanged(row, source.Spec, candDigest))

	addedPerms, removedPerms, removedAutos, removedBots, unknownCfg := computeSwitchDiff(row, oldManifest, bundle.Manifest)

	uiDigest := ""
	if bundle.Manifest.UI.HasViews() {
		if snap, snapErr := uiSnapshot(bundle); snapErr == nil {
			uiDigest = snap.digest
		}
	}
	preview := buildPluginPreview(bundle, candDigest, &source, uiDigest, ignored, scanRes)
	if preview.Source != nil {
		if res.explicitSubdir != "" {
			preview.Source.Subdir = res.explicitSubdir
		}
		if res.discoveredSubdir != "" {
			preview.Source.DiscoveredSubdir = res.discoveredSubdir
		}
		if res.resolvedFrom != "" {
			preview.Source.ResolvedFrom = res.resolvedFrom
		}
	}

	result := model.PluginSwitchVersionResult{
		Name:               row.Name,
		DryRun:             opts.DryRun,
		Switched:           false,
		FromVersion:        oldManifest.Version,
		ToVersion:          bundle.Manifest.Version,
		Target:             strings.TrimSpace(opts.Target),
		SourceSpec:         source.Spec,
		Revision:           source.Revision,
		Digest:             candDigest,
		ApprovalRequired:   approvalRequired,
		AddedPermissions:   addedPerms,
		RemovedPermissions: removedPerms,
		RemovedAutomations: removedAutos,
		RemovedBots:        removedBots,
		UnknownConfigKeys:  unknownCfg,
		Preview:            &preview,
	}
	if opts.DryRun {
		return result, nil
	}

	installCtx := ctx
	if opts.ApprovedDigest != "" {
		installCtx, err = attachApprovedDigest(ctx, bundle, opts.ApprovedDigest)
		if err != nil {
			return model.PluginSwitchVersionResult{}, err
		}
	}
	if _, err := s.install(installCtx, bundle, "", source, &row); err != nil {
		return model.PluginSwitchVersionResult{}, err
	}
	s.checkMu.Lock()
	delete(s.checks, row.Name)
	s.checkMu.Unlock()

	result.Switched = true
	return result, nil
}
