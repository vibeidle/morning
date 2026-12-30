package tool

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/transcript"
	"github.com/vibeidle/morning/pkg/errors"
)

type slowMaterialSource struct {
	submessageSource
	t0 time.Time
}

func (s *slowMaterialSource) ListMessages(ctx context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	if q.Before == "END" {
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return model.MessagePage{}, ctx.Err()
		}
		return model.MessagePage{
			Items: []model.Message{{
				ChannelID: s.channel.ID,
				SessionID: "room",
				ID:        "m_latest",
				Type:      base.MessageTypeText,
				Content:   "kept before 60s timeout",
				Time:      s.t0.Add(30 * time.Minute),
			}},
			Pagination: base.Pagination{
				HasMoreBefore: true,
				BeforeCursor:  "slow_page",
			},
		}, nil
	}
	timer := time.NewTimer(120 * time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return model.MessagePage{}, ctx.Err()
	}
	return model.MessagePage{}, nil
}

func TestMessageRead60sToolTimeoutReturnsPartialMessagesAndCoverage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chID := base.NewChannelID()
		t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		src := &slowMaterialSource{
			channel: model.Channel{ID: chID, Name: "SlowTG"},
			t0:      t0,
		}
		accounts := &testAccounts{user: auth.Principal{
			Subject:            "key",
			Kind:               auth.APIKey,
			APIKeyID:           "key",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chID), ReadOnly: true}},
		}}
		op := entryByID(t, MessageEntries(accounts, src), "message.read")

		ctx60, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		ctx := WithAccess(ctx60, Access{
			Subject:  "key",
			Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "room"}},
		})

		in := []byte(`{"channelID":"` + string(chID) + `","sessionID":"room","start":"2026-12-01T10:00:00Z","end":"2026-12-01T11:00:00Z"}`)
		output, err := op.Execute(ctx, agenttool.ResolvedTool{}, in)
		if err != nil {
			t.Fatalf("message.read should return partial material before 60s timeout, got err=%v", err)
		}
		if ctx60.Err() != nil {
			t.Fatalf("parent 60s tool ctx expired before partial return: %v", ctx60.Err())
		}
		var resp struct {
			Status      string               `json:"status"`
			Transcript  string               `json:"transcript"`
			Count       int                  `json:"count"`
			Limitations []string             `json:"limitations"`
			Coverage    *model.RangeCoverage `json:"coverage"`
		}
		if err := json.Unmarshal([]byte(output), &resp); err != nil {
			t.Fatalf("unmarshal message.read output: %v (%s)", err, output)
		}
		if resp.Status != "read" || resp.Count != 1 || !strings.Contains(resp.Transcript, "m_latest") {
			t.Fatalf("expected retained message m_latest, got %+v", resp)
		}
		if resp.Coverage == nil || resp.Coverage.Complete || resp.Coverage.Reason != "budget_exhausted" || resp.Coverage.ActualStart != t0.Add(30*time.Minute).Format(time.RFC3339Nano) {
			t.Fatalf("expected incomplete coverage with actualStart and reason=budget_exhausted, got %+v", resp.Coverage)
		}
		if len(resp.Limitations) == 0 {
			t.Fatalf("expected non-empty limitations on partial message.read, got %+v", resp)
		}
	})
}

type estimatedPartitionSource struct {
	submessageSource
	start    time.Time
	mid      time.Time
	end      time.Time
	newerMsg model.Message
}

func (*estimatedPartitionSource) DeclaresEstimate(context.Context, base.ChannelID) bool {
	return true
}

func (s *estimatedPartitionSource) EstimateMessages(_ context.Context, _ base.ChannelID, _ model.MessageEstimateQuery) (model.MessageEstimate, bool, error) {
	return model.MessageEstimate{
		Start: s.start,
		End:   s.end,
		Items: []model.MessageEstimateItem{
			{Start: s.start, End: s.mid, Tokens: new(int64(120000))},
			{Start: s.mid, End: s.end, Tokens: new(int64(120000))},
		},
	}, true, nil
}

