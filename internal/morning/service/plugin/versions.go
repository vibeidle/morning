package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"maps"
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

	channels, versions, directArchive, err := s.listSourceVersions(reqCtx, spec, row.Name, currentManifest.Version, row.Source.Revision)
	if err != nil {
		return model.PluginVersionsResult{}, err
	}
	if directArchive {
		res.SupportsVersions = false
		res.DirectArchive = true
		return res, nil
	}
	res.Channels = channels
	res.Versions = versions
	return res, nil
}

func (s *Service) listSourceVersions(ctx context.Context, spec sourceSpec, expectedName, currentVersion, currentRev string) (map[string]string, []model.PluginVersionEntry, bool, error) {
	channels := map[string]string{}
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
		channels = maps.Clone(manifest.Channels)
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
		channels = maps.Clone(packument.Tags)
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
		api := cmp.Or(s.sources.githubAPI, githubAPI)
		data, err := s.sources.getSource(ctx, api, api+"/repos/"+spec.name+"/releases?per_page=50", "application/vnd.github+json", maxPackument)
		if err != nil {
			return nil, nil, false, err
		}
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
			if rel.Draft || strings.TrimSpace(rel.TagName) == "" {
				continue
			}
			versions = append(versions, model.PluginVersionEntry{
				Version:     rel.TagName,
				PublishedAt: rel.PublishedAt,
				Changelog:   rel.Body,
				Current:     rel.TagName == currentVersion || strings.TrimPrefix(rel.TagName, "v") == currentVersion || rel.TagName == spec.ref,
			})
		}
		return channels, versions, false, nil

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

// compareSemver compares two SemVer 2.0.0 version strings in ascending precedence order.
func compareSemver(a, b string) int {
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
		if !validGitHubRef(trimmed) {
			return "", errors.ErrInvalidArgument.New("Invalid GitHub target ref: " + trimmed)
		}
		baseSpec := "github:" + currentSpec.name
		if currentSpec.subdir != "" {
			baseSpec += "/" + currentSpec.subdir
		}
		return baseSpec + "#" + trimmed, nil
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

func (s *Service) isGitHubReleaseTag(ctx context.Context, spec sourceSpec, target string) (bool, error) {
	if spec.kind != "github" || target == "" {
		return false, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	api := cmp.Or(s.sources.githubAPI, githubAPI)
	data, err := s.sources.getSource(reqCtx, api, api+"/repos/"+spec.name+"/releases?per_page=50", "application/vnd.github+json", maxPackument)
	if err != nil {
		return false, err
	}
	var releases []struct {
		TagName string `json:"tag_name"`
		Draft   bool   `json:"draft"`
	}
	if err := json.Unmarshal(data, &releases); err != nil {
		return false, err
	}
	for _, rel := range releases {
		if !rel.Draft && rel.TagName == target {
			return true, nil
		}
	}
	return false, nil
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
	resolvedSubdir := currentSpec.subdir
	if currentSpec.kind == "github" {
		resolvedSubdir = s.resolveGitHubSwitchSubdir(ctx, currentSpec)
		currentSpec.subdir = resolvedSubdir
	}
	trimmedTarget := strings.TrimSpace(opts.Target)
	nextSpec, err := buildSwitchTargetSpec(currentSpec, trimmedTarget)
	if err != nil {
		return model.PluginSwitchVersionResult{}, err
	}
	pinGitHubSHA := false
	if currentSpec.kind == "github" {
		if commitSHA.MatchString(trimmedTarget) {
			pinGitHubSHA = true
		} else {
			isRel, relErr := s.isGitHubReleaseTag(ctx, currentSpec, trimmedTarget)
			if relErr != nil {
				return model.PluginSwitchVersionResult{}, relErr
			}
			pinGitHubSHA = isRel
		}
	}

	bundle, source, ignored, err := s.sources.resolveWithStats(ctx, nextSpec)
	if err != nil {
		return model.PluginSwitchVersionResult{}, err
	}
	if pinGitHubSHA && commitSHA.MatchString(source.Revision) {
		baseSpec := "github:" + currentSpec.name
		if resolvedSubdir != "" {
			baseSpec += "/" + resolvedSubdir
		}
		source.Spec = baseSpec + "#" + strings.ToLower(source.Revision)
	}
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
	approvalRequired := !s.autoApproveEnabled() && CapabilitiesExceed(candCaps, oldApproved, row.ApprovedBy == "")

	addedPerms, removedPerms, removedAutos, removedBots, unknownCfg := computeSwitchDiff(row, oldManifest, bundle.Manifest)

	uiDigest := ""
	if bundle.Manifest.UI.HasViews() {
		if snap, snapErr := uiSnapshot(bundle); snapErr == nil {
			uiDigest = snap.digest
		}
	}
	preview := buildPluginPreview(bundle, candDigest, &source, uiDigest, ignored, scanRes)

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
