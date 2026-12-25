package query

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"time"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// localTime converts nonzero times to time.Local for external reads; zero values remain unknown.
// Projections in sessions.db, including payload timestamps, stay in UTC. Position keys and cursors use UTC nanoseconds.
func localTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.Local()
}

// LocalMessage converts known times in a complete message snapshot to the external timezone, shared by queries and events.
func LocalMessage(message *channelmodel.Message) {
	message.Time = localTime(message.Time)
	message.Payload = localMessagePayload(message.Payload)
	for i := range message.Subsessions {
		message.Subsessions[i].LastReplyTime = localTime(message.Subsessions[i].LastReplyTime)
		message.Subsessions[i].CreatedAt = localTime(message.Subsessions[i].CreatedAt)
	}
	for i := range message.Submessages {
		localSubmessage(&message.Submessages[i])
	}
}

func localSubmessage(submessage *channelmodel.Submessage) {
	submessage.Time = localTime(submessage.Time)
	for i := range submessage.Submessages {
		localSubmessage(&submessage.Submessages[i])
	}
}

// localSessionPayload converts createdAt/updatedAt in Session.payload.
func localSessionPayload(raw jsontext.Value) jsontext.Value {
	out, _ := localObjectTimes(raw, "createdAt", "updatedAt")
	return out
}

// localMessagePayload converts Message.payload.turn.startedAt, preserving all other keys and values.
func localMessagePayload(raw jsontext.Value) jsontext.Value {
	fields, ok := decodeObject(raw)
	if !ok {
		return raw
	}
	turn, changed := localObjectTimes(fields["turn"], "startedAt")
	if !changed {
		return raw
	}
	fields["turn"] = turn
	return encodeObject(raw, fields)
}

// localObjectTimes rewrites RFC3339 strings at specified JSON object keys to time.Local;
// other values retain their bytes and keys encode deterministically. Non-objects, missing values, and unparseable values stay unchanged; no rewrite returns the original text.
func localObjectTimes(raw jsontext.Value, keys ...string) (jsontext.Value, bool) {
	fields, ok := decodeObject(raw)
	if !ok {
		return raw, false
	}
	changed := false
	for _, key := range keys {
		value, ok := fields[key]
		if !ok {
			continue
		}
		var text string
		if json.Unmarshal(value, &text) != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			continue
		}
		local := at.Local().Format(time.RFC3339Nano)
		if local == text {
			continue
		}
		encoded, err := json.Marshal(local)
		if err != nil {
			continue
		}
		fields[key] = encoded
		changed = true
	}
	if !changed {
		return raw, false
	}
	return encodeObject(raw, fields), true
}

func decodeObject(raw jsontext.Value) (map[string]jsontext.Value, bool) {
	if len(raw) == 0 || raw.Kind() != '{' {
		return nil, false
	}
	var fields map[string]jsontext.Value
	if json.Unmarshal(raw, &fields) != nil {
		return nil, false
	}
	return fields, true
}

// encodeObject reencodes in deterministic key order, falling back to the original text on failure.
func encodeObject(raw jsontext.Value, fields map[string]jsontext.Value) jsontext.Value {
	out, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return raw
	}
	return out
}
