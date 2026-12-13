package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientRateLimitRetryAndMediaFallback(t *testing.T) {
	var uploadAttempts atomic.Int32
	var slept []time.Duration

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errcode":"M_UNKNOWN_TOKEN","error":"bad token"}`))
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/_matrix/media/v3/upload":
			n := uploadAttempts.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"errcode":"M_LIMIT_EXCEEDED","error":"Too Many Requests","retry_after_ms":250}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"content_uri": "mxc://example.com/abc123"})

		case r.Method == http.MethodGet && r.URL.Path == "/_matrix/client/v1/media/download/example.com/old":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errcode":"M_UNRECOGNIZED","error":"not found"}`))

		case r.Method == http.MethodGet && r.URL.Path == "/_matrix/media/v3/download/example.com/old":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("legacy-bytes"))

		case r.Method == http.MethodPut && r.URL.Path == "/_matrix/client/v3/rooms/!r:example.com/state/m.room.image_pack/":
			_ = json.NewEncoder(w).Encode(map[string]string{"event_id": "$evt1"})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-tok", nil)
	client.Sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}

	ctx := context.Background()

	// Upload with 429 retry
	mxc, err := client.UploadMedia(ctx, "cat.png", "image/png", []byte("png-data"))
	if err != nil {
		t.Fatalf("UploadMedia: %v", err)
	}
	if mxc != "mxc://example.com/abc123" {
		t.Fatalf("unexpected mxc: %q", mxc)
	}
	if len(slept) != 1 || slept[0] != 250*time.Millisecond {
		t.Fatalf("expected 250ms retry backoff, got %v", slept)
	}

	// Download with v1 -> v3 fallback
	data, ct, err := client.DownloadMedia(ctx, "mxc://example.com/old")
	if err != nil {
		t.Fatalf("DownloadMedia: %v", err)
	}
	if string(data) != "legacy-bytes" || ct != "image/png" {
		t.Fatalf("unexpected download: (%q, %q)", string(data), ct)
	}

	// Empty state_key PUT
	evtID, err := client.PutRoomState(ctx, "!r:example.com", "m.room.image_pack", "", map[string]any{})
	if err != nil || evtID != "$evt1" {
		t.Fatalf("PutRoomState empty state_key got (%q, %v)", evtID, err)
	}
}