func (s *estimatedPartitionSource) ListMessages(ctx context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	qStart, _ := time.Parse(time.RFC3339Nano, q.Start)
	if !qStart.Before(s.mid) {
		return model.MessagePage{
			Items:      []model.Message{s.newerMsg},
			Pagination: base.Pagination{HasMoreBefore: false},
		}, nil
	}
	timer := time.NewTimer(120 * time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return model.MessagePage{}, ctx.Err()
	}
	return model.MessagePage{}, nil
}

func TestMessageRead48hEstimatedPartitionsRetainNewerPartitionOnOlderTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chID := base.NewChannelID()
		t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		mid := t0.Add(24 * time.Hour)
		end := t0.Add(48 * time.Hour)
		newerAt := mid.Add(2 * time.Hour)
		src := &estimatedPartitionSource{
			channel: model.Channel{ID: chID, Name: "EstTG"},
			start:   t0,
			mid:     mid,
			end:     end,
			newerMsg: model.Message{
				ChannelID: chID,
				SessionID: "room",
				ID:        "m_newer",
				Type:      base.MessageTypeText,
				Content:   "newer partition message",
				Time:      newerAt,
			},
		}
		accounts := &testAccounts{user: auth.Principal{
			Subject:            "key",
			Kind:               auth.APIKey,
			APIKeyID:           "key",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chID), ReadOnly: true}},
		}}
		op := entryByID(t, MessageEntries(accounts, src), "message.read")
		ctx60, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		ctx := WithAccess(ctx60, Access{
			Subject:  "key",
			Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "room"}},
		})

		in := []byte(`{"channelID":"` + string(chID) + `","sessionID":"room","start":"2026-12-01T00:00:00Z","end":"2026-12-03T00:00:00Z"}`)
		output, err := op.Execute(ctx, agenttool.ResolvedTool{}, in)
		if err != nil {
			t.Fatalf("message.read 48h failed: %v", err)
		}
		var resp struct {
			Status      string               `json:"status"`
			Transcript  string               `json:"transcript"`
			Count       int                  `json:"count"`
			Limitations []string             `json:"limitations"`
			Coverage    *model.RangeCoverage `json:"coverage"`
		}
		if err := json.Unmarshal([]byte(output), &resp); err != nil {
			t.Fatalf("unmarshal: %v (%s)", err, output)
		}
		if resp.Status != "read" || resp.Count != 1 || !strings.Contains(resp.Transcript, "m_newer") {
			t.Fatalf("expected newer partition message m_newer retained, got %+v", resp)
		}
		if resp.Coverage == nil || resp.Coverage.Complete || resp.Coverage.Reason != "budget_exhausted" || resp.Coverage.ActualStart != newerAt.Format(time.RFC3339Nano) {
			t.Fatalf("expected incomplete coverage with newer actualStart, got %+v", resp.Coverage)
		}
	})
}

type overLimitMaterialSource struct {
	submessageSource
	t0    time.Time
	total int
}

func (s *overLimitMaterialSource) ListMessages(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	endIdx := s.total
	if q.Before != "" && q.Before != "END" {
		_, _ = fmt.Sscanf(q.Before, "idx:%d", &endIdx)
	}
	startIdx := max(0, endIdx-limit)
	items := make([]model.Message, 0, endIdx-startIdx)
	for i := startIdx; i < endIdx; i++ {
		items = append(items, model.Message{
			ChannelID: s.channel.ID,
			SessionID: q.SessionID,
			ID:        fmt.Sprintf("m_%05d", i),
			Type:      base.MessageTypeText,
			Content:   "x",
			Time:      s.t0.Add(time.Duration(i) * time.Second),
		})
	}
	pag := base.Pagination{}
	if startIdx > 0 {
		pag.HasMoreBefore = true
		pag.BeforeCursor = fmt.Sprintf("idx:%d", startIdx)
	}
	return model.MessagePage{Items: items, Pagination: pag}, nil
}

