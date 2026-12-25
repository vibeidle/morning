package http

import (
	"strconv"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (s *Service) initPersonRouter(api *gin.RouterGroup) {
	persons := api.Group("/persons", s.requireEntities)
	persons.POST("/link", s.handleLinkPerson)
	persons.POST("/unlink", s.handleUnlinkPerson)
	persons.GET("/suggestions", s.handlePersonSuggestions)
	persons.GET("/exclusions", s.handleListPersonExclusions)
	persons.POST("/exclusions", s.handleDismissPersonPair)
	persons.DELETE("/exclusions", s.handleUndoDismissPersonPair)
	persons.PUT("/:personID", s.handleUpdatePerson)
}

// handleUpdatePerson updates a Person's displayName and/or note.
//
//	@Summary		Update a Person
//	@Description	Administrator only. Updates displayName and/or note on an existing natural Person.
//	@ID				updatePerson
//	@Tags			Entity
//	@Accept			json
//	@Produce		json
//	@Param			personID	path		string			true	"Person ID (per_ prefix)"
//	@Param			body		body		PersonUpdateReq	true	"Person update fields"
//	@Success		200			{object}	SuccessResp[PersonResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Permission denied"
//	@Failure		404			{object}	basehttp.Response	"Person not found"
//	@Failure		default		{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/persons/{personID} [put]
func (s *Service) handleUpdatePerson(c *gin.Context) {
	personID := base.PersonID(c.Param("personID"))
	if err := personID.Validate(); err != nil {
		basehttp.Fail(c, err)
		return
	}
	var in PersonUpdateReq
	if !readConfigJSON(c, &in) {
		return
	}
	if in.DisplayName == nil && in.Note == nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Provide displayName or note"))
		return
	}
	res, err := s.entities.UpdatePerson(c.Request.Context(), personID, model.PersonUpdateInput{
		DisplayName: in.DisplayName,
		Note:        in.Note,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, *personResp(&res))
}

// handleListPersonExclusions lists persisted non-same-person exclusions.
//
//	@Summary		List person merge exclusions
//	@Description	Administrator only. Lists persisted pairs marked as not the same person, optionally filtered by a contact identity URI.
//	@ID				listPersonExclusions
//	@Tags			Entity
//	@Produce		json
//	@Param			uri		query		string	false	"Optional contact identity URI filter"
//	@Success		200		{object}	SuccessResp[PersonExclusionsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/persons/exclusions [get]
func (s *Service) handleListPersonExclusions(c *gin.Context) {
	rows, err := s.entities.ListPersonLinkExclusions(c.Request.Context(), c.Query("uri"))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := make([]PersonExclusionResp, 0, len(rows))
	for _, r := range rows {
		out = append(out, PersonExclusionResp{
			URIA:        r.URIA,
			URIB:        r.URIB,
			Reason:      r.Reason,
			DismissedBy: r.DismissedBy,
			CreatedAt:   r.CreatedAt.Local(),
		})
	}
	basehttp.Success(c, PersonExclusionsResp{Items: out})
}

// handleDismissPersonPair records that two contact identities are not the same person.
//
//	@Summary		Dismiss a person merge candidate pair
//	@Description	Administrator only. Persistently records that two distinct contact accounts are not the same person. Returns 409 if both accounts are currently linked to the same Person.
//	@ID				dismissPersonPair
//	@Tags			Entity
//	@Accept			json
//	@Produce		json
//	@Param			body	body		PersonExclusionReq	true	"Exclusion pair"
//	@Success		200		{object}	SuccessResp[PersonExclusionResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		409		{object}	basehttp.Response	"Accounts are currently linked to the same Person"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/persons/exclusions [post]
func (s *Service) handleDismissPersonPair(c *gin.Context) {
	var in PersonExclusionReq
	if !readConfigJSON(c, &in) {
		return
	}
	row, err := s.entities.DismissPersonPair(c.Request.Context(), in.URIA, in.URIB, in.Reason, model.IdentityNoteSourceHuman)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, PersonExclusionResp{
		URIA:        row.URIA,
		URIB:        row.URIB,
		Reason:      row.Reason,
		DismissedBy: row.DismissedBy,
		CreatedAt:   row.CreatedAt.Local(),
	})
}

