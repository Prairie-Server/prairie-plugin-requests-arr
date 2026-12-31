package router

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	pluginv1 "github.com/prairie-server/prairie-plugin-sdk/pkg/pluginproto/prairie/plugin/v1"
	"github.com/prairie-server/prairie-plugin-sdk/pkg/pluginsdk/httpclient"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/prairie-server/prairie-plugin-requests-arr/internal/arr"
)

// detectableOnly identifies itself as appName and fails every other call.
func detectableOnly(t *testing.T, appName string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/system/status" {
			_, _ = w.Write([]byte(`{"appName":"` + appName + `","version":"5.0"}`))
			return
		}
		http.Error(w, "broken", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// listingFailed reports whether err is detectableOnly's answer to a listing.
func listingFailed(err error) bool {
	var upstream *httpclient.StatusError
	return errors.As(err, &upstream) && upstream.StatusCode == http.StatusInternalServerError
}

func TestConfigNumbersAcceptEveryEncoding(t *testing.T) {
	cfg := map[string]any{
		"float": float64(4), "int": 5, "string": "6", "bool": true,
		"list": []any{float64(1), 2, "3", true},
	}
	for key, want := range map[string]int{"float": 4, "int": 5, "string": 6} {
		if got := getIntPtr(cfg, key); got == nil || *got != want {
			t.Errorf("getIntPtr(%q) = %v, want %d", key, got, want)
		}
	}
	for _, key := range []string{"bool", "missing"} {
		if got := getIntPtr(cfg, key); got != nil {
			t.Errorf("getIntPtr(%q) = %d, want nil", key, *got)
		}
	}
	if got := getIntSlice(cfg, "list"); !reflect.DeepEqual(got, []int{1, 2, 3}) {
		t.Errorf("getIntSlice(list) = %v, want [1 2 3]", got)
	}
	for _, key := range []string{"string", "missing"} {
		if got := getIntSlice(cfg, key); got != nil {
			t.Errorf("getIntSlice(%q) = %v, want nil", key, got)
		}
	}
}

func TestOptionsFailWhenServiceIsDetectedButListingFails(t *testing.T) {
	for _, app := range []string{"Sonarr", "Radarr"} {
		t.Run(app, func(t *testing.T) {
			conn := connTo(t, detectableOnly(t, app).URL, "")
			if _, err := New().ListConfigOptions(context.Background(), &pluginv1.ListConfigOptionsRequest{Connection: conn}); !listingFailed(err) {
				t.Errorf("ListConfigOptions error = %v, want the listing's 500", err)
			}
			resp, err := New().TestConnection(context.Background(), &pluginv1.TestConnectionRequest{Connection: conn})
			if err != nil {
				t.Fatalf("TestConnection: %v", err)
			}
			if resp.GetOk() || !strings.Contains(resp.GetMessage(), "500") {
				t.Errorf("TestConnection = %+v, want the listing's 500", resp)
			}
		})
	}
}

func TestCheckStatusSkipsTargetsItCannotRead(t *testing.T) {
	conn := connTo(t, detectableOnly(t, "Radarr").URL, "radarr")
	for _, tc := range []struct{ name, mediaType, connectionID string }{
		{"unknown connection", string(arr.MediaTypeMovie), "gone"},
		{"failing movie server", string(arr.MediaTypeMovie), conn.GetId()},
		{"failing series server", string(arr.MediaTypeSeries), conn.GetId()},
		{"unsupported media type", "book", conn.GetId()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := New().CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
				Request:     &pluginv1.RequestDescriptor{MediaType: tc.mediaType},
				Connections: []*pluginv1.RouterConnection{conn},
				Targets:     []*pluginv1.TargetRef{{ConnectionId: tc.connectionID, ExternalId: "7"}},
			})
			if err != nil {
				t.Fatalf("CheckStatus: %v", err)
			}
			if len(resp.GetStatuses()) != 0 {
				t.Fatalf("statuses = %+v, want none", resp.GetStatuses())
			}
		})
	}
}

func TestSubmitRejectsUnsupportedMediaType(t *testing.T) {
	if _, err := submit(context.Background(), arr.Request{MediaType: "book"}, arr.Instance{}); err == nil {
		t.Fatal("submit accepted an unsupported media type")
	}
	if got := descriptorToRequest(nil); !reflect.DeepEqual(got, arr.Request{}) {
		t.Fatalf("descriptorToRequest(nil) = %+v, want zero", got)
	}
}

func TestMessagesAndLabels(t *testing.T) {
	if got := kindForMediaType(arr.MediaTypeSeries); got != "sonarr" {
		t.Errorf("series kind = %q", got)
	}
	if got := kindForMediaType(arr.MediaTypeMovie); got != "radarr" {
		t.Errorf("movie kind = %q", got)
	}
	if got := statusMessage(errors.New("plain")); got != "plain" {
		t.Errorf("statusMessage(plain) = %q", got)
	}
	if got := statusMessage(status.Error(codes.InvalidArgument, "wrong app")); got != "wrong app" {
		t.Errorf("statusMessage(status) = %q", got)
	}
	for n, want := range map[int64]string{512: "512 B", 1536: "1.5 KiB", 3 << 40: "3.0 TiB"} {
		if got := humanizeBytes(n); got != want {
			t.Errorf("humanizeBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
