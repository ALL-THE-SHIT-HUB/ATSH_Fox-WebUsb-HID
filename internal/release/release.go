// Package release checks the official GitHub repository for stable releases.
package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/appversion"
	"github.com/egoist/mygo/netproxy"
)

const repository = "ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID"
const latest = "https://api.github.com/repos/" + repository + "/releases/latest"

// Result identifies the latest stable release. Version is empty if none is
// published; URL is set only if that release is newer than this program.
type Result struct {
	Version, URL string
}

var client = &http.Client{
	Transport: netproxy.Transport(),
	Timeout:   8 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func Check(ctx context.Context) (Result, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latest, nil)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	return check(client, req)
}

func check(client *http.Client, req *http.Request) (Result, error) {
	response, err := client.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusNotFound:
		return Result{}, nil // No published stable release in the public repository.
	case http.StatusOK:
	default:
		return Result{}, fmt.Errorf("GitHub API: HTTP %d", response.StatusCode)
	}
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return Result{}, err
	}
	if len(body) > limit {
		return Result{}, errors.New("GitHub API response exceeds size limit")
	}
	var data struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return Result{}, err
	}
	version := strings.TrimPrefix(data.Tag, "v")
	published, valid := appversion.Parse(version)
	if !valid || data.Draft || data.Prerelease {
		return Result{}, errors.New("GitHub API did not return a stable version tag")
	}
	installed, _ := appversion.Parse(appversion.Current)
	result := Result{Version: version}
	if slices.Compare(published[:], installed[:]) > 0 {
		// A validated tag contains only ASCII digits, dots and an optional v.
		result.URL = "https://github.com/" + repository + "/releases/tag/" + data.Tag
	}
	return result, nil
}
