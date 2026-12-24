package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The address asked is a documentation one that only the selected server can reach, so an
// icon proves the request went through it, whatever the routing mode says.
func TestSiteIconGoesOnlyThroughTheSelectedServer(t *testing.T) {
	var asked atomic.Int32
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		switch r.URL.Query().Get("domain") {
		case "github.com":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("icon"))
		case "page.com":
			w.Header().Set("Content-Type", "text/html")
		case "huge.com":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(make([]byte, maxSiteIcon+1))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer google.Close()
	old := siteIconURL
	siteIconURL = "http://192.0.2.1/s2/favicons"
	t.Cleanup(func() { siteIconURL = old })

	ctx := context.Background()
	s := newTestServer(t)
	s.state.Settings.Fallback = store.FallbackDirect
	icon := func(site string) (string, codes.Code) {
		res, err := s.GetSiteIcon(ctx, &pb.GetSiteIconRequest{Site: site})
		return string(res.GetImage()), status.Code(err)
	}
	if _, code := icon("github.com"); code != codes.FailedPrecondition || asked.Load() != 0 {
		t.Fatalf("without a server: %v", code)
	}
	out := fmt.Sprintf(`{"protocol":"freedom","settings":{"redirect":%q}}`, strings.TrimPrefix(google.URL, "http://"))
	if err := s.subs.SetActive(subs.Active{SubscriptionID: "a", ConfigID: "b", Outbound: []byte(out)}); err != nil {
		t.Fatal(err)
	}
	on(t, s)
	if image, code := icon("github.com"); image != "icon" || code != codes.OK {
		t.Fatalf("icon = %q, %v", image, code)
	}
	for site, want := range map[string]codes.Code{
		"none.com": codes.NotFound, "page.com": codes.NotFound, "huge.com": codes.NotFound,
		"": codes.InvalidArgument, "a b.com": codes.InvalidArgument, "x.com&sz=1": codes.InvalidArgument, "localhost": codes.InvalidArgument,
	} {
		if _, code := icon(site); code != want {
			t.Errorf("%q = %v, want %v", site, code, want)
		}
	}
}
