package dataset

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/andybalholm/brotli"
)

// Channels returns a Fetcher for the brotli-compressed datasets that
// channels.nixos.org publishes per channel.
func Channels(client *http.Client) Fetcher {
	return func(ctx context.Context, channel, kind string) (io.ReadCloser, error) {
		url := "https://channels.nixos.org/" + channel + "/" + kind + ".json.br"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("unexpected status %s", resp.Status)
		}
		return struct {
			io.Reader
			io.Closer
		}{brotli.NewReader(resp.Body), resp.Body}, nil
	}
}
