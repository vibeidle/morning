package channelclient

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestSyncIntegrity(t *testing.T) {
	t.Parallel()
	valid := "{\"type\":\"header\",\"seq\":1}\n{\"type\":\"contact\",\"data\":{\"id\":\"alice\"}}\n{\"type\":\"trailer\",\"seq\":1,\"contacts\":1}\n"
	for name, body := range map[string]string{
		"valid": valid,
		"unordered": "{\"type\":\"header\",\"seq\":1}\n" +
			"{\"type\":\"contact\",\"data\":{\"id\":\"z\"}}\n" +
			"{\"type\":\"contact\",\"data\":{\"id\":\"a\"}}\n" +
			"{\"type\":\"trailer\",\"seq\":1,\"contacts\":2}\n",
		"truncated":    strings.Split(valid, `{"type":"trailer"`)[0],
		"count":        strings.Replace(valid, `"contacts":1`, `"contacts":2`, 1),
		"seq":          strings.Replace(valid, `"seq":1,"contacts"`, `"seq":2,"contacts"`, 1),
		"trailing":     valid + `{}`,
		"extra record": strings.Replace(valid, `{"type":"trailer"`, `{"type":"contact","data":{"id":"alice"}}`+"\n"+`{"type":"trailer"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeSyncFixture(w, body)
			}))
			defer server.Close()
			transport := rewriteTransport{url: server.URL}
			client := New(transport, time.Second)
			_, err := client.Sync(t.Context(), false, func(SyncRecord) error { return nil })
			if (err == nil) != (name == "valid" || name == "unordered") {
				t.Fatal(err)
			}
		})
	}
}

func TestSyncDecodedRecords(t *testing.T) {
	t.Parallel()
	body := `{"type":"header","seq":8}
{"data":{"id":"alice","phones":["001"],"isContact":false,"payload":{"n":9007199254740993}},"type":"contact"}
{"data":{"id":"g","name":"群","members":[{"contactID":"alice","nickName":"昵称"}],"future":true},"type":"group"}
{"type":"trailer","seq":8,"contacts":1,"groups":1,"memberRefs":1}
`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeSyncFixture(w, body)
	}))
	defer server.Close()
	client := New(rewriteTransport{url: server.URL}, time.Second)
	var records []SyncRecord
	result, err := client.Sync(t.Context(), false, func(v SyncRecord) error {
		records = append(records, v)
		return nil
	})
	if err != nil || result != (SyncResult{Seq: 8, Contacts: 1, Groups: 1, MemberRefs: 1}) || len(records) != 2 {
		t.Fatal(result, records, err)
	}
	contact, group := records[0].Contact, records[1].Group
	if contact == nil || records[0].Group != nil || records[1].Contact != nil || contact.ID != "alice" || len(contact.Phones) != 1 || contact.Phones[0] != "001" || contact.IsContact || string(contact.Payload) != `{"n":9007199254740993}` {
		t.Fatal("contact decoding lost source values", records)
	}
	if group == nil || group.ID != "g" || group.Name != "群" || len(group.Members) != 1 || group.Members[0].ContactID != "alice" || group.Members[0].NickName != "昵称" {
		t.Fatal("group decoding lost source values", records)
	}
	calls := 0
	_, err = client.Sync(t.Context(), false, func(SyncRecord) error {
		calls++
		return errors.ErrResourceExhausted
	})
	if !errors.Is(err, errors.ErrResourceExhausted) || calls != 1 {
		t.Fatal("consumer failure did not stop the stream", calls, err)
	}
}

type rewriteTransport struct{ url string }

func (t rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	u, _ := http.NewRequestWithContext(r.Context(), r.Method, t.url+r.URL.RequestURI(), r.Body)
	u.Header = r.Header
	return http.DefaultTransport.RoundTrip(u)
}

// writeSyncFixture keeps fixture corruption independent of the production SSE parser.
func writeSyncFixture(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/event-stream")
	sequence := 0
	for line := range strings.SplitSeq(body, "\n") {
		if line == "" {
			continue
		}
		var wire map[string]jsontext.Value
		_ = json.Unmarshal([]byte(line), &wire)
		var kind string
		_ = json.Unmarshal(wire["type"], &kind)
		delete(wire, "type")
		data := wire["data"]
		if data == nil {
			data, _ = json.Marshal(wire)
		}
		sequence++
		fmt.Fprintf(w, "id: %d\nevent: sync.%s\ndata: %s\n\n", sequence, kind, data)
	}
	fmt.Fprintf(w, "id: %d\nevent: done\ndata: {}\n\n", sequence+1)
}
