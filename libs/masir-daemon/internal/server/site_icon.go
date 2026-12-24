package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const maxSiteIcon = 256 << 10

var (
	siteIconURL = "https://www.google.com/s2/favicons"
	siteName    = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9-]{2,63}$`)
)

// GetSiteIcon asks Google for a website's icon. Only through the selected server: the
// sites of a person's rules must not be tied to their own address.
func (s *Server) GetSiteIcon(ctx context.Context, req *pb.GetSiteIconRequest) (*pb.GetSiteIconResponse, error) {
	if len(req.Site) > 253 || !siteName.MatchString(req.Site) {
		return nil, status.Error(codes.InvalidArgument, "not a website's name")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, siteIconURL+"?sz=64&domain="+url.QueryEscape(req.Site), nil)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{DialContext: xray.Selected{Core: s.xray}.Dial, DisableKeepAlives: true}
	res, err := (&http.Client{Transport: transport}).Do(r)
	if errors.Is(err, xray.ErrNoSelection) {
		return nil, status.Error(codes.FailedPrecondition, "no server is connected")
	}
	if err != nil {
		return nil, status.Error(codes.Unavailable, "couldn't fetch the icon")
	}
	defer res.Body.Close()
	image, err := io.ReadAll(io.LimitReader(res.Body, maxSiteIcon+1))
	if err != nil {
		return nil, status.Error(codes.Unavailable, "couldn't fetch the icon")
	}
	if res.StatusCode != http.StatusOK || len(image) > maxSiteIcon || !strings.HasPrefix(res.Header.Get("Content-Type"), "image/") {
		return nil, status.Error(codes.NotFound, "the site has no icon")
	}
	return &pb.GetSiteIconResponse{Image: image}, nil
}