func TestMessageReadMaterialLimit10001MarksCoverageIncomplete(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	src := &overLimitMaterialSource{
		channel: model.Channel{ID: chID, Name: "BigTG"},
		t0:      t0,
		total:   10001,
	}
	accounts := &testAccounts{user: auth.Principal{
		Subject:            "key",
		Kind:               auth.APIKey,
		APIKeyID:           "key",
		ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chID), ReadOnly: true}},
	}}
	op := entryByID(t, MessageEntries(accounts, src), "message.read")
	ctx := WithAccess(t.Context(), Access{
		Subject:  "key",
		Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "room"}},
	})
	in := []byte(`{"channelID":"` + string(chID) + `","sessionID":"room","start":"2026-12-01T00:00:00Z","end":"2026-12-02T00:00:00Z"}`)
	output, err := op.Execute(ctx, agenttool.ResolvedTool{}, in)
	if err != nil {
		t.Fatalf("message.read over-limit returned err: %v", err)
	}
	var resp struct {
		Status      string               `json:"status"`
		Transcript  string               `json:"transcript"`
		Count       int                  `json:"count"`
		Limitations []string             `json:"limitations"`
		Coverage    *model.RangeCoverage `json:"coverage"`
	}
	if err := json.Unmarshal([]byte(output), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Count != 10000 || !strings.Contains(resp.Transcript, "<transcript v=2>") {
		t.Fatalf("expected 10000 truncated messages, got count=%d", resp.Count)
	}
	if resp.Coverage == nil || resp.Coverage.Complete || resp.Coverage.Reason != "material_limit_reached" || resp.Coverage.ActualStart != t0.Format(time.RFC3339Nano) {
		t.Fatalf("expected complete=false reason=material_limit_reached actualStart=%s, got %+v", t0.Format(time.RFC3339Nano), resp.Coverage)
	}
}

type backupOver4MiBEstimatedSource struct {
	submessageSource
	start   time.Time
	mid     time.Time
	end     time.Time
	payload string
}

func (*backupOver4MiBEstimatedSource) DeclaresEstimate(context.Context, base.ChannelID) bool {
	return true
}

func (s *backupOver4MiBEstimatedSource) EstimateMessages(_ context.Context, _ base.ChannelID, _ model.MessageEstimateQuery) (model.MessageEstimate, bool, error) {
	return model.MessageEstimate{
		Start: s.start,
		End:   s.end,
		Items: []model.MessageEstimateItem{
			{Start: s.start, End: s.mid, Tokens: new(int64(120000))},
			{Start: s.mid, End: s.end, Tokens: new(int64(120000))},
		},
	}, true, nil
}

func (s *backupOver4MiBEstimatedSource) ListMessages(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	qStart, _ := time.Parse(time.RFC3339Nano, q.Start)
	if !qStart.Before(s.mid) {
		return model.MessagePage{
			FromBackup: true,
			Items: []model.Message{{
				ChannelID: s.channel.ID,
				SessionID: q.SessionID,
				ID:        "m_new",
				Type:      base.MessageTypeText,
				Content:   "small newer backup msg",
				Time:      s.mid.Add(time.Hour),
			}},
		}, nil
	}
	pageIdx := 4
	if q.Before != "" && q.Before != "END" {
		_, _ = fmt.Sscanf(q.Before, "p:%d", &pageIdx)
	}
	item := model.Message{
		ChannelID: s.channel.ID,
		SessionID: q.SessionID,
		ID:        fmt.Sprintf("m_big_%d", pageIdx),
		Type:      base.MessageTypeText,
		Content:   s.payload,
		Time:      s.start.Add(time.Duration(pageIdx+1) * time.Hour),
	}
	pag := base.Pagination{}
	if pageIdx > 0 {
		pag.HasMoreBefore = true
		pag.BeforeCursor = fmt.Sprintf("p:%d", pageIdx-1)
	}
	return model.MessagePage{
		FromBackup: true,
		Items:      []model.Message{item},
		Pagination: pag,
	}, nil
}

