package entity

import (
	"cmp"
	"context"
	"slices"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
)

// LinkPerson links two or more cross-channel contact identities into one natural Person.
func (s *Service) LinkPerson(ctx context.Context, identityURIs []string, displayName string) (model.PersonView, error) {
	person, accounts, err := s.store.LinkPersonAccounts(ctx, identityURIs, displayName)
	if err != nil {
		return model.PersonView{}, err
	}
	views, err := s.store.PersonAccountViews(ctx, accounts)
	if err != nil {
		return model.PersonView{}, err
	}
	return model.PersonView{
		ID:          person.ID,
		DisplayName: person.DisplayName,
		Note:        person.Note,
		Accounts:    views,
		CreatedAt:   person.CreatedAt,
		UpdatedAt:   person.UpdatedAt,
	}, nil
}

// UnlinkPerson detaches one contact identity from its Person, deleting the singleton Person if fewer than 2 accounts remain.
func (s *Service) UnlinkPerson(ctx context.Context, identityURI string) error {
	_, err := s.store.UnlinkPersonAccount(ctx, identityURI)
	return err
}

// UpdatePerson updates a Person's displayName and/or note.
func (s *Service) UpdatePerson(ctx context.Context, id base.PersonID, in model.PersonUpdateInput) (model.PersonView, error) {
	person, accounts, err := s.store.UpdatePerson(ctx, id, in)
	if err != nil {
		return model.PersonView{}, err
	}
	views, err := s.store.PersonAccountViews(ctx, accounts)
	if err != nil {
		return model.PersonView{}, err
	}
	return model.PersonView{
		ID:          person.ID,
		DisplayName: person.DisplayName,
		Note:        person.Note,
		Accounts:    views,
		CreatedAt:   person.CreatedAt,
		UpdatedAt:   person.UpdatedAt,
	}, nil
}

// DismissPersonPair records a persistent non-same-person exclusion between two contact URIs.
func (s *Service) DismissPersonPair(ctx context.Context, uriA, uriB, reason, source string) (model.PersonLinkExclusion, error) {
	return s.store.DismissPersonPair(ctx, uriA, uriB, reason, source)
}

// UndoDismissPersonPair deletes a previously recorded non-same-person exclusion.
func (s *Service) UndoDismissPersonPair(ctx context.Context, uriA, uriB string) error {
	return s.store.UndoDismissPersonPair(ctx, uriA, uriB)
}

// ListPersonLinkExclusions lists persisted non-same-person exclusions, optionally filtered by a contact URI.
func (s *Service) ListPersonLinkExclusions(ctx context.Context, filterURI string) ([]model.PersonLinkExclusion, error) {
	return s.store.ListPersonLinkExclusions(ctx, filterURI)
}

// PersonSuggestions returns deterministic cross-channel merge suggestions derived from synced contacts.
func (s *Service) PersonSuggestions(ctx context.Context) ([]model.PersonMergeSuggestion, error) {
	return s.store.PersonMergeSuggestions(ctx)
}

// PersonSuggestionsFiltered returns cross-channel merge suggestions filtered by optional contact URI and limit.
func (s *Service) PersonSuggestionsFiltered(ctx context.Context, filterURI string, limit int) ([]model.PersonMergeSuggestion, error) {
	return s.store.SuggestPersonMergesFiltered(ctx, filterURI, limit)
}

// PersonForIdentity returns the Person and authorized linked accounts for rawURI, or nil if unlinked.
// Every linked account is filtered by principal.CanReadChannel so unauthorized channels are never disclosed.
// For non-admins (M11), single-visible-account persons return nil and global Person metadata is omitted.
func (s *Service) PersonForIdentity(ctx context.Context, principal *auth.Principal, rawURI string) (*model.PersonView, error) {
	person, accounts, err := s.store.PersonByIdentityURI(ctx, rawURI)
	if err != nil || person == nil {
		return nil, err
	}
	canRead := viewerCanReadChannel(ctx, principal)
	isAdmin := isFullPeopleAdmin(ctx, principal)
	authorized := make([]model.PersonAccount, 0, len(accounts))
	for _, acc := range accounts {
		_, ref, err := uri.NormalizeIdentityURI(acc.IdentityURI)
		if err != nil {
			continue
		}
		if canRead != nil && !canRead(ref.ChannelID) {
			continue
		}
		authorized = append(authorized, acc)
	}
	if !isAdmin && len(authorized) < 2 {
		return nil, nil
	}
	views, err := s.store.PersonAccountViews(ctx, authorized)
	if err != nil {
		return nil, err
	}
	if !isAdmin {
		return &model.PersonView{
			ID:       person.ID,
			Accounts: views,
		}, nil
	}
	return &model.PersonView{
		ID:          person.ID,
		DisplayName: person.DisplayName,
		Note:        person.Note,
		Accounts:    views,
		CreatedAt:   person.CreatedAt,
		UpdatedAt:   person.UpdatedAt,
	}, nil
}

