package discordgo

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

var gatewayJSONSeeds = []string{
	`{"t":"MESSAGE_CREATE","s":42,"op":0,"d":{"id":"1","channel_id":"2","guild_id":"3","embeds":[{"id":"9"}]}}`,
	` { "op" : 10 , "d" : { "heartbeat_interval" : 41250 } , "s" : null , "t" : null } `,
	`{"op":11,"d":null}`, `{"op":9,"d":false}`, `{"op":1.0}`, `{"op":-0,"s":-7}`, `{"op":1e2}`, `{"op":01}`,
	`{"s":999999999999999999}`, `{"s":9223372036854775807}`, `{"s":99999999999999999999}`, `{"op":"0"}`,
	`{"OP":1,"T":"X"}`, `{"op":1,"op":2}`, `{"op":1,"op":null}`, `{"\u006fp":7}`, "{\"\u017f\":5}", "{\"s\":1,\"\u017f\":5}",
	`{"t":"\u0041"}`, "{\"t\":\"\xff\"}", "{\"t\":\"é\"}", `{"t":5}`, `{"d":[1,{"a":[]},"\"]}"]}`, `{"d":{"a":1,}}`,
	`{}`, `[]`, `null`, `5`, ``, ` `, `{`, `{"op"`, `{"op":`, `{"op":1`, `{"op":1,`, `{"op":1}x`, `{"op":1} {}`, `{"op":1,}`,
	`"a\u12G4"`, `"\u12"`, `"\x"`, `"a` + "\n" + `b"`, `"tab	in"`, `"12345678\\"`, `"1234567\"`, `"1234567\"8"`, `-`, `-01`, `1.`, `1.e1`, `1e`, `1E+5`, `tru`, `nulll`,
	`{"id":"1","channel_id":"2","ID":"3"}`, `{"id":"1","channel_id":null}`, `{"id":1,"channel_id":"2"}`, `{"id":"\u0031","channel_id":"2"}`,
	`{"id":"1","channel_id":"2","guild_id":null}`, `{"id":"1","channel_id":"2","content":"a\\\"\u00e9","timestamp":"2026-07-21T00:00:00Z"}`,
	`{"user":{"id":"1","avatar":null},"status":"online","guild_id":"5","client_status":{"desktop":"idle","web":"x"},"activities":[{"name":"n","type":0,"created_at":1700000000123,"application_id":7,"timestamps":{"start":1.5,"end":2},"buttons":["a"],"party":{"size":[1,2]}},{"name":"m"}]}`,
	`{"user":null,"status":null,"activities":null,"client_status":null,"guild_id":null,"since":null}`, `{"user":{},"activities":[],"client_status":{}}`,
	`{"user":{"id":"1","username":5},"status":"dnd"}`, `{"activities":[null,{"name":"x"}]}`, `{"activities":[{"created_at":"x"}],"status":"idle"}`,
	`{"activities":{}}`, `{"activities":"x"}`, `{"client_status":[]}`, `{"user":[]}`, `{"since":5,"status":"offline"}`, `{"status":"\u006f"}`, `{"activities": [ {} , {} ] }`,
}

// fuzzGatewayJSON runs check on the seeds in every test run and on generated
// input with go test -fuzz.
func fuzzGatewayJSON(f *testing.F, check func(t *testing.T, data []byte)) {
	for _, seed := range gatewayJSONSeeds {
		f.Add([]byte(seed))
		f.Add([]byte(`{"op":0,"s":1,"t":"X","d":` + seed + `}`))
	}
	f.Fuzz(check)
}

func FuzzSkipJSONValue(f *testing.F) {
	fuzzGatewayJSON(f, func(t *testing.T, data []byte) {
		end := skipJSONValue(data, skipJSONSpace(data, 0), maxScannedJSONDepth)
		valid := end >= 0 && skipJSONSpace(data, end) == len(data)
		if want := json.Valid(data); valid != want && (valid || strings.Count(string(data), "[")+strings.Count(string(data), "{") <= maxScannedJSONDepth) {
			t.Fatalf("%q: valid = %t, encoding/json says %t", data, valid, want)
		}
	})
}

func FuzzScanGatewayEvent(f *testing.F) {
	fuzzGatewayJSON(f, func(t *testing.T, data []byte) {
		got := scanGatewayEvent(data)
		if got == nil {
			return // encoding/json decides.
		}
		var want *Event
		if err := json.Unmarshal(data, &want); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%q:\ngot  %+v\nwant %+v, %v", data, got, want, err)
		}
	})
}

