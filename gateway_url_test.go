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
			url, err := cache.get(context.Background(), func() (string, error) {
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

	get := func(want string) {
		t.Helper()
		url, err := cache.get(context.Background(), func() (string, error) {
			return fmt.Sprintf("wss://%d/", lookups.Add(1)), nil
		})
		if err != nil || url != want {
			t.Fatalf("get = %q, %v; want %q", url, err, want)
		}
	}
	cache.drop("wss://other/")
	get("wss://1/")
	cache.drop("wss://1/")
	get("wss://2/")
	get("wss://2/")
}

// A lookup that fails, hangs or is canceled belongs to one session. The others
// must not fail with it or wait for long, and must not all ask at once.
func TestGatewayURLCacheDoesNotDependOnOtherSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		maxWait time.Duration
		cancel  bool
	}{
		{"canceled", time.Minute, true},
		{"hanging", 10 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &gatewayURLCache{maxWait: tc.maxWait}
			ctx, cancel := context.WithCancel(context.Background())
			started, ended := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(ended)
				if _, err := cache.get(ctx, func() (string, error) {
					close(started)
					<-ctx.Done()
					return "", ctx.Err()
				}); !errors.Is(err, context.Canceled) {
					t.Errorf("first get returned %v", err)
				}
			}()
			<-started

			closed, closeSession := context.WithCancel(context.Background())
			closeSession()
			if _, err := cache.get(closed, func() (string, error) { return "", closed.Err() }); !errors.Is(err, context.Canceled) {
				t.Errorf("a closed session kept waiting: %v", err)
			}
			var lookups atomic.Int32
			var wg sync.WaitGroup
			for range 20 {
				wg.Go(func() {
					url, err := cache.get(context.Background(), func() (string, error) {
						lookups.Add(1)
						return "wss://own/", nil
					})
					if err != nil || url != "wss://own/" {
						t.Errorf("get = %q, %v", url, err)
					}
				})
			}
			if tc.cancel {
				time.Sleep(10 * time.Millisecond)
				cancel()
			}
			wg.Wait()
			if n := lookups.Load(); tc.cancel && n != 1 {
				t.Errorf("%d sessions asked after the first one was closed, want 1", n)
			}
			cancel()
			<-ended
		})
	}
}

// An answer that arrives late must not replace a newer one, or bring back a URL
// that a dial already found dead.
func TestGatewayURLCacheIgnoresLateAnswers(t *testing.T) {
	t.Parallel()
	cache := &gatewayURLCache{maxWait: time.Millisecond}
	answer, ended := make(chan struct{}), make(chan struct{})
	started := make(chan struct{})
	go func() {
		defer close(ended)
		if url, err := cache.get(context.Background(), func() (string, error) {
			close(started)
			<-answer
			return "wss://old/", nil
		}); err != nil || url != "wss://old/" {
			t.Errorf("slow get = %q, %v", url, err)
		}
	}()
	<-started
	if url, err := cache.get(context.Background(), func() (string, error) { return "wss://new/", nil }); err != nil || url != "wss://new/" {
		t.Fatalf("get = %q, %v", url, err)
	}
	cache.drop("wss://new/")
	close(answer)
	<-ended
	if cache.url != "" {
		t.Fatalf("a late answer was kept: %q", cache.url)
	}
}

// Sessions from New look the gateway up once. A session with its own client
// asks through that client, and a failed dial makes the next session ask again.
func TestOpenSharesGatewayLookup(t *testing.T) {
	var lookups, own atomic.Int32
	var seen sync.Map // authorization headers
	server := newGatewayOpenTestServer(t, []byte(`{"op":0,"s":1,"t":"READY","d":{"session_id":"1","user":{"id":"1"},"guilds":[]}}`))
	defer server.Close()
	gateway := "ws" + strings.TrimPrefix(server.URL, "http")
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Own") != "" {
			own.Add(1)
		} else {
			lookups.Add(1)
		}
		seen.Store(r.Header.Get("Authorization"), true)
		_, _ = fmt.Fprintf(w, `{"url":%q}`, gateway)
	}))
	defer api.Close()
	oldEndpoint, oldDefault := EndpointGateway, discordGatewayEndpoint
	EndpointGateway, discordGatewayEndpoint = api.URL, api.URL
	defer func() { EndpointGateway, discordGatewayEndpoint = oldEndpoint, oldDefault }()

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

	// Another endpoint may answer every bot differently.
	EndpointGateway = api.URL + "/own"
	for _, token := range []string{"Bot a", "Bot b"} {
		if err := open(func(s *Session) { s.Token = token }); err != nil {
			t.Fatal(err)
		}
		if _, ok := seen.Load(token); !ok {
			t.Errorf("%q did not ask the changed endpoint", token)
		}
	}
	check("changed endpoint", 4, 1)
}

type failingDialer struct{}

func (*failingDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("dial failed")
}