// PersonAccountAdvisories inspects an Automation's frozen Senders allow/deny URI snapshot and reports
// any linked Person accounts that are not yet listed in either Allow or Deny, enabling explicit user opt-in
// without silently escalating trigger authorization.
func (s *Service) PersonAccountAdvisories(ctx context.Context, senders model.SenderSelection) ([]model.PersonAccountAdvisory, error) {
	if len(senders.Allow) == 0 && len(senders.Deny) == 0 {
		return nil, nil
	}
	listed := make(map[string]bool, len(senders.Allow)+len(senders.Deny))
	inAllow := make(map[string]bool, len(senders.Allow))
	allURIs := make([]string, 0, len(senders.Allow)+len(senders.Deny))
	for _, raw := range senders.Allow {
		if canonical, _, err := uri.NormalizeIdentityURI(raw); err == nil {
			if !listed[canonical] {
				allURIs = append(allURIs, canonical)
			}
			listed[canonical] = true
			inAllow[canonical] = true
		}
	}
	for _, raw := range senders.Deny {
		if canonical, _, err := uri.NormalizeIdentityURI(raw); err == nil {
			if !listed[canonical] {
				allURIs = append(allURIs, canonical)
			}
			listed[canonical] = true
		}
	}
	if len(allURIs) == 0 {
		return nil, nil
	}

	personByURI, accountsByPerson, err := s.store.PersonsByIdentityURIs(ctx, allURIs)
	if err != nil || len(personByURI) == 0 {
		return nil, err
	}

	type candidate struct {
		person model.Person
		list   string
	}
	byPerson := map[base.PersonID]*candidate{}
	for _, u := range allURIs {
		p, ok := personByURI[u]
		if !ok {
			continue
		}
		c, exists := byPerson[p.ID]
		if !exists {
			list := "deny"
			if inAllow[u] {
				list = "allow"
			}
			byPerson[p.ID] = &candidate{person: p, list: list}
		} else if inAllow[u] {
			c.list = "allow"
		}
	}

	missingAccounts := []model.PersonAccount{}
	missingByPerson := map[base.PersonID][]model.PersonAccount{}
	for pid := range byPerson {
		for _, acc := range accountsByPerson[pid] {
			if !listed[acc.IdentityURI] {
				missingAccounts = append(missingAccounts, acc)
				missingByPerson[pid] = append(missingByPerson[pid], acc)
			}
		}
	}
	if len(missingAccounts) == 0 {
		return nil, nil
	}

	views, err := s.store.PersonAccountViews(ctx, missingAccounts)
	if err != nil {
		return nil, err
	}
	viewByURI := make(map[string]model.PersonAccountView, len(views))
	for _, v := range views {
		viewByURI[v.IdentityURI] = v
	}

	advisories := make([]model.PersonAccountAdvisory, 0, len(missingByPerson))
	for pid, missing := range missingByPerson {
		c := byPerson[pid]
		accViews := make([]model.PersonAccountView, 0, len(missing))
		for _, acc := range missing {
			if v, ok := viewByURI[acc.IdentityURI]; ok {
				accViews = append(accViews, v)
			}
		}
		if len(accViews) == 0 {
			continue
		}
		advisories = append(advisories, model.PersonAccountAdvisory{
			PersonID:        c.person.ID,
			DisplayName:     c.person.DisplayName,
			List:            c.list,
			MissingAccounts: accViews,
		})
	}
	slices.SortFunc(advisories, func(a, b model.PersonAccountAdvisory) int {
		return cmp.Compare(string(a.PersonID), string(b.PersonID))
	})
	return advisories, nil
}