func FuzzJSONObjectFields(f *testing.F) {
	fuzzGatewayJSON(f, func(t *testing.T, data []byte) {
		got, err := jsonObjectFields(data)
		var want map[string]json.RawMessage
		if wantErr := json.Unmarshal(data, &want); (err != nil) != (wantErr != nil) || err == nil && !reflect.DeepEqual(got, want) {
			t.Fatalf("%q:\ngot  %q, %v\nwant %q, %v", data, got, err, want, wantErr)
		}
	})
}

func FuzzScanMessageIDs(f *testing.F) {
	fuzzGatewayJSON(f, func(t *testing.T, data []byte) {
		got := scanMessageIDs(data)
		if got == nil {
			return
		}
		var want struct {
			ID        string `json:"id"`
			ChannelID string `json:"channel_id"`
			GuildID   string `json:"guild_id"`
		}
		if err := json.Unmarshal(data, &want); err != nil || got.ID != want.ID || got.ChannelID != want.ChannelID || got.GuildID != want.GuildID {
			t.Fatalf("%q: got %q %q %q, want %+v, %v", data, got.ID, got.ChannelID, got.GuildID, want, err)
		}
	})
}

func FuzzScanPresenceUpdate(f *testing.F) {
	fuzzGatewayJSON(f, func(t *testing.T, data []byte) {
		var got PresenceUpdate
		if !scanPresenceUpdate(data, &got) {
			return
		}
		want, err := presenceUpdateTwoPass(data)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%q:\ngot  %+v\nwant %+v, %v", data, got, want, err)
		}
	})
}

// The payloads Discord sends must take the short way, or the scanners only add
// work.
func TestGatewayScannersReadUsualPayloads(t *testing.T) {
	for _, tc := range unconsumedDispatchPayloads {
		e := scanGatewayEvent([]byte(`{"t":"` + tc.typ + `","s":42,"op":0,"d":` + tc.payload + `}`))
		if e == nil || e.Type != tc.typ || e.Sequence != 42 || string(e.RawData) != tc.payload {
			t.Fatalf("%s was left to encoding/json: %+v", tc.name, e)
		}
		if tc.typ == messageCreateEventType && scanMessageIDs(e.RawData) == nil {
			t.Error("message was left to encoding/json")
		}
		if tc.typ == presenceUpdateEventType && !scanPresenceUpdate(e.RawData, new(PresenceUpdate)) {
			t.Error("presence was left to encoding/json")
		}
	}
	if e := scanGatewayEvent([]byte(`{"t":null,"s":null,"op":10,"d":{"heartbeat_interval":41250,"_trace":["[\"gateway\"]"]}}`)); e == nil || e.Operation != 10 {
		t.Fatalf("hello was left to encoding/json: %+v", e)
	}
}

// Activities are decoded into a pooled struct. Neither the previous activity
// nor one decoded at the same time may show up in another.
func TestActivityDecodeDoesNotKeepOldFields(t *testing.T) {
	t.Parallel()
	full := []byte(`{"name":"a","type":1,"url":"u","created_at":1700000000123,"application_id":"5","status_display_type":1,"state":"s","details":"d","timestamps":{"start":1,"end":2},"emoji":{"name":"e"},"party":{"id":"p","size":[1,2]},"assets":{"large_text":"l"},"secrets":{"join":"j"},"instance":true,"flags":3,"buttons":["b"]}`)
	decode := func(data []byte) *Activity {
		a := new(Activity)
		if err := json.Unmarshal(data, a); err != nil {
			t.Error(err)
		}
		return a
	}
	want := decode(full)
	if want.Name != "a" || !want.CreatedAt.Equal(time.UnixMilli(1700000000123)) || want.ApplicationID != "5" ||
		want.Timestamps != (TimeStamps{EndTimestamp: 2, StartTimestamp: 1}) || len(want.Party.Size) != 2 || len(want.Buttons) != 1 {
		t.Fatalf("decoded activity = %+v", want)
	}
	empty := &Activity{CreatedAt: time.Unix(0, 0)}
	done := make(chan struct{})
	for range 4 {
		go func() {
			defer func() { done <- struct{}{} }()
			for range 500 {
				held := decode(full)
				if got := decode([]byte(`{}`)); !reflect.DeepEqual(got, empty) {
					t.Errorf("empty activity = %+v", got)
					return
				}
				if new(Activity).UnmarshalJSON([]byte(`{"name":"left over","type":"bad"}`)) == nil {
					t.Error("bad activity decoded without an error")
				}
				if !reflect.DeepEqual(held, want) {
					t.Errorf("held activity changed to %+v", held)
					return
				}
			}
		}()
	}
	for range 4 {
		<-done
	}
}
