package entity

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
)

// CreateRelation persists one validated, normalized bidirectional relation between two distinct identities.
func (s *Service) CreateRelation(ctx context.Context, in model.EntityRelationCreateInput) (model.EntityRelation, error) {
	return s.store.CreateEntityRelation(ctx, in)
}

// DeleteRelation removes one persisted bidirectional relation by its rel_ ID.
func (s *Service) DeleteRelation(ctx context.Context, id base.RelationID) error {
	return s.store.DeleteEntityRelation(ctx, id)
}

// ListRelations returns caller-authorized, self-loop-free, deduplicated bidirectional relations for rawURI.
// Enforces M11 strict endpoint authorization BEFORE any self-loop exclusion, peer folding, deduplication, or counting.
func (s *Service) ListRelations(ctx context.Context, principal *auth.Principal, rawURI, rawScope string) (model.EntityRelationsResult, error) {
	ctx, subj, err := s.loadAuthorizedSubject(ctx, principal, rawURI, rawScope, subjectLoadOpts{
		needPersonInAccountScope: true,
	})
	if err != nil {
		return model.EntityRelationsResult{}, err
	}
	return s.listRelationsForSubject(ctx, principal, subj)
}

func (s *Service) listRelationsForSubject(ctx context.Context, principal *auth.Principal, subj authorizedSubject) (model.EntityRelationsResult, error) {
	scope := subj.scope
	isAdmin := subj.isAdmin
	canRead := subj.canRead
	sameSubjectSet := subj.sameSubjectSet
	queryURIs := subj.scopeVisibleURIs

	rawEdges, err := s.store.EntityRelationsForURIs(ctx, queryURIs)
	if err != nil {
		return model.EntityRelationsResult{}, err
	}
	if len(rawEdges) == 0 {
		return model.EntityRelationsResult{Scope: scope, Items: []model.EntityRelationView{}, Total: 0}, nil
	}

	querySet := make(map[string]bool, len(queryURIs))
	for _, u := range queryURIs {
		querySet[u] = true
	}

	type authorizedEdge struct {
		edge    model.EntityRelation
		selfURI string
		peerURI string
	}
	surviving := make([]authorizedEdge, 0, len(rawEdges))
	peerURISet := make(map[string]bool)
	for _, edge := range rawEdges {
		_, srcRef, srcErr := uri.NormalizeIdentityURI(edge.SourceURI)
		_, tgtRef, tgtErr := uri.NormalizeIdentityURI(edge.TargetURI)
		if srcErr != nil || tgtErr != nil {
			continue
		}
		if canRead != nil && (!canRead(srcRef.ChannelID) || !canRead(tgtRef.ChannelID)) {
			continue
		}
		if sameSubjectSet[edge.SourceURI] && sameSubjectSet[edge.TargetURI] {
			continue
		}
		var selfURI, peerURI string
		if querySet[edge.SourceURI] {
			selfURI, peerURI = edge.SourceURI, edge.TargetURI
		} else if querySet[edge.TargetURI] {
			selfURI, peerURI = edge.TargetURI, edge.SourceURI
		} else {
			continue
		}
		surviving = append(surviving, authorizedEdge{edge: edge, selfURI: selfURI, peerURI: peerURI})
		peerURISet[peerURI] = true
	}
	if len(surviving) == 0 {
		return model.EntityRelationsResult{Scope: scope, Items: []model.EntityRelationView{}, Total: 0}, nil
	}

	peerURIs := make([]string, 0, len(peerURISet))
	for u := range peerURISet {
		peerURIs = append(peerURIs, u)
	}
	slices.Sort(peerURIs)

	personByURI, accountsByPerson, err := s.store.PersonsByIdentityURIs(ctx, peerURIs)
	if err != nil {
		return model.EntityRelationsResult{}, err
	}

	visiblePeerAccountsByPerson := make(map[base.PersonID][]model.PersonAccount, len(accountsByPerson))
	profileURISet := make(map[string]bool, len(peerURIs))
	for _, u := range peerURIs {
		profileURISet[u] = true
	}
	for pid, accs := range accountsByPerson {
		vis := make([]model.PersonAccount, 0, len(accs))
		for _, acc := range accs {
			_, ref, parseErr := uri.NormalizeIdentityURI(acc.IdentityURI)
			if parseErr != nil {
				continue
			}
			if canRead != nil && !canRead(ref.ChannelID) {
				continue
			}
			vis = append(vis, acc)
			profileURISet[acc.IdentityURI] = true
		}
		slices.SortFunc(vis, comparePersonAccountRep)
		visiblePeerAccountsByPerson[pid] = vis
	}

	profileURIs := make([]string, 0, len(profileURISet))
	for u := range profileURISet {
		profileURIs = append(profileURIs, u)
	}
	slices.Sort(profileURIs)
	profiles, err := s.store.IdentityAccountProfilesForViewer(ctx, profileURIs, isFullPeopleAdmin(ctx, principal), canRead)
	if err != nil {
		return model.EntityRelationsResult{}, err
	}
	profileByURI := make(map[string]model.IdentityAccountProfile, len(profiles))
	for _, p := range profiles {
		profileByURI[p.IdentityURI] = p
	}

	buildPeer := func(peerURI string) (subjectKey string, peer model.EntityRelationPeer) {
		if p, ok := personByURI[peerURI]; ok {
			visAccs := visiblePeerAccountsByPerson[p.ID]
			if len(visAccs) >= 2 {
				repURI := visAccs[0].IdentityURI
				rep := profileByURI[repURI]
				name := rep.Name
				if isAdmin && strings.TrimSpace(p.DisplayName) != "" {
					name = strings.TrimSpace(p.DisplayName)
				}
				avatar := rep.AvatarURL
				if avatar == "" {
					for _, acc := range visAccs {
						if prof, exists := profileByURI[acc.IdentityURI]; exists && prof.AvatarURL != "" {
							avatar = prof.AvatarURL
							break
						}
					}
				}
				return "person:" + string(p.ID), model.EntityRelationPeer{
					IdentityURI:  rep.IdentityURI,
					PersonID:     p.ID,
					Kind:         rep.Kind,
					ChannelID:    rep.ChannelID,
					ChannelType:  rep.ChannelType,
					SourceID:     rep.SourceID,
					Name:         name,
					AvatarURL:    avatar,
					AccountCount: len(visAccs),
				}
			}
		}
		prof, ok := profileByURI[peerURI]
		if ok {
			return "uri:" + peerURI, model.EntityRelationPeer{
				IdentityURI:  prof.IdentityURI,
				Kind:         prof.Kind,
				ChannelID:    prof.ChannelID,
				ChannelType:  prof.ChannelType,
				SourceID:     prof.SourceID,
				Name:         prof.Name,
				AvatarURL:    prof.AvatarURL,
				AccountCount: 1,
			}
		}
		_, ref, _ := uri.NormalizeIdentityURI(peerURI)
		return "uri:" + peerURI, model.EntityRelationPeer{
			IdentityURI:  peerURI,
			Kind:         ref.Kind,
			ChannelID:    base.ChannelID(ref.ChannelID),
			SourceID:     ref.SourceID,
			Name:         ref.SourceID,
			AccountCount: 1,
		}
	}

	type dedupKey struct {
		peerKey   string
		category  string
		direction string
		label     string
	}
	deduped := make(map[dedupKey]*model.EntityRelationView, len(surviving))
	for _, ae := range surviving {
		edge := ae.edge
		var direction, label, reverseLabel string
		switch {
		case model.IsSymmetricRelationCategory(edge.Category):
			direction = model.RelationDirectionSymmetric
		case model.IsDirectedRelationCategory(edge.Category):
			if ae.selfURI == edge.SourceURI {
				direction = model.RelationDirectionOutgoing
			} else {
				direction = model.RelationDirectionIncoming
			}
		case edge.Category == model.RelationCategoryCustom:
			if ae.selfURI == edge.SourceURI {
				label = edge.ForwardLabel
				reverseLabel = edge.ReverseLabel
			} else {
				label = edge.ReverseLabel
				reverseLabel = edge.ForwardLabel
			}
			if label == reverseLabel {
				direction = model.RelationDirectionSymmetric
			} else {
				direction = model.RelationDirectionOutgoing
			}
		default:
			continue
		}

		peerKey, peer := buildPeer(ae.peerURI)
		note := ""
		if isAdmin {
			note = edge.Note
		}
		dk := dedupKey{
			peerKey:   peerKey,
			category:  edge.Category,
			direction: direction,
			label:     label,
		}
		existing, ok := deduped[dk]
		if !ok {
			deduped[dk] = &model.EntityRelationView{
				RelationIDs:   []base.RelationID{edge.ID},
				Category:      edge.Category,
				Direction:     direction,
				Label:         label,
				ReverseLabel:  reverseLabel,
				Note:          note,
				CreatedBy:     edge.CreatedBy,
				CreatedAt:     edge.CreatedAt.UTC(),
				UpdatedAt:     edge.UpdatedAt.UTC(),
				Peer:          peer,
				ViaAccountURI: ae.selfURI,
			}
			continue
		}
		existing.RelationIDs = append(existing.RelationIDs, edge.ID)
		if edge.UpdatedAt.After(existing.UpdatedAt) {
			existing.UpdatedAt = edge.UpdatedAt.UTC()
			if isAdmin && note != "" {
				existing.Note = note
			}
		}
		if edge.CreatedAt.Before(existing.CreatedAt) {
			existing.CreatedAt = edge.CreatedAt.UTC()
		}
		if ae.selfURI < existing.ViaAccountURI {
			existing.ViaAccountURI = ae.selfURI
		}
	}

	items := make([]model.EntityRelationView, 0, len(deduped))
	for _, v := range deduped {
		slices.Sort(v.RelationIDs)
		items = append(items, *v)
	}
	slices.SortFunc(items, func(a, b model.EntityRelationView) int {
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			if a.UpdatedAt.After(b.UpdatedAt) {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.Peer.Name, b.Peer.Name); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Category, b.Category); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Direction, b.Direction); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Label, b.Label); c != 0 {
			return c
		}
		return cmp.Compare(a.Peer.IdentityURI, b.Peer.IdentityURI)
	})
	return model.EntityRelationsResult{
		Scope: scope,
		Items: items,
		Total: len(items),
	}, nil
}

func comparePersonAccountRep(a, b model.PersonAccount) int {
	aZero := a.AddedAt.IsZero()
	bZero := b.AddedAt.IsZero()
	if aZero != bZero {
		if aZero {
			return 1
		}
		return -1
	}
	if !aZero && !a.AddedAt.Equal(b.AddedAt) {
		if a.AddedAt.Before(b.AddedAt) {
			return -1
		}
		return 1
	}
	_, refA, _ := uri.NormalizeIdentityURI(a.IdentityURI)
	_, refB, _ := uri.NormalizeIdentityURI(b.IdentityURI)
	if c := cmp.Compare(refA.ChannelID, refB.ChannelID); c != 0 {
		return c
	}
	if c := cmp.Compare(refA.Kind, refB.Kind); c != 0 {
		return c
	}
	return cmp.Compare(refA.SourceID, refB.SourceID)
}
