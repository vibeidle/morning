package model

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

func TestM7ChatApprovalInputRoundTripsInUse(t *testing.T) {
	t.Parallel()
	raw := `{"toolID":"plugin.control","toolTitle":"Control plugin","op":"disable","args":{"name":"weekly-followup","op":"disable"},"argsDigest":"abc","descriptorDigest":"def","disableSessionAllow":true,"inUse":{"acceptedMounts":1,"activeAutomations":2,"ownTables":3,"pinnedPages":1}}`
	var decoded ChatApprovalInput
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("unmarshal ChatApprovalInput: %v", err)
	}
	if len(decoded.InUse) == 0 || !strings.Contains(string(decoded.InUse), `"activeAutomations":2`) || !strings.Contains(string(decoded.InUse), `"ownTables":3`) {
		t.Fatalf("ChatApprovalInput dropped inUse: %q", string(decoded.InUse))
	}
	reencoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("marshal ChatApprovalInput: %v", err)
	}
	if !strings.Contains(string(reencoded), `"inUse"`) || !strings.Contains(string(reencoded), `"activeAutomations":2`) {
		t.Fatalf("re-encoded ChatApprovalInput missing inUse: %s", string(reencoded))
	}
}
