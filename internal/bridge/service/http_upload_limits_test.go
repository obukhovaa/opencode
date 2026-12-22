package service

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opencode-ai/opencode/internal/bridge"
)

type countedBody struct {
	io.Reader
	reads int
}

func (b *countedBody) Read(p []byte) (int, error) { b.reads++; return b.Reader.Read(p) }
func (*countedBody) Close() error                 { return nil }

func TestUploadBodyLimits(t *testing.T) {
	s, _ := newOrchestratorForTest(t)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	// 22.5 MiB of bytes gives a 30 MiB base64 field, plus the JSON envelope.
	data := bytes.Repeat([]byte("p"), 45<<19)
	in := bridge.Inbound{Peer: bridge.PeerRef{Channel: "external", Identity: "test", PeerID: "p"}, Attachments: []bridge.Attachment{{FileName: "book.pdf", MimeType: "application/pdf", Content: data}}}
	body, err := json.Marshal(in)
	require.NoError(t, err)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest("POST", "/router/inbound", bytes.NewReader(body)))
	require.Equal(t, http.StatusAccepted, rr.Code)
	got := <-s.inboundCh
	require.Equal(t, data, got.Attachments[0].Content)
	for _, tc := range []struct {
		path  string
		size  int
		limit int
	}{
		{"/router/inbound", 41 << 20, 40 << 20}, {"/router/send", 2 << 20, 1 << 20}, {"/router/control", 2 << 20, 1 << 20}, {"/router/questions/q/reply", 2 << 20, 1 << 20},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, httptest.NewRequest("POST", tc.path, strings.NewReader(strings.Repeat("x", tc.size))))
			require.Equal(t, http.StatusRequestEntityTooLarge, rr.Code)
			var v struct {
				BodyTooLarge bool `json:"bodyTooLarge"`
				LimitBytes   int  `json:"limitBytes"`
			}
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &v))
			require.True(t, v.BodyTooLarge)
			require.Equal(t, tc.limit, v.LimitBytes)
			require.Empty(t, s.inboundCh)
		})
	}
}

func TestUploadBodySlotsKnownAndUnknownLength(t *testing.T) {
	s, _ := newOrchestratorForTest(t)
	for i := 0; i < cap(inboundBodySlots); i++ {
		inboundBodySlots <- struct{}{}
	}
	defer func() {
		for len(inboundBodySlots) > 0 {
			<-inboundBodySlots
		}
	}()
	payload := `{"peer":{"channel":"external","identity":"test","peerId":"p"},"text":"` + strings.Repeat("x", 1900) + `"}`
	for _, tc := range []struct {
		name    string
		length  int64
		chunked bool
		code    int
	}{
		{"known small", int64(len(payload)), false, 202}, {"unknown small", -1, false, 429}, {"chunked small", -1, true, 429}, {"large", 2 << 20, false, 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &countedBody{Reader: strings.NewReader(payload)}
			r := httptest.NewRequest("POST", "/router/inbound", nil)
			r.Body = b
			r.ContentLength = tc.length
			if tc.chunked {
				r.TransferEncoding = []string{"chunked"}
			}
			rr := httptest.NewRecorder()
			s.handleInbound(rr, r)
			require.Equal(t, tc.code, rr.Code)
			if tc.code == 429 {
				require.Zero(t, b.reads)
				require.Equal(t, "1", rr.Header().Get("Retry-After"))
				require.Contains(t, rr.Body.String(), `"dispatcherSaturated":true`)
			} else {
				<-s.inboundCh
			}
		})
	}
}

func TestUploadReadSlotReleasedOnDecodeRefusal(t *testing.T) {
	s, _ := newOrchestratorForTest(t)
	for i := 0; i < 8; i++ {
		r := httptest.NewRequest("POST", "/router/inbound", strings.NewReader("{"))
		r.ContentLength = -1
		rr := httptest.NewRecorder()
		s.handleInbound(rr, r)
		require.Equal(t, 400, rr.Code)
		require.Empty(t, inboundBodySlots)
	}
}
