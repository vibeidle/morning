package channeltest

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/errors/errhttp"
)

// InfoReader is the only input needed by the isolated connection fixture.
type InfoReader interface {
	Info(context.Context) (model.Channel, error)
}

// Handler exposes the fixture through the real discovery and call protocol.
func Handler(source InfoReader) http.Handler {
	mux := http.NewServeMux()
	names := []string{channelclient.ToolChannelInfo}
	sender, sends := source.(sendMessageSource)
	streamer, streams := source.(streamMessageSource)
	if sends || streams {
		names = append(names, channelclient.ToolMessageSend)
	}
	if _, ok := source.(http.Handler); ok {
		names = append(names, channelclient.ToolContactGet, channelclient.ToolGroupGet, channelclient.ToolSessionList, channelclient.ToolSessionGet, channelclient.ToolMessageList, channelclient.ToolMessageGet, channelclient.ToolSubsessionGet, channelclient.ToolSyncPull)
	}
	if declarations, ok := source.(interface{ ToolNames() []string }); ok {
		names = append([]string{channelclient.ToolChannelInfo}, declarations.ToolNames()...)
	}
	mux.HandleFunc("GET /tools", func(w http.ResponseWriter, r *http.Request) {
		items := make([]channelclient.ToolSpec, 0, len(names))
		if provider, ok := source.(interface {
			ToolSpecs() []channelclient.ToolSpec
		}); ok {
			items = append(items, provider.ToolSpecs()...)
			if !slices.ContainsFunc(items, func(spec channelclient.ToolSpec) bool { return spec.Name == channelclient.ToolChannelInfo }) {
				info, _ := channelclient.StandardTool(channelclient.ToolChannelInfo)
				items = append([]channelclient.ToolSpec{info}, items...)
			}
		} else {
			for _, name := range names {
				spec, _ := channelclient.StandardTool(name)
				items = append(items, spec)
			}
		}
		write(w, r, map[string]any{"items": items}, nil)
	})
	mux.HandleFunc("POST /call", func(w http.ResponseWriter, r *http.Request) {
		var request channelclient.ToolRequest
		if json.UnmarshalRead(r.Body, &request) != nil {
			write(w, r, nil, errors.ErrInvalidArgument)
			return
		}
		if request.Name == channelclient.ToolChannelInfo {
			v, err := source.Info(r.Context())
			write(w, r, channelclient.InfoResp{SelfID: &v.SelfID, DisplayName: &v.DisplayName, AvatarURL: &v.AvatarURL, Payload: v.Payload.Bytes()}, err)
			return
		}
		if request.Name == channelclient.ToolMessageSend && request.Stream && streams {
			var q channelclient.SendReq
			if json.Unmarshal(request.Arguments, &q) != nil {
				write(w, r, nil, errors.ErrInvalidArgument)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			sequence := 0
			_ = streamer.SendMessageStream(r.Context(), q, func(frame channelclient.ToolFrame) error {
				sequence++
				if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", sequence, frame.Event, frame.Data); err != nil {
					return err
				}
				if flusher != nil {
					flusher.Flush()
				}
				return nil
			})
			return
		}
		if request.Name == channelclient.ToolMessageSend && sends {
			var q channelclient.SendReq
			if json.Unmarshal(request.Arguments, &q) != nil {
				write(w, r, nil, errors.ErrInvalidArgument)
				return
			}
			v, err := sender.SendMessage(r.Context(), q)
			writePartial(w, r, v, err)
			return
		}
		if handler, ok := source.(http.Handler); ok {
			raw, _ := json.Marshal(request)
			r.Body = http.NoBody
			r.Body = io.NopCloser(strings.NewReader(string(raw)))
			handler.ServeHTTP(w, r)
			return
		}
		write(w, r, nil, errors.ErrNotFound)
	})
	if handler, ok := source.(http.Handler); ok {
		mux.Handle("/", handler)
	}
	return mux
}

// sendMessageSource is the minimal direct-send fixture; it is reached only through /call.
type sendMessageSource interface {
	SendMessage(context.Context, channelclient.SendReq) (channelclient.SendResp, error)
}

// streamMessageSource is the minimal SSE direct-send fixture.
type streamMessageSource interface {
	SendMessageStream(context.Context, channelclient.SendReq, func(channelclient.ToolFrame) error) error
}

// Call reads tool arguments without sharing a Channel SDK decoder.
func Call(r *http.Request) (string, url.Values) {
	var request channelclient.ToolRequest
	if r.Method != "POST" || r.URL.Path != "/call" || json.UnmarshalRead(r.Body, &request) != nil {
		return "", nil
	}
	var args map[string]jsontext.Value
	if json.Unmarshal(request.Arguments, &args) != nil {
		return "", nil
	}
	values := url.Values{}
	for key, raw := range args {
		var value string
		if json.Unmarshal(raw, &value) != nil {
			value = string(raw)
		}
		values.Set(key, value)
	}
	return request.Name, values
}

// SyncFrames writes independent wire frames for directory fixtures.
func SyncFrames(w http.ResponseWriter, frames ...struct {
	Event string
	Data  string
}) {
	w.Header().Set("Content-Type", "text/event-stream")
	for i, frame := range frames {
		fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", i+1, frame.Event, frame.Data)
	}
}

// writePartial keeps the known send result in a failure envelope.
func writePartial(w http.ResponseWriter, r *http.Request, data any, err error) {
	if err == nil {
		write(w, r, data, nil)
		return
	}
	report := errors.Describe(err)
	status := errhttp.Status(report.Kind)
	raw, marshalErr := json.Marshal(struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{report.Code, data})
	if marshalErr != nil {
		status = 500
		raw = []byte(`{"code":"common.internal"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func write(w http.ResponseWriter, r *http.Request, data any, err error) {
	status, code := 200, "ok"
	if err != nil {
		report := errors.Describe(err)
		status = errhttp.Status(report.Kind)
		code = report.Code
	}
	raw, marshalErr := json.Marshal(struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{code, data})
	if marshalErr != nil {
		status = 500
		raw = []byte(`{"code":"common.internal"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
