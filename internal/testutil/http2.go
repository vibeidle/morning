package testutil

import (
	"io"
	"net"
	"net/http"
	"sync"
	"testing"

	"golang.org/x/net/http2"
)

// HTTP2RefusedAfterBody simulates a peer that loses its outcome after receiving a
// complete request. A replay gets HTTP 500, so an unsafe retry fails on its ledger,
// not on a retry delay or timeout. The caller records each received body.
// The response encodes :status 500 as HPACK static-table index 14.
func HTTP2RefusedAfterBody(t *testing.T, receive func([]byte)) (string, *http.Client) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: protocols}
	client := &http.Client{Transport: transport}
	var wg sync.WaitGroup
	wg.Go(func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		preface := make([]byte, len(http2.ClientPreface))
		if _, err := io.ReadFull(conn, preface); err != nil || string(preface) != http2.ClientPreface {
			t.Errorf("HTTP/2 preface: %q, %v", preface, err)
			return
		}
		framer := http2.NewFramer(conn, conn)
		if err := framer.WriteSettings(); err != nil {
			t.Error(err)
			return
		}
		bodies := make(map[uint32][]byte)
		first := true
		for {
			frame, err := framer.ReadFrame()
			if err != nil {
				return
			}
			id, complete := frame.Header().StreamID, false
			switch frame := frame.(type) {
			case *http2.SettingsFrame:
				if !frame.IsAck() {
					err = framer.WriteSettingsAck()
				}
			case *http2.HeadersFrame:
				complete = frame.StreamEnded()
			case *http2.DataFrame:
				bodies[id] = append(bodies[id], frame.Data()...)
				complete = frame.StreamEnded()
			}
			if complete {
				receive(bodies[id])
				delete(bodies, id)
				if first {
					err = framer.WriteRSTStream(id, http2.ErrCodeRefusedStream)
					first = false
				} else {
					err = framer.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: []byte{0x8e}, EndHeaders: true, EndStream: true})
				}
			}
			if err != nil {
				t.Error(err)
				return
			}
		}
	})
	t.Cleanup(func() {
		client.CloseIdleConnections()
		listener.Close()
		wg.Wait()
	})
	return "http://" + listener.Addr().String(), client
}
