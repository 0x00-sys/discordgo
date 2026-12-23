package discordgo

import (
	"context"
	"sync"
	"time"
)

// sharedGatewayURL saves every session in the process its own GET /gateway,
// which has the same answer for all bots.
var sharedGatewayURL = &gatewayURLCache{maxWait: time.Second}

// gatewayURLCache holds the gateway URL that endpoint answered with until a
// dial to it fails.
type gatewayURLCache struct {
	maxWait time.Duration // how long to wait for the lookup of another session

	mu       sync.Mutex
	endpoint string
	url      string
	fetching chan struct{} // closed when the running lookup ends
}

// lookupGateway returns the gateway URL to dial. Sessions with a client of
// their own always ask for it themselves.
func (s *Session) lookupGateway(ctx context.Context) (string, error) {
	fetch := func() (string, error) { return s.Gateway(WithContext(ctx)) }
	if !usesDefaultRESTClient(s.Client) {
		return fetch()
	}
	return sharedGatewayURL.get(ctx, EndpointGateway, fetch)
}

func (c *gatewayURLCache) get(ctx context.Context, endpoint string, fetch func() (string, error)) (string, error) {
	c.mu.Lock()
	if c.endpoint != endpoint {
		c.endpoint, c.url, c.fetching = endpoint, "", nil
	}
	if c.url != "" {
		defer c.mu.Unlock()
		return c.url, nil
	}
	running := c.fetching
	if running == nil {
		done := make(chan struct{})
		c.fetching = done
		defer func() {
			c.mu.Lock()
			if c.fetching == done {
				c.fetching = nil
			}
			c.mu.Unlock()
			close(done)
		}()
	}
	c.mu.Unlock()

	if running != nil {
		timer := time.NewTimer(c.maxWait)
		defer timer.Stop()
		select {
		case <-running:
		case <-timer.C:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		c.mu.Lock()
		url := c.url
		if c.endpoint != endpoint {
			url = ""
		}
		c.mu.Unlock()
		if url != "" {
			return url, nil
		}
		// The other lookup failed or is slow. That can be down to its
		// session, so ask without holding up anyone else.
	}

	url, err := fetch()
	if err == nil {
		c.mu.Lock()
		if c.endpoint == endpoint {
			c.url = url
		}
		c.mu.Unlock()
	}
	return url, err
}

// drop forgets url after a dial to it failed.
func (c *gatewayURLCache) drop(url string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.url == url {
		c.url = ""
	}
}