// handleUndoDismissPersonPair removes a previously recorded non-same-person exclusion.
//
//	@Summary		Delete a person merge exclusion
//	@Description	Administrator only. Deletes a persisted non-same-person exclusion pair so future suggestions may surface it again.
//	@ID				undoDismissPersonPair
//	@Tags			Entity
//	@Produce		json
//	@Param			uriA	query		string	true	"First contact identity URI"
//	@Param			uriB	query		string	true	"Second contact identity URI"
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		404		{object}	basehttp.Response	"Exclusion not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/persons/exclusions [delete]
func (s *Service) handleUndoDismissPersonPair(c *gin.Context) {
	uriA, uriB := c.Query("uriA"), c.Query("uriB")
	if uriA == "" || uriB == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Provide uriA and uriB"))
		return
	}
	if err := s.entities.UndoDismissPersonPair(c.Request.Context(), uriA, uriB); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, map[string]any{"removed": true})
}

// handleLinkPerson links two or more cross-channel contact identities into one natural Person.
//
//	@Summary		Link contact accounts into a Person
//	@Description	Administrator only. Links at least two valid, normalized, non-coding-agent contact identity URIs into one natural Person. Merges cleanly if one account already belongs to a Person; rejects cross-merge ambiguity across distinct Persons or invalid channels with 400. Never alters existing Automation sender snapshots.
//	@ID				linkPerson
//	@Tags			Entity
//	@Accept			json
//	@Produce		json
//	@Param			body	body		PersonLinkReq	true	"Person link parameters"
//	@Success		200		{object}	SuccessResp[PersonResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter or cross-merge conflict"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/persons/link [post]
func (s *Service) handleLinkPerson(c *gin.Context) {
	var in PersonLinkReq
	if !readConfigJSON(c, &in) {
		return
	}
	res, err := s.entities.LinkPerson(c.Request.Context(), in.IdentityURIs, in.DisplayName)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, *personResp(&res))
}

// handleUnlinkPerson detaches a contact account from its Person.
//
//	@Summary		Unlink a contact account from its Person
//	@Description	Administrator only. Detaches the given identity URI from its Person; if fewer than two accounts remain, deletes the singleton Person record cleanly.
//	@ID				unlinkPerson
//	@Tags			Entity
//	@Accept			json
//	@Produce		json
//	@Param			body	body		PersonUnlinkReq	true	"Person unlink parameters"
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		404		{object}	basehttp.Response	"Account link not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/persons/unlink [post]
func (s *Service) handleUnlinkPerson(c *gin.Context) {
	var in PersonUnlinkReq
	if !readConfigJSON(c, &in) {
		return
	}
	if in.IdentityURI == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Provide identityURI"))
		return
	}
	if err := s.entities.UnlinkPerson(c.Request.Context(), in.IdentityURI); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, map[string]any{"unlinked": true})
}

// handlePersonSuggestions computes deterministic cross-channel merge suggestions from synced contacts.
//
//	@Summary		List cross-channel person merge suggestions
//	@Description	Administrator only. Computes deterministic cross-channel merge suggestions from the in-memory directory index (shared phone/email high confidence; shared remark or name medium confidence), excluding linked pairs and persisted person_link_exclusions. Supports targeted lookup via optional uri and limit parameters.
//	@ID				listPersonSuggestions
//	@Tags			Entity
//	@Produce		json
//	@Param			uri		query		string	false	"Optional contact identity URI to filter suggestions for"
//	@Param			limit	query		int		false	"Maximum number of suggestions to return (1..200)"	default(50)	minimum(1)	maximum(200)
//	@Success		200		{object}	SuccessResp[PersonMergeSuggestionsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/persons/suggestions [get]
func (s *Service) handlePersonSuggestions(c *gin.Context) {
	filterURI := c.Query("uri")
	limit := 50
	if rawLimit := c.Query("limit"); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 1 || v > 200 {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("limit must be between 1 and 200"))
			return
		}
		limit = v
	}
	items, err := s.entities.PersonSuggestionsFiltered(c.Request.Context(), filterURI, limit)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := make([]PersonMergeSuggestionResp, 0, len(items))
	for _, item := range items {
		accounts := make([]PersonAccountResp, 0, len(item.Accounts))
		for _, acc := range item.Accounts {
			accounts = append(accounts, personAccountResp(acc))
		}
		out = append(out, PersonMergeSuggestionResp{
			Confidence:     item.Confidence,
			Reason:         item.Reason,
			MatchedValue:   item.MatchedValue,
			TargetPersonID: string(item.TargetPersonID),
			Accounts:       accounts,
		})
	}
	basehttp.Success(c, PersonMergeSuggestionsResp{Items: out})
}