func TestMessageRead48hBackup4MiBTruncationPreservesFromBackupAndLimitations(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	mid := t0.Add(24 * time.Hour)
	end := t0.Add(48 * time.Hour)
	src := &backupOver4MiBEstimatedSource{
		channel: model.Channel{ID: chID, Name: "BackupEstTG"},
		start:   t0,
		mid:     mid,
		end:     end,
		payload: strings.Repeat("a", 900*1024),
	}
	accounts := &testAccounts{user: auth.Principal{
		Subject:            "key",
		Kind:               auth.APIKey,
		APIKeyID:           "key",
		ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chID), ReadOnly: true}},
	}}
	op := entryByID(t, MessageEntries(accounts, src), "message.read")
	ctx := WithAccess(t.Context(), Access{
		Subject:  "key",
		Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "room"}},
	})

	in := []byte(`{"channelID":"` + string(chID) + `","sessionID":"room","start":"2026-12-01T00:00:00Z","end":"2026-12-03T00:00:00Z"}`)
	output, err := op.Execute(ctx, agenttool.ResolvedTool{}, in)
	if err != nil {
		t.Fatalf("message.read 48h backup over-4MiB failed: %v", err)
	}
	var resp struct {
		Status      string               `json:"status"`
		Transcript  string               `json:"transcript"`
		Count       int                  `json:"count"`
		Limitations []string             `json:"limitations"`
		FromBackup  bool                 `json:"fromBackup"`
		Coverage    *model.RangeCoverage `json:"coverage"`
	}
	if err := json.Unmarshal([]byte(output), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !resp.FromBackup {
		t.Fatalf("expected fromBackup=true preserved on 4MiB truncation, got %+v", resp.FromBackup)
	}
	if !slices.Contains(resp.Limitations, "Offline backup history completeness is unknown") {
		t.Fatalf("expected offline backup limitation preserved, got %+v", resp.Limitations)
	}
	if resp.Coverage == nil || resp.Coverage.Complete || resp.Coverage.Reason != "material_limit_reached" || resp.Coverage.ActualStart != t0.Add(time.Hour).Format(time.RFC3339Nano) {
		t.Fatalf("expected complete=false reason=material_limit_reached actualStart=%s, got %+v", t0.Add(time.Hour).Format(time.RFC3339Nano), resp.Coverage)
	}
}

type concurrentEstimatedToolSource struct {
	submessageSource
	start         time.Time
	partitions    int
	pagesPerPart  int
	perPageDelay  time.Duration
	mu            sync.Mutex
	inFlight      int
	maxConcurrent int
}

func (*concurrentEstimatedToolSource) DeclaresEstimate(context.Context, base.ChannelID) bool {
	return true
}

func (s *concurrentEstimatedToolSource) EstimateMessages(_ context.Context, _ base.ChannelID, _ model.MessageEstimateQuery) (model.MessageEstimate, bool, error) {
	items := make([]model.MessageEstimateItem, 0, s.partitions)
	for i := range s.partitions {
		pStart := s.start.Add(time.Duration(i) * 24 * time.Hour)
		items = append(items, model.MessageEstimateItem{
			Start:  pStart,
			End:    pStart.Add(24 * time.Hour),
			Tokens: new(int64(100000)),
		})
	}
	return model.MessageEstimate{
		Start: s.start,
		End:   s.start.Add(time.Duration(s.partitions) * 24 * time.Hour),
		Items: items,
	}, true, nil
}

func (s *concurrentEstimatedToolSource) ListMessages(ctx context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	s.mu.Lock()
	s.inFlight++
	if s.inFlight > s.maxConcurrent {
		s.maxConcurrent = s.inFlight
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inFlight--
		s.mu.Unlock()
	}()

	timer := time.NewTimer(s.perPageDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return model.MessagePage{}, ctx.Err()
	}

	qStart, err := time.Parse(time.RFC3339Nano, q.Start)
	if err != nil {
		return model.MessagePage{}, err
	}
	partIdx := int(qStart.Sub(s.start) / (24 * time.Hour))
	pageIdx := s.pagesPerPart - 1
	if q.Before != "" && q.Before != "END" {
		_, _ = fmt.Sscanf(q.Before, "p%d", &pageIdx)
	}
	msgTime := qStart.Add(time.Duration(pageIdx+1) * time.Minute)
	pag := base.Pagination{}
	if pageIdx > 0 {
		pag.HasMoreBefore = true
		pag.BeforeCursor = fmt.Sprintf("p%d", pageIdx-1)
	}
	return model.MessagePage{
		Items: []model.Message{{
			ChannelID: s.channel.ID,
			SessionID: q.SessionID,
			ID:        fmt.Sprintf("p%02d_m%02d", partIdx, pageIdx),
			Type:      base.MessageTypeText,
			Content:   fmt.Sprintf("part %d msg %d", partIdx, pageIdx),
			Time:      msgTime,
		}},
		Pagination: pag,
	}, nil
}

