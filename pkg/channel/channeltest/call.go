// Package channeltest exercises the SDK registry without starting registration or a tunnel.
package channeltest

import (
	"bytes"
	"encoding/json/v2"
	"net/http/httptest"

	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/id"
)

// Call executes one JSON tool call using the same argument validation and dispatch as production.
func Call(service *channel.Service, name string, args any) (*httptest.ResponseRecorder, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := json.Marshal(map[string]any{"callID": id.NewTypeID("call"), "name": name, "arguments": args})
	if err != nil {
		return nil, err
	}
	request := httptest.NewRequest("POST", "/call", bytes.NewReader(raw))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	service.ServeHTTP(response, request)
	return response, nil
}
