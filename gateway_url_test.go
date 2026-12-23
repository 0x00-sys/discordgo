package discordgo

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestGatewayURLCacheSharesOneLookup(t *testing.T) {
	t.Parallel()
	cache := &gatewayURLCache{maxWait: time.Minute}
	var lookups atomic.Int32
	proceed := make(chan struct{})
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			url, err := cache.get(context.Background(), "endpoint", func() (string, error) {
				<-proceed
				return fmt.Sprintf("wss://%d/", lookups.Add(1)), nil
			})
			if err != nil || url != "wss://1/" {
				t.Errorf("get = %q, %v", url, err)
			}
		})
	}
	time.Sleep(10 * time.Millisecond)
	close(proceed)
	wg.Wait()

	get := func(endpoint, want string) {
		t.Helper()
		url, err := cache.get(context.Background(), endpoint, func() (string, error) {
			return fmt.Sprintf("wss://%d/", lookups.Add(1)), nil
		})
		if err != nil || url != want {
			t.Fatalf("get = %q, %v; want %q", url, err, want)
		}
	}
	cache.drop("wss://other/")
	get("endpoint", "wss://1/")
	cache.drop("wss://1/")
	get("endpoint", "wss://2/")
	get("endpoint", "wss://2/")
	get("changed endpoint", "wss://3/")
}

// A lookup that fails, hangs or is canceled belongs to one session. The others
// must not fail with it or wait for long.
func TestGatewayURLCacheDoesNotDependOnOtherSession(t *testing.T) {
	t.Parallel()
	ok := func() (string, error) { return "wss://own/", nil }
	for _, tc := range []struct {
		name    string
		maxWait time.Duration
		first   func(ctx context.Context) (string, error)
	}{
		{"failed", time.Minute, func(context.Context) (string, error) {
			time.Sleep(10 * time.Millisecond)
			return "", errors.New("lookup failed")
		}},
		{"hanging", 10 * time.Millisecond, func(ctx context.Context) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &gatewayURLCache{maxWait: tc.maxWait}
			ctx, cancel := context.WithCancel(context.Background())
			started, ended := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(ended)
				if _, err := cache.get(ctx, "endpoint", func() (string, error) {
					close(started)
					return tc.first(ctx)
				}); err == nil {
					t.Error("the first lookup did not report its error")
				}
			}()
			<-started

			canceled, cancelWait := context.WithCancel(context.Background())
			cancelWait()
			if _, err := cache.get(canceled, "endpoint", ok); tc.maxWait == time.Minute && !errors.Is(err, context.Canceled) {
				t.Errorf("a closed session kept waiting: %v", err)
			}
			if url, err := cache.get(context.Background(), "endpoint", ok); err != nil || url != "wss://own/" {
				t.Errorf("get = %q, %v", url, err)
			}
			cancel()
			<-ended
			if url, err := cache.get(context.Background(), "endpoint", func() (string, error) {
				return "", errors.New("the URL was not kept")
			}); err != nil || url != "wss://own/" {
				t.Errorf("get after the first lookup ended = %q, %v", url, err)
			}
		})
	}
}

// Sessions from New look the gateway up once. A session with its own client
// asks through that client, and a failed dial makes the next session ask again.
func TestOpenSharesGatewayLookup(t *testing.T) {
	var lookups, own atomic.Int32
	server := newGatewayOpenTestServer(t, []byte(`{"op":0,"s":1,"t":"READY","d":{"session_id":"1","user":{"id":"1"},"guilds":[]}}`))
	defer server.Close()
	gateway := "ws" + strings.TrimPrefix(server.URL, "http")
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Own") != "" {
			own.Add(1)
		} else {
			lookups.Add(1)
		}
		_, _ = fmt.Fprintf(w, `{"url":%q}`, gateway)
	}))
	defer api.Close()
	oldEndpoint := EndpointGateway
	EndpointGateway = api.URL
	defer func() { EndpointGateway = oldEndpoint }()

	open := func(change func(*Session)) error {
		s, err := New("Bot test")
		if err != nil {
			t.Fatal(err)
		}
		s.LogLevel = -1
		if change != nil {
			change(s)
		}
		defer func() { _ = s.Close() }()
		return s.Open()
	}
	check := func(when string, wantShared, wantOwn int32) {
		t.Helper()
		if lookups.Load() != wantShared || own.Load() != wantOwn {
			t.Fatalf("%s: %d shared and %d own lookups, want %d and %d", when, lookups.Load(), own.Load(), wantShared, wantOwn)
		}
	}

	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if err := open(nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	check("ten sessions", 1, 0)

	if err := open(func(s *Session) {
		s.Client = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			r.Header.Set("X-Own", "1")
			return http.DefaultTransport.RoundTrip(r)
		})}
	}); err != nil {
		t.Fatal(err)
	}
	check("own client", 1, 1)

	if err := open(func(s *Session) {
		s.Dialer = &websocket.Dialer{NetDialContext: (&failingDialer{}).DialContext}
	}); err == nil {
		t.Fatal("dial did not fail")
	}
	check("failed dial", 1, 1)
	if err := open(nil); err != nil {
		t.Fatal(err)
	}
	check("after failed dial", 2, 1)
}

type failingDialer struct{}

func (*failingDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("dial failed")
}
