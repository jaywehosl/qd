package panel

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jaywehosl/qd/internal/update"
)

var releaseClient = &http.Client{Timeout: 20 * time.Second}

func (a *API) releases(w http.ResponseWriter, r *http.Request) {
	list, err := update.Releases(r.Context(), releaseClient)
	if err != nil {
		sendFail(w, err)
		return
	}
	sendOK(w, list)
}

func releasesFor(ctx context.Context, want string) (string, error) {
	if want == "" {
		return "", nil
	}
	list, err := update.Releases(ctx, releaseClient)
	if err != nil {
		return "", err
	}
	tags := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, r := range list {
		if !r.Signed {
			if r.Tag == want {
				return "", fmt.Errorf("%s is not signed with the update key, clients would refuse it", want)
			}
			continue
		}
		if !seen[r.Tag] {
			tags = append(tags, r.Tag)
			seen[r.Tag] = true
		}
	}
	if !seen[want] {
		return "", fmt.Errorf("no release %s on GitHub", want)
	}
	return strings.Join(tags, "\n"), nil
}