func TestMessageReadConcurrentPartitionsUnder60sBudgetCompleteWithoutFalseExhaustion(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		partitions   int
		pagesPerPart int
		perPageDelay time.Duration
		wantCount    int
	}{
		{
			name:         "5_partitions_4s_each_50_messages",
			partitions:   5,
			pagesPerPart: 10,
			perPageDelay: 4 * time.Second,
			wantCount:    50,
		},
		{
			name:         "10_partitions_2s_each_100_messages",
			partitions:   10,
			pagesPerPart: 10,
			perPageDelay: 2 * time.Second,
			wantCount:    100,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				chID := base.NewChannelID()
				start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
				end := start.Add(time.Duration(tc.partitions) * 24 * time.Hour)
				src := &concurrentEstimatedToolSource{
					channel:      model.Channel{ID: chID, Name: "MultiPartTG"},
					start:        start,
					partitions:   tc.partitions,
					pagesPerPart: tc.pagesPerPart,
					perPageDelay: tc.perPageDelay,
				}
				accounts := &testAccounts{user: auth.Principal{
					Subject:            "key",
					Kind:               auth.APIKey,
					APIKeyID:           "key",
					ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chID), ReadOnly: true}},
				}}
				op := entryByID(t, MessageEntries(accounts, src), "message.read")

				ctx60, cancel := context.WithTimeout(t.Context(), 60*time.Second)
				defer cancel()
				ctx := transcript.WithRangeFetchPolicy(ctx60, transcript.RangeFetchPolicy{MaxBudget: 60 * time.Second})
				ctx = WithAccess(ctx, Access{
					Subject:  "key",
					Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "room"}},
				})

				in := fmt.Sprintf(`{"channelID":%q,"sessionID":"room","start":%q,"end":%q}`, string(chID), start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano))
				output, err := op.Execute(ctx, agenttool.ResolvedTool{}, []byte(in))
				if err != nil {
					t.Fatalf("message.read failed: %v", err)
				}
				var resp struct {
					Status   string               `json:"status"`
					Count    int                  `json:"count"`
					Coverage *model.RangeCoverage `json:"coverage"`
				}
				if err := json.Unmarshal([]byte(output), &resp); err != nil {
					t.Fatalf("unmarshal: %v (%s)", err, output)
				}
				if resp.Status != "read" || resp.Count != tc.wantCount {
					t.Fatalf("expected status=read count=%d, got %+v", tc.wantCount, resp)
				}
				if resp.Coverage == nil || !resp.Coverage.Complete {
					t.Fatalf("expected coverage.Complete=true, got %+v", resp.Coverage)
				}
				if src.maxConcurrent < tc.partitions {
					t.Fatalf("expected %d concurrent partitions, observed maxConcurrent=%d", tc.partitions, src.maxConcurrent)
				}
			})
		})
	}
}

type upstreamPartitionSource struct {
	submessageSource
	start     time.Time
	mid       time.Time
	end       time.Time
	newerMsgs []model.Message
}

func (*upstreamPartitionSource) DeclaresEstimate(context.Context, base.ChannelID) bool {
	return true
}

func (s *upstreamPartitionSource) EstimateMessages(_ context.Context, _ base.ChannelID, _ model.MessageEstimateQuery) (model.MessageEstimate, bool, error) {
	return model.MessageEstimate{
		Start: s.start,
		End:   s.end,
		Items: []model.MessageEstimateItem{
			{Start: s.start, End: s.mid, Tokens: new(int64(120000))},
			{Start: s.mid, End: s.end, Tokens: new(int64(120000))},
		},
	}, true, nil
}

func (s *upstreamPartitionSource) ListMessages(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	qStart, _ := time.Parse(time.RFC3339Nano, q.Start)
	if qStart.Before(s.mid) {
		return model.MessagePage{}, errors.ErrUpstream.New("upstream timeout")
	}
	return model.MessagePage{
		Items:      s.newerMsgs,
		Pagination: base.Pagination{HasMoreBefore: false},
	}, nil
}

