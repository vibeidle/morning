package analyze

import (
	"context"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
)

type summarizeChannelsStub struct{}

func (summarizeChannelsStub) GetChannel(_ context.Context, id string) (model.Channel, error) {
	return model.Channel{ID: base.ChannelID(id), Name: "Discord"}, nil
}
func (summarizeChannelsStub) GetSession(_ context.Context, _ base.ChannelID, key string) (model.Session, error) {
	return model.Session{ID: key, Name: "Team Chat"}, nil
}
func (summarizeChannelsStub) ListMessages(_ context.Context, _ base.ChannelID, _ model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{}, nil
}

type captureAdmissions struct {
	row model.RunAssignment
}

func (c *captureAdmissions) AdmitOneOff(_ context.Context, row model.RunAssignment, _ db.BindDestinations) (model.RunAssignment, error) {
	c.row = row
	return row, nil
}

func TestSummarizePropagatesCallerPermissionCeiling(t *testing.T) {
	t.Parallel()
	admissions := &captureAdmissions{}
	svc := New(summarizeChannelsStub{}, nil, nil, nil, admissions, nil)

	chID := base.NewChannelID()
	ctx := morningtool.WithPermissionMode(t.Context(), model.ChatPermissionStandard)
	origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: "local_admin", SessionID: "chat_1"}
	if _, err := svc.Summarize(ctx, "local_admin", origin, SummarizeInput{ChannelID: chID, SessionID: "group_1"}); err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	cfg, err := admissions.row.Config.Decode[model.RunConfig]()
	if err != nil {
		t.Fatalf("decode RunConfig: %v", err)
	}
	if cfg.PermissionMode != model.ChatPermissionStandard {
		t.Fatalf("RunConfig.PermissionMode = %q, want %q", cfg.PermissionMode, model.ChatPermissionStandard)
	}
	if cfg.MaxSteps != 64 || cfg.Action == nil || cfg.Action.MaxSteps != 64 {
		t.Fatalf("analyze.summarize default MaxSteps = (cfg=%d, action=%+v), want 64", cfg.MaxSteps, cfg.Action)
	}

	admissions2 := &captureAdmissions{}
	svc2 := New(summarizeChannelsStub{}, nil, nil, nil, admissions2, nil)
	if _, err := svc2.Summarize(t.Context(), "local_admin", model.RunOrigin{Kind: model.RunOriginAPI, Subject: "local_admin"}, SummarizeInput{ChannelID: chID, SessionID: "group_1"}); err != nil {
		t.Fatalf("Summarize API: %v", err)
	}
	cfg2, err := admissions2.row.Config.Decode[model.RunConfig]()
	if err != nil {
		t.Fatalf("decode API RunConfig: %v", err)
	}
	if cfg2.PermissionMode != "" {
		t.Fatalf("API RunConfig.PermissionMode = %q, want empty", cfg2.PermissionMode)
	}
}
