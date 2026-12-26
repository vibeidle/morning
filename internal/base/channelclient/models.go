package channelclient

import (
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// Resource protocol constants mirrored from pkg/channel/model.
const (
	UIManifestResourceURI = channelmodel.UIManifestResourceURI
	UIManifestMIMEType    = channelmodel.UIManifestMIMEType
	SkillMIMEType         = channelmodel.SkillMIMEType
	MetaSHA256Key         = channelmodel.MetaSHA256Key
	MaxChannelSkills      = channelmodel.MaxChannelSkills
	MaxChannelSkillBytes  = channelmodel.MaxChannelSkillBytes
)

// Wire DTO aliases reuse pkg/channel/model as the single wire DTO source of truth.
type (
	// ResourceSpec describes one read-only resource exposed by a Channel.
	ResourceSpec = channelmodel.ResourceSpec

	// ResourceListResult is one page of declared Channel resources.
	ResourceListResult = channelmodel.ResourceListResult

	// ResourceContent is one content entry returned by reading a resource URI.
	ResourceContent = channelmodel.ResourceContent

	// ResourceReadResult is the payload returned when reading a Channel resource.
	ResourceReadResult = channelmodel.ResourceReadResult

	// ContactResp is a source protocol value decoded by morning at the Channel HTTP boundary, without local database ownership.
	ContactResp = channelmodel.Contact

	// GroupResp is a source protocol value decoded by morning at the Channel HTTP boundary, without local database ownership.
	GroupResp = channelmodel.Group

	// GroupMemberResp is a source protocol value decoded by morning at the Channel HTTP boundary, without local database ownership.
	GroupMemberResp = channelmodel.GroupMember

	// InfoResp is a source protocol value decoded by morning at the Channel HTTP boundary, without local database ownership.
	InfoResp = channelmodel.ChannelInfo

	// ChannelIcon is a source protocol icon value decoded by morning at the Channel HTTP boundary.
	ChannelIcon = channelmodel.ChannelIcon

	// SessionResp is a source protocol value decoded by morning at the Channel HTTP boundary, without local database ownership.
	SessionResp = channelmodel.Session

	// CancelSessionResp reports whether the source found and canceled the Run.
	CancelSessionResp = channelmodel.SessionCanceled

	// PageQuery contains bidirectional pagination arguments; After and Before are mutually exclusive.
	PageQuery = channelmodel.PageQuery

	// MessageRemoved identifies a message revoked by the source without including its full content.
	MessageRemoved = channelmodel.MessageRemoved

	// MessageQuery uses a [start,end) time range; dates mean local midnight.
	MessageQuery = channelmodel.MessageQuery

	// MessageSearchQuery searches messages within one session or across all sessions by literal substring.
	MessageSearchQuery = channelmodel.MessageSearchQuery

	// SendMedia is an attachment to send; HTTP download URLs apply only to this execution, while media references retain provider identity.
	SendMedia = channelmodel.SendMedia

	// MessageEstimateQuery selects a source-local range, aligned outward to the effective granularity.
	MessageEstimateQuery = channelmodel.MessageEstimateQuery

	// MessageEstimateCounts counts top-level messages with known times, without quoted or forwarded children.
	MessageEstimateCounts = channelmodel.MessageEstimateCounts

	// MessageEstimateItem contains a nonempty half-open bucket within the effective range.
	MessageEstimateItem = channelmodel.MessageEstimateItem

	// MessageEstimate contains complete counts; unfinished statistics return a retryable unavailable error.
	MessageEstimate = channelmodel.MessageEstimate

	// SubsessionResp is a complete snapshot of a source subsession.
	SubsessionResp = channelmodel.Subsession

	// SubsessionSummary is only for displaying anchor messages, not a replacement for a source subsession snapshot.
	SubsessionSummary = channelmodel.SubsessionSummary

	// SyncResult describes a completely validated stream.
	SyncResult = channelmodel.SyncTrailer

	// SyncDelta is source data from sync.delta; complete values replace records, and members are replaced as a whole with their group.
	SyncDelta = channelmodel.SyncDelta

	// FileResolveReq asks a Channel for download URLs for its own file references.
	FileResolveReq = channelmodel.FileResolveRequest

	// ToolSpec is a complete source tool declaration.
	ToolSpec = channelmodel.ToolSpec
)