func TestMessageRead48hEstimatedPartitionFirstPageUpstreamZeroVsNonEmpty(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	mid := t0.Add(24 * time.Hour)
	end := t0.Add(48 * time.Hour)
	newerAt := mid.Add(2 * time.Hour)

	t.Run("first_page_upstream_and_other_partition_empty_reports_unreadable", func(t *testing.T) {
		t.Parallel()
		chID := base.NewChannelID()
		src := &upstreamPartitionSource{
			channel: model.Channel{ID: chID, Name: "EstUpstreamEmpty"},
			start:   t0,
			mid:     mid,
			end:     end,
		}
		accounts := &testAccounts{user: auth.Principal{
			Subject:            "key",
			Kind:               auth.APIKey,
			APIKeyID:           "key",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chID), ReadOnly: true}},
		}}
		op := entryByID(t, MessageEntries(accounts, src), "message.read")
		ctx := WithAccess(t.Context(), Access{
			Subject:  "key",
			Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "room"}},
		})
		in := fmt.Sprintf(`{"channelID":%q,"sessionID":"room","start":%q,"end":%q}`, string(chID), t0.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano))
		output, err := op.Execute(ctx, agenttool.ResolvedTool{}, []byte(in))
		if err != nil {
			t.Fatalf("message.read returned unexpected error: %v", err)
		}
		var resp struct {
			Status      string               `json:"status"`
			Count       int                  `json:"count"`
			Limitations []string             `json:"limitations"`
			Coverage    *model.RangeCoverage `json:"coverage"`
		}
		if err := json.Unmarshal([]byte(output), &resp); err != nil {
			t.Fatalf("unmarshal: %v (%s)", err, output)
		}
		if resp.Status != "unreadable" || resp.Count != 0 {
			t.Fatalf("expected status=unreadable count=0, got %+v", resp)
		}
		if resp.Coverage == nil || resp.Coverage.Complete || resp.Coverage.Reason != "upstream_error" {
			t.Fatalf("expected incomplete coverage with reason=upstream_error, got %+v", resp.Coverage)
		}
	})

	t.Run("first_page_upstream_and_other_partition_has_messages_retains_partial_read", func(t *testing.T) {
		t.Parallel()
		chID := base.NewChannelID()
		src := &upstreamPartitionSource{
			channel: model.Channel{ID: chID, Name: "EstUpstreamPartial"},
			start:   t0,
			mid:     mid,
			end:     end,
			newerMsgs: []model.Message{{
				ChannelID: chID,
				SessionID: "room",
				ID:        "m_newer_ok",
				Type:      base.MessageTypeText,
				Content:   "retained newer message",
				Time:      newerAt,
			}},
		}
		accounts := &testAccounts{user: auth.Principal{
			Subject:            "key",
			Kind:               auth.APIKey,
			APIKeyID:           "key",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chID), ReadOnly: true}},
		}}
		op := entryByID(t, MessageEntries(accounts, src), "message.read")
		ctx := WithAccess(t.Context(), Access{
			Subject:  "key",
			Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "room"}},
		})
		in := fmt.Sprintf(`{"channelID":%q,"sessionID":"room","start":%q,"end":%q}`, string(chID), t0.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano))
		output, err := op.Execute(ctx, agenttool.ResolvedTool{}, []byte(in))
		if err != nil {
			t.Fatalf("message.read returned unexpected error: %v", err)
		}
		var resp struct {
			Status     string               `json:"status"`
			Transcript string               `json:"transcript"`
			Count      int                  `json:"count"`
			Coverage   *model.RangeCoverage `json:"coverage"`
		}
		if err := json.Unmarshal([]byte(output), &resp); err != nil {
			t.Fatalf("unmarshal: %v (%s)", err, output)
		}
		if resp.Status != "read" || resp.Count != 1 || !strings.Contains(resp.Transcript, "m_newer_ok") {
			t.Fatalf("expected status=read count=1 with m_newer_ok retained, got %+v", resp)
		}
		if resp.Coverage == nil || resp.Coverage.Complete || resp.Coverage.Reason != "upstream_error" || resp.Coverage.ActualStart != newerAt.Format(time.RFC3339Nano) {
			t.Fatalf("expected incomplete coverage with reason=upstream_error actualStart=%s, got %+v", newerAt.Format(time.RFC3339Nano), resp.Coverage)
		}
	})
}
