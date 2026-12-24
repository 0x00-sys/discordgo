package discordgo

import (
	"context"
	"sync"
	"time"
)

// discordGatewayEndpoint is what EndpointGateway is unless a caller changes it.
var discordGatewayEndpoint = EndpointGateway

// sharedGatewayURL saves every session in the process its own GET /gateway.
// Discord gives all bots the same answer.
var sharedGatewayURL = &gatewayURLCache{maxWait: time.Second}

// gatewayURLCache holds the gateway URL until a dial to it fails.
type gatewayURLCache struct {
	maxWait time.Duration // how long to wait for lookups of other sessions

	mu         sync.Mutex
	url        string
	generation int           // counts changes of url, so a late answer cannot undo one
	fetching   chan struct{} // closed when the running lookup ends
}

// lookupGateway returns the gateway URL to dial. Sessions with a client of
// their own, and those that use another endpoint, always ask for it themselves.
func (s *Session) lookupGateway(ctx context.Context) (string, error) {
	fetch := func() (string, error) { return s.Gateway(WithContext(ctx)) }
	if EndpointGateway != discordGatewayEndpoint || !usesDefaultRESTClient(s.Client) {
		return fetch()
	}
	return sharedGatewayURL.get(ctx, fetch)
}

func (c *gatewayURLCache) get(ctx context.Context, fetch func() (string, error)) (string, error) {
	var timeout <-chan time.Time
	c.mu.Lock()
	for c.url == "" && c.fetching != nil {
		running := c.fetching
		c.mu.Unlock()
		if timeout == nil {
			timer := time.NewTimer(c.maxWait)
			defer timer.Stop()
			timeout = timer.C
		}
		select {
		case <-running:
			// If it failed or its session was closed, one of the waiting
			// sessions asks next.
		case <-timeout:
			// The delay can be down to that session, so ask without it.
			return c.ask(fetch)
		case <-ctx.Done():
			return "", ctx.Err()
		}
		c.mu.Lock()
	}
	if url := c.url; url != "" {
		c.mu.Unlock()
		return url, nil
	}
	done := make(chan struct{})
	c.fetching = done
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.fetching = nil
		c.mu.Unlock()
		close(done)
	}()
	return c.ask(fetch)
}

// ask looks the URL up and keeps it, unless it changed in the meantime.
func (c *gatewayURLCache) ask(fetch func() (string, error)) (string, error) {
	c.mu.Lock()
	generation := c.generation
	c.mu.Unlock()
	url, err := fetch()
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation == generation {
		c.url = url
		c.generation++
	}
	return url, nil
}

// drop forgets url after a dial to it failed.
func (c *gatewayURLCache) drop(url string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.url == url {
		c.url = ""
	}
	c.generation++ // A lookup that is still running may bring url back.
}
