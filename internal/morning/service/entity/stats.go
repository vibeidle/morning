package entity

import (
	"context"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

const detailOnlineStatsBudget = 400 * time.Millisecond

func (s *Service) computeMessageCount30d(
	ctx context.Context,
	accounts []model.IdentityAccountProfile,
	budget time.Duration,
) (count *int64, approx bool, pending bool, cov model.IdentityDetailCoverage, err error) {
	if s.channels == nil {
		return nil, false, false, cov, nil
	}
	now := time.Now().UTC()
	since := now.AddDate(0, 0, -30)
	var deadline time.Time
	if budget > 0 {
		deadline = time.Now().Add(budget)
	}

	var msgTotal int64
	anyCounted := false
	anyTimedOut := false
	pendingSet := make(map[base.ChannelID]bool)
	unbackedSet := make(map[base.ChannelID]bool)
	liveSet := make(map[base.ChannelID]bool)
	unavailableSet := make(map[base.ChannelID]bool)

	for _, acc := range accounts {
		var accBudget time.Duration
		if budget > 0 {
			accBudget = max(time.Until(deadline), time.Nanosecond)
		}
		res, readErr := s.channels.IdentityMessageCount30d(ctx, model.IdentityMessageCount30dRequest{
			ChannelID:   acc.ChannelID,
			IdentityURI: acc.IdentityURI,
			Kind:        acc.Kind,
			SourceID:    acc.SourceID,
			Since:       since,
			Now:         now,
			Budget:      accBudget,
		})
		if readErr != nil {
			return nil, false, false, cov, readErr
		}
		recordDetailCoverage(acc.ChannelID, res.Coverage, pendingSet, unbackedSet, liveSet, unavailableSet, nil)
		if res.Pending {
			anyTimedOut = true
			continue
		}
		if res.Counted {
			msgTotal += res.Count
			anyCounted = true
			if res.Approx {
				approx = true
			}
		}
	}

	cov = buildDetailCoverage(pendingSet, unbackedSet, liveSet, unavailableSet, nil)
	if len(pendingSet) == 0 && anyTimedOut {
		pending = true
	}
	if anyCounted && len(pendingSet) == 0 && !pending && len(unavailableSet) == 0 {
		v := msgTotal
		count = &v
	}
	return count, approx, pending, cov, nil
}

// GetIdentityStats computes 30-day message stats for an identity across authorized local backups and online channels purely read-only.
func (s *Service) GetIdentityStats(ctx context.Context, principal *auth.Principal, rawURI, rawScope string) (model.IdentityStatsResult, error) {
	ctx, subj, err := s.loadAuthorizedSubject(ctx, principal, rawURI, rawScope, subjectLoadOpts{
		needAccounts: true,
	})
	if err != nil {
		return model.IdentityStatsResult{}, err
	}
	count, approx, _, cov, err := s.computeMessageCount30d(ctx, subj.accounts, 0)
	if err != nil {
		return model.IdentityStatsResult{}, err
	}
	return model.IdentityStatsResult{
		MessageCount30d:       count,
		MessageCount30dApprox: approx,
		Coverage:              cov,
	}, nil
}
