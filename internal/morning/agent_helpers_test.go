package morning

import (
	"encoding/json/v2"
	"strings"
	"testing"

	morninghttp "github.com/vibeidle/morning/internal/morning/http"
)

func readAgentEntries(t *testing.T, get func(string) []byte, refs []morninghttp.AgentInputResp, role string) []morninghttp.AgentEntryResp {
	t.Helper()
	var rows []morninghttp.AgentEntryResp
	for _, ref := range refs {
		var page morninghttp.AgentEntriesResp

		if err := json.Unmarshal(get("/api/v1/agentsessions/"+ref.SessionID+"/entries?inputEntryID="+ref.InputEntryID+"&limit=200"), &page); err != nil {
			t.Fatal(err)
		}
		if page.Pagination.HasMoreBefore {
			t.Fatal("fixture unexpectedly requires another page")
		}
		for _, row := range page.Items {
			if row.Role == role {
				rows = append(rows, row)
			}
		}
	}
	return rows
}

// agentText joins the text parts of returned messages for content assertions.
func agentText(messages []morninghttp.AgentMessageResp) string {
	var b strings.Builder
	for _, m := range messages {
		for _, p := range m.Parts {
			if p.Type == "text" {
				b.WriteString(p.Text)
			}
		}
	}
	return b.String()
}
