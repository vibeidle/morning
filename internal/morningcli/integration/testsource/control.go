package testsource

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"net"
	"net/http"
	"strings"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Handler returns the test control API intended only for loopback addresses: POST /events and GET /health.
func (s *Source) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /events", s.handleEvents)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			writeJSON(w, http.StatusForbidden, map[string]string{"message": "loopback connections only"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Source) handleEvents(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "invalid request body"})
		return
	}
	var input struct {
		Type string         `json:"type"`
		Data jsontext.Value `json:"data"`
	}
	if err := json.Unmarshal(body, &input, json.RejectUnknownMembers(true)); err != nil || strings.TrimSpace(input.Type) == "" || input.Data.Kind() != '{' {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "type and an object data are required"})
		return
	}
	if err := s.emit(r, input.Type, input.Data); err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, errors.ErrInvalidArgument) {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]string{"message": errors.Describe(err).Message})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// emit saves a synthetic message before reporting the source event; the group directory also defines available sessions.
func (s *Source) emit(r *http.Request, kind string, data jsontext.Value) error {
	event := channelmodel.Event{Type: kind, Data: data}
	if kind == "sync.delta" {
		var delta channelmodel.SyncDelta
		if err := json.Unmarshal(data, &delta); err != nil {
			return errors.ErrInvalidArgument.New("Invalid sync.delta data.")
		}
		if len(delta.Groups) > 0 {
			s.mu.Lock()
			for _, group := range delta.Groups {
				if strings.TrimSpace(group.ID) != "" {
					s.groups[group.ID] = group
					s.members[group.ID] = group.Members
				}
			}
			s.revision++
			s.mu.Unlock()
		}
	}
	if kind == "message.created" {
		var message channelmodel.Message
		if err := json.Unmarshal(data, &message); err != nil {
			return errors.ErrInvalidArgument.New("Invalid message.created data.")
		}
		session, ok := s.session(message.SessionID)
		if !ok || strings.TrimSpace(message.ID) == "" || strings.ContainsRune(message.ID, 0) {
			return errors.ErrInvalidArgument.New("message.created must target a known test session with an ID.")
		}
		if message.SessionName == "" {
			message.SessionName = session.Name
		}
		event.Data = mustJSON(message)
		s.mu.Lock()
		s.messages = append(s.messages, message)
		s.mu.Unlock()
	}
	return s.reportOne(r.Context(), event)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
