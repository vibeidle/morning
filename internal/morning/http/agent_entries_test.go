package http

import (
	"context"
	"encoding/json/v2"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/trace"
)

type entriesExecutions struct {
	AgentSessionService
	session base.AgentSessionID
	rows    []agentmodel.Entry
	bodies  map[base.TraceContentID]trace.Content
}

func (c *entriesExecutions) AgentEntries(context.Context, base.AgentSessionID, base.AgentEntryID, int64, int64, int) ([]agentmodel.Entry, error) {
	return c.rows, nil
}
func (c *entriesExecutions) AgentContent(_ context.Context, _ base.AgentSessionID, id base.TraceContentID) (trace.Content, error) {
	return c.bodies[id], nil
}
func (c *entriesExecutions) AgentContents(_ context.Context, _ base.AgentSessionID, ids []base.TraceContentID) (map[base.TraceContentID]trace.Content, error) {
	out := map[base.TraceContentID]trace.Content{}
	for _, id := range ids {
		out[id] = c.bodies[id]
	}
	return out, nil
}

func TestAgentEntriesIncludesContent(t *testing.T) {
	t.Parallel()
	for _, n := range []int{1, 30} {
		fake := &entriesExecutions{session: base.NewAgentSessionID(), bodies: map[base.TraceContentID]trace.Content{}}
		for i := range n {
			id := base.NewTraceContentID()
			data, _ := json.Marshal([]llm.Message{llm.TextMessage(llm.RoleUser, "m"+strconv.Itoa(i))})
			fake.bodies[id] = trace.Content{ID: id, AgentSessionID: fake.session, Format: "json", Data: string(data)}
			fake.rows = append(fake.rows, agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: fake.session, Seq: int64(i + 1), Kind: "message", Role: "user", ContentID: id})
		}
		s := &Service{agentSessions: fake}
		router := gin.New()
		router.GET("/agentsessions/:agentSessionID/entries", s.handleAgentEntries)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", "/agentsessions/"+string(fake.session)+"/entries", nil))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var resp struct {
			Data AgentEntriesResp `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Data.Items) != n || resp.Data.Items[n-1].Content[0].Parts[0].Text != "m"+strconv.Itoa(n-1) {
			t.Fatalf("entries content lost: %s", w.Body.String())
		}
	}
}
