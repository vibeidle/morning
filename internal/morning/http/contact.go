package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// handleContacts lists synced contacts.
//
//	@Summary		List contacts
//	@Description	Query contacts synced to the server, sorted stably by ascending sortName and source ID, default 100 and maximum 500 items. keyword uses case-sensitive literal substring matching on name or remark; phone/email match array elements exactly, and other filters match individual columns exactly. Conditions are ANDed before pagination; total is the matching count. Clear cursors when changing filters. A full snapshot deletes source keys absent from that sync.
//
//	@Description	Sort stably by ascending sortName and ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listContacts
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Param			keyword		query	string	false	"Case-sensitive literal substring match on name or remark; % and _ are not wildcards"	maxlength(4096)
//	@Param			phone		query	string	false	"Exact filter"
//	@Param			email		query	string	false	"Exact filter"
//	@Param			company		query	string	false	"Exact filter"
//	@Param			department	query	string	false	"Exact filter"
//	@Param			job			query	string	false	"Exact filter"
//	@Param			isContact	query	boolean	false	"Address book flag; records with no reported flag are treated as false"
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
//	@Success		200	{object}	SuccessResp[ContactsResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/contacts [get]
func (s *Service) handleContacts(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	page, ok := directoryListPage(c)
	if !ok {
		return
	}
	isContact, ok := queryBool(c, "isContact")
	if !ok {
		return
	}
	var query DirectorySearchQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid directory search."))
		return
	}
	filter := model.ContactFilter{After: page.After, Limit: page.Limit, Keyword: query.Keyword, Phone: c.Query("phone"), Email: c.Query("email"), Company: c.Query("company"), Department: c.Query("department"), Job: c.Query("job"), IsContact: isContact}
	var total int64
	items, pagination, err := readList(c, page, func(page model.Page) ([]model.Contact, error) {
		filter.After, filter.Before, filter.Limit = page.After, page.Before, page.Limit
		rows, count, err := s.channels.ListContacts(c.Request.Context(), string(resource.ID), filter)
		total = count
		return rows, err
	}, func(v model.Contact) string { return model.DirectoryPosition(v.SortName, v.ID) })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	response := ContactsResp{Pagination: pagination, ChannelID: string(resource.ID), Items: ContactResps(items), Total: new(total)}
	basehttp.JSON(c, http.StatusOK, response)
}

// handleContact gets a saved contact.
//
//	@Summary		Get a contact
//	@Description	Read a synced contact by Channel and source business key; deleted items return 404. displayName uses the source's synced value; groups lists only synced group memberships and group nicknames, not all source groups. Read the cache by default; flush=1 refreshes only this contact without scanning or refreshing groups; unknown scalar values use zero values.
//	@ID				getContact
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//
//	@Param			flush		query	boolean	false	"1/true fetches full information from the online Channel and updates the local cache; failure leaves the cache unchanged"
//
//	@Param			contactID	path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[ContactResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/contacts/{contactID} [get]
func (s *Service) handleContact(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	key, ok := sourceKey(c, "contactID")
	if !ok {
		return
	}
	flush, ok := queryBool(c, "flush")
	if !ok {
		return
	}
	value, groups, err := s.channels.GetContactDetail(c.Request.Context(), string(resource.ID), key, flush != nil && *flush)
	if err != nil {
		failSource(c, err)
		return
	}
	response := NewContactResp(value)
	memberships := make([]ContactGroupResp, 0, len(groups))
	for _, g := range groups {
		memberships = append(memberships, ContactGroupResp{GroupID: g.GroupID, GroupName: g.GroupName, NickName: g.NickName})
	}
	response.Groups = &memberships
	basehttp.JSON(c, http.StatusOK, response)
}
