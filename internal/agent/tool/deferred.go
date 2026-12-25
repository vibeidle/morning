package tool

import (
	"encoding/json/jsontext"

	base "github.com/vibeidle/morning/internal/base/model"
)

// Deferred is a host-confirmed request for input or tool approval, not an execution failure.
// Only a recorded Agent execution may accept it.
type Deferred struct {
	Kind                string
	Principal           string
	SessionID           string
	MessageID           string
	Input               jsontext.Value
	ToolID              string
	ToolTitle           string
	Op                  string
	DescriptorDigest    string
	AccountFingerprint  string
	ArgsDigest          string
	BotID               base.BotID
	BotStopEpoch        int64
	DisableSessionAllow bool
}

func (d *Deferred) Error() string {
	if d != nil && d.Kind == "tool_approval" {
		return "Waiting for tool approval"
	}
	return "Waiting for user input"
}
