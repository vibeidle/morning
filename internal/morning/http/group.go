package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// handleGroups lists synced groups.
//
//	@Summary		List groups
//	@Description	Query current server-side group information, sorted stably by ascending sortName and source ID, default 100 and maximum 500 items. keyword uses case-sensitive literal substring matching on name or remark before pagination; total is the matching count. Clear cursors when changing filters. Members are not embedded. Deleting local information does not dissolve the native group.
//
//	@Description	Sort stably by ascending sortName and ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listGroups
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Param			keyword		query	string	false	"Case-sensitive literal substring match on name or remark; % and _ are not wildcards"				maxlength(4096)
//
//	@Param			after		query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before		query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit		query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[GroupsResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/groups [get]
func (s *Service) handleGroups(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	page, ok := directoryListPage(c)
	if !ok {
		return
	}
	var query DirectorySearchQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid directory search."))
		return
	}
	var total int64
	items, pagination, err := readList(c, page, func(page model.Page) ([]model.Group, error) {
		rows, count, err := s.channels.ListGroups(c.Request.Context(), string(resource.ID), model.GroupFilter{After: page.After, Before: page.Before, Limit: page.Limit, Keyword: query.Keyword})
		total = count
		return rows, err
	}, func(v model.Group) string { return model.DirectoryPosition(v.SortName, v.ID) })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	response := GroupsResp{Pagination: pagination, ChannelID: string(resource.ID), Items: GroupResps(items), Total: new(total)}
	basehttp.JSON(c, http.StatusOK, response)
}

// handleGroup gets saved group information.
//
//	@Summary		Get a group
//	@Description	Read saved group information by Channel and source key, using the cache by default. Returns GroupResp without members; read members from /api/v1/channels/{channelID}/groups/{groupID}/members (even after flush=1 refreshes cached members).
//	@ID				getGroup
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//
//	@Param			flush		query	boolean	false	"1/true fetches full group details and members from the online Channel and updates the local cache; the response still returns GroupResp without members (read them from /groups/{groupID}/members), and failure leaves the cache unchanged"
//
//	@Param			groupID		path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[GroupResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/groups/{groupID} [get]
func (s *Service) handleGroup(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	key, ok := sourceKey(c, "groupID")
	if !ok {
		return
	}
	flush, ok := queryBool(c, "flush")
	if !ok {
		return
	}
	value, err := s.channels.GetGroup(c.Request.Context(), string(resource.ID), key, flush != nil && *flush)
	if err != nil {
		failSource(c, err)
		return
	}
	basehttp.JSON(c, http.StatusOK, NewGroupResp(value))
}

// handleMembers lists group members.
//
//	@Summary		List group members
//	@Description	Read the cache by default; flush=1 refreshes full group information and members before pagination. Sort by ascending sortName and contactID, default 100 and maximum 500 items. Group nicknames are independent of contacts and other groups.
//
//	@Description	Sort stably by ascending sortName and ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listGroupMembers
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//
//	@Param			flush		query	boolean	false	"1/true fetches full information from the online Channel and updates the local cache; failure leaves the cache unchanged"
//
//	@Param			groupID		path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Param			contactID	query	string	false	"Return only group memberships for this source contact"
//	@Param			keyword		query	string	false	"Substring, full pinyin, or initials filter on member nickname/remark/name/ID (cannot combine with flush=1)"	maxlength(4096)
//	@Param			filter		query	string	false	"Filter by friend relationship (cannot combine with flush=1)"													Enums(all,friend,stranger)
//
//	@Param			after		query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"										maxlength(8192)
//	@Param			before		query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"				maxlength(8192)
//	@Param			limit		query	int		false	"Maximum number of items to return"																				default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[MembersResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/groups/{groupID}/members [get]
func (s *Service) handleMembers(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	key, ok := sourceKey(c, "groupID")
	if !ok {
		return
	}
	page, ok := directoryListPage(c)
	if !ok {
		return
	}
	flush, ok := queryBool(c, "flush")
	if !ok {
		return
	}
	contactID := c.Query("contactID")
	keyword, hasKeyword := c.GetQuery("keyword")
	filter, hasFilter := c.GetQuery("filter")
	var total int64
	refresh := flush != nil && *flush
	if p := auth.FromContext(c.Request.Context()); p != nil && p.Kind == auth.InstanceLink {
		if hasKeyword || hasFilter {
			basehttp.Fail(c, errors.ErrPermissionDenied.New("Instance links cannot query enhanced group members"))
			return
		}
		rows, pagination, err := readList(c, page, func(page model.Page) ([]model.GroupMember, error) {
			items, count, err := s.channels.ListGroupMembers(c.Request.Context(), string(resource.ID), key, contactID, page, refresh)
			total = count
			refresh = false
			return items, err
		}, func(v model.GroupMember) string {
			return model.DirectoryPosition(v.SortName, v.ContactID)
		})
		if err != nil {
			failSource(c, err)
			return
		}
		response := MembersResp{Pagination: pagination, ChannelID: string(resource.ID), GroupID: key, Items: GroupMemberResps(rows), Total: new(total)}
		basehttp.JSON(c, http.StatusOK, response)
		return
	}
	if refresh && (hasKeyword || hasFilter) {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("flush=1 cannot be combined with keyword or filter"))
		return
	}
	items, pagination, err := readList(c, page, func(page model.Page) ([]model.GroupMemberView, error) {
		rows, count, err := s.channels.ListGroupMemberViews(c.Request.Context(), string(resource.ID), key, contactID, keyword, filter, page, refresh)
		total = count
		refresh = false
		return rows, err
	}, func(v model.GroupMemberView) string {
		return model.DirectoryPosition(v.Member.SortName, v.Member.ContactID)
	})
	if err != nil {
		failSource(c, err)
		return
	}
	response := MembersResp{Pagination: pagination, ChannelID: string(resource.ID), GroupID: key, Items: GroupMemberViewResps(items), Total: new(total)}
	basehttp.JSON(c, http.StatusOK, response)
}
