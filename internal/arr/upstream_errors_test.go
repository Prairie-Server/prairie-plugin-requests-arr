package arr

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prairie-server/prairie-plugin-sdk/pkg/pluginsdk/httpclient"
)

// failing answers "METHOD /path" with 400 and passes everything else on.
func failing(call string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path == call {
			http.Error(w, "refused", http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// answering serves fixed JSON bodies by path, and 404 for any other path.
func answering(bodies map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	})
}

func serve(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func wantUpstreamStatus(t *testing.T, err error, code int) {
	t.Helper()
	var status *httpclient.StatusError
	if !errors.As(err, &status) || status.StatusCode != code {
		t.Fatalf("err = %v, want upstream status %d", err, code)
	}
}

func TestIntegrationOptionsFailWithTheirListings(t *testing.T) {
	lists := answering(map[string]string{
		"/api/v3/rootfolder":     `[{"id":1,"path":"/media"}]`,
		"/api/v3/qualityprofile": `[{"id":3,"name":"HD"}]`,
		"/api/v3/tag":            `[]`,
	})
	for _, path := range []string{"/api/v3/rootfolder", "/api/v3/qualityprofile", "/api/v3/tag"} {
		t.Run(path, func(t *testing.T) {
			server := serve(t, failing("GET "+path, lists))
			instance := Instance{BaseURL: server.URL, APIKeyRef: "key"}
			_, err := NewRadarrClient(server.Client()).ListMovieIntegrationOptions(context.Background(), instance)
			wantUpstreamStatus(t, err, http.StatusBadRequest)
			_, err = NewSonarrClient(server.Client()).ListSeriesIntegrationOptions(context.Background(), instance)
			wantUpstreamStatus(t, err, http.StatusBadRequest)
		})
	}
}

func TestSubmitMovieRejectsIncompleteRequests(t *testing.T) {
	profile := 3
	client := NewRadarrClient(nil)
	if _, err := client.SubmitMovie(context.Background(), Request{MediaType: MediaTypeSeries}, Instance{QualityProfileID: &profile}); err == nil {
		t.Error("a series was accepted as a movie")
	}
	if _, err := client.SubmitMovie(context.Background(), Request{MediaType: MediaTypeMovie, TMDBID: 603}, Instance{}); err == nil {
		t.Error("a movie was accepted without a quality profile")
	}
}

func TestSubmitMovieReturnsRadarrErrors(t *testing.T) {
	profile := 3
	bodies := map[string]string{"/api/v3/movie": `[]`, "/api/v3/movie/lookup/tmdb": `{"title":"The Matrix","tmdbId":603}`}
	for _, call := range []string{"GET /api/v3/movie", "GET /api/v3/movie/lookup/tmdb", "POST /api/v3/movie"} {
		t.Run(call, func(t *testing.T) {
			server := serve(t, failing(call, answering(bodies)))
			_, err := NewRadarrClient(server.Client()).SubmitMovie(context.Background(),
				Request{MediaType: MediaTypeMovie, TMDBID: 603}, Instance{BaseURL: server.URL, APIKeyRef: "key", QualityProfileID: &profile})
			wantUpstreamStatus(t, err, http.StatusBadRequest)
		})
	}
	t.Run("lookup without a match", func(t *testing.T) {
		server := serve(t, answering(map[string]string{"/api/v3/movie": `[]`, "/api/v3/movie/lookup/tmdb": `{}`}))
		_, err := NewRadarrClient(server.Client()).SubmitMovie(context.Background(),
			Request{MediaType: MediaTypeMovie, TMDBID: 603}, Instance{BaseURL: server.URL, APIKeyRef: "key", QualityProfileID: &profile})
		if err == nil {
			t.Fatal("a movie Radarr does not know was accepted")
		}
	})
}

func TestCheckMovieStatusWithoutAMovieToRead(t *testing.T) {
	check := func(t *testing.T, externalID string, handler http.Handler) (FulfillmentStatus, error) {
		server := serve(t, handler)
		return NewRadarrClient(server.Client()).CheckMovieStatus(context.Background(),
			Request{MediaType: MediaTypeMovie, ExternalID: externalID}, Instance{BaseURL: server.URL, APIKeyRef: "key"})
	}
	emptyQueue := answering(map[string]string{"/api/v3/queue/details": `[]`})

	status, err := check(t, "", emptyQueue)
	if err != nil || status.Status != StatusQueued || status.ExternalStatus != "external_id_unavailable" {
		t.Errorf("no ID: status = %+v, err = %v", status, err)
	}
	status, err = check(t, "7", emptyQueue)
	if err != nil || status.Status != StatusFailed || status.ExternalStatus != "not_found" {
		t.Errorf("removed movie: status = %+v, err = %v", status, err)
	}
	_, err = check(t, "7", failing("GET /api/v3/queue/details", emptyQueue))
	wantUpstreamStatus(t, err, http.StatusBadRequest)
	_, err = check(t, "7", failing("GET /api/v3/movie/7", emptyQueue))
	wantUpstreamStatus(t, err, http.StatusBadRequest)
}

func TestSubmitSeriesRejectsIncompleteRequests(t *testing.T) {
	profile, tvdbID := 3, 121361
	for name, tc := range map[string]struct {
		req      Request
		instance Instance
	}{
		"movie":      {Request{MediaType: MediaTypeMovie, TVDBID: &tvdbID}, Instance{QualityProfileID: &profile}},
		"no profile": {Request{MediaType: MediaTypeSeries, TVDBID: &tvdbID}, Instance{}},
		"no tvdb id": {Request{MediaType: MediaTypeSeries}, Instance{QualityProfileID: &profile}},
	} {
		if _, err := NewSonarrClient(nil).SubmitSeries(context.Background(), tc.req, tc.instance); err == nil {
			t.Errorf("%s: request was accepted", name)
		}
	}
}

// Each Sonarr call a submission depends on fails the submission, so the host
// retries it instead of recording a request that acquires nothing.
func TestSubmitSeriesReturnsSonarrErrors(t *testing.T) {
	const series = "/api/v3/series/24"
	for _, tc := range []struct {
		call   string
		exists bool
		req    Request
	}{
		{"GET /api/v3/series", false, Request{}},
		{"GET /api/v3/series/lookup", false, Request{}},
		{"POST /api/v3/series", false, Request{}},
		{"GET " + series, true, Request{Seasons: []int{1}}},
		{"PUT " + series, true, Request{Seasons: []int{1}}},
		{"GET /api/v3/episode", true, Request{Seasons: []int{1}}},
		{"POST /api/v3/command", true, Request{Seasons: []int{1}}},
		{"GET " + series, true, tmdbSeasonOne},
		{"GET /api/v3/episode", true, tmdbSeasonOne},
	} {
		t.Run(tc.call, func(t *testing.T) {
			f := newFakeSonarr(t, tc.exists, fourSeasons()...)
			_, err := f.submitWith(serve(t, failing(tc.call, sonarrV4(f.ServeHTTP))), tc.req, nil)
			wantUpstreamStatus(t, err, http.StatusBadRequest)
		})
	}
}

func TestSubmitSeriesUnknownToSonarr(t *testing.T) {
	f := newFakeSonarr(t, false)
	server := serve(t, answering(map[string]string{"/api/v3/series": `[]`, "/api/v3/series/lookup": `[{"tvdbId":1}]`}))
	if _, err := f.submitWith(server, Request{}, nil); err == nil || !strings.Contains(err.Error(), "no series found") {
		t.Fatalf("err = %v, want no series found", err)
	}
}

func TestCheckSeriesStatusWithoutASeriesToRead(t *testing.T) {
	check := func(t *testing.T, req Request, handler http.Handler) (FulfillmentStatus, error) {
		server := serve(t, handler)
		req.MediaType = MediaTypeSeries
		return NewSonarrClient(server.Client()).CheckSeriesStatus(context.Background(), req, Instance{BaseURL: server.URL, APIKeyRef: "key"})
	}
	whole, dated := Request{ExternalID: "24"}, tmdbSeasonOne
	dated.ExternalID = "24"
	emptyQueue := answering(map[string]string{"/api/v3/queue/details": `[]`})

	status, err := check(t, Request{}, emptyQueue)
	if err != nil || status.Status != StatusQueued || status.ExternalStatus != "external_id_unavailable" {
		t.Errorf("no ID: status = %+v, err = %v", status, err)
	}
	for name, req := range map[string]Request{"whole": whole, "dated": dated} {
		status, err = check(t, req, emptyQueue)
		if err != nil || status.Status != StatusFailed || status.ExternalStatus != "not_found" {
			t.Errorf("%s: removed series: status = %+v, err = %v", name, status, err)
		}
		_, err = check(t, req, failing("GET /api/v3/series/24", emptyQueue))
		wantUpstreamStatus(t, err, http.StatusBadRequest)
	}
	_, err = check(t, whole, failing("GET /api/v3/queue/details", emptyQueue))
	wantUpstreamStatus(t, err, http.StatusBadRequest)
	f := splitCour(t, true)
	_, err = check(t, dated, failing("GET /api/v3/episode", sonarrV4(f.ServeHTTP)))
	wantUpstreamStatus(t, err, http.StatusBadRequest)
}

func TestDetectService(t *testing.T) {
	long := strings.Repeat("x", 60)
	for _, tc := range []struct{ body, kind, label, message string }{
		{`{"appName":"Sonarr","version":"4.0.14"}`, "sonarr", "Sonarr 4.0.14", ""},
		{`{"appName":"radarr","version":"5.1"}`, "radarr", "Radarr 5.1", ""},
		{`{}`, "", "", "not as Sonarr or Radarr"},
		{`{"appName":"Lidarr"}`, "", "", "This is Lidarr"},
		{`{"appName":"` + long + `"}`, "", "", strings.Repeat("x", 40) + "…"},
	} {
		server := serve(t, answering(map[string]string{"/api/v3/system/status": tc.body}))
		kind, label, err := DetectService(context.Background(), httpclient.New(server.URL, "key", nil))
		if tc.message != "" {
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Errorf("%s: err = %v, want %q", tc.body, err, tc.message)
			}
			continue
		}
		if err != nil || kind != tc.kind || label != tc.label {
			t.Errorf("%s: got %q, %q, %v", tc.body, kind, label, err)
		}
	}
	server := serve(t, failing("GET /api/v3/system/status", answering(nil)))
	_, _, err := DetectService(context.Background(), httpclient.New(server.URL, "key", nil))
	wantUpstreamStatus(t, err, http.StatusBadRequest)
}

func TestRouteTargetsPicksEnabledDefaults(t *testing.T) {
	qualities := []RequestedQuality{{ID: "hd"}, {ID: "4k", Is4K: true}}
	instances := []Instance{
		{ID: "off", Kind: "sonarr", IsDefault: true},
		{ID: "movies", Kind: "radarr", Enabled: true, IsDefault: true},
		{ID: "tv", Kind: "sonarr", Enabled: true, IsDefault: true, AnimeEnabled: true},
	}
	got := RouteTargets(Request{MediaType: MediaTypeSeries, IsAnime: true}, qualities, instances)
	if len(got) != 1 || got[0].Instance.ID != "tv" || got[0].Quality != "hd" || !got[0].IsAnime {
		t.Fatalf("series targets = %+v, want only the HD Sonarr as anime", got)
	}
	got = RouteTargets(Request{MediaType: MediaTypeMovie, IsAnime: true}, qualities, instances)
	if len(got) != 1 || got[0].Instance.ID != "movies" || got[0].IsAnime {
		t.Fatalf("movie targets = %+v, want only the HD Radarr", got)
	}
}

func TestResolveInstanceAppliesAnimeOverrides(t *testing.T) {
	hd, anime := 3, 9
	base := Instance{
		Kind: "sonarr", RootFolder: "/tv", QualityProfileID: &hd, Options: map[string]any{"series_type": "standard"},
		AnimeRootFolder: "/anime", AnimeQualityProfileID: &anime, AnimeTags: []int{5},
	}
	if got := ResolveInstance(PlannedTarget{Instance: base}); got.RootFolder != "/tv" || *got.QualityProfileID != hd || got.Options["series_type"] != "standard" {
		t.Errorf("regular target = %+v", got)
	}
	got := ResolveInstance(PlannedTarget{Instance: base, IsAnime: true})
	if got.RootFolder != "/anime" || *got.QualityProfileID != anime || len(got.Tags) != 1 || got.Tags[0] != 5 || got.Options["series_type"] != "anime" {
		t.Errorf("anime target = %+v", got)
	}
	if base.Options["series_type"] != "standard" {
		t.Error("the configured instance's options were changed")
	}
	if got := ResolveInstance(PlannedTarget{Instance: Instance{Kind: "radarr", RootFolder: "/movies"}, IsAnime: true}); got.RootFolder != "/movies" || got.Options == nil {
		t.Errorf("target without overrides = %+v", got)
	}
}

func TestOptionReaders(t *testing.T) {
	options := map[string]any{"bool": true, "text": "false", "word": "maybe", "name": " HD ", "blank": " ", "number": 4}
	if !BoolOption(options, "bool", false) || BoolOption(options, "text", true) || !BoolOption(options, "word", true) || !BoolOption(options, "missing", true) {
		t.Error("BoolOption misread a value")
	}
	if StringOption(options, "name", "x") != "HD" || StringOption(options, "blank", "x") != "x" || StringOption(options, "number", "x") != "x" {
		t.Error("StringOption misread a value")
	}
	if IntOption(options, "number", 0) != 4 || IntOption(options, "word", 7) != 7 {
		t.Error("IntOption misread a value")
	}
	if !IsSeriesMonitorPolicy("pilot") || IsSeriesMonitorPolicy("none") {
		t.Error("IsSeriesMonitorPolicy misread a policy")
	}
	for want, in := range map[string][2]string{"a/b": {"a", "b"}, "a": {"a", ""}, "b": {"", "b"}, "unknown": {"", ""}} {
		if got := joinStatus(in[0], in[1]); got != want {
			t.Errorf("joinStatus(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}
