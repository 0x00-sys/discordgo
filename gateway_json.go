package discordgo

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math/bits"
)

// The functions in this file find values in a gateway payload without
// decoding all of it. encoding/json stays the reference: they report failure
// for malformed input and for valid input it could read differently, such as
// escaped, differently cased or repeated keys, and the caller falls back.

// maxScannedJSONDepth bounds recursion in skipJSONValue.
const maxScannedJSONDepth = 64

func skipJSONSpace(data []byte, i int) int {
	for i < len(data) && (data[i] == ' ' || data[i] == '\n' || data[i] == '\r' || data[i] == '\t') {
		i++
	}
	return i
}

// skipJSONString returns the index after the string that opens at data[i], or
// -1 when it is malformed.
func skipJSONString(data []byte, i int) int {
	const ones, highs = 0x0101010101010101, 0x8080808080808080
	i++
	for {
		// Find the first quote, backslash or control character. A borrow can
		// only mark bytes after a real match, so the lowest mark is exact.
		for i+8 <= len(data) {
			v := binary.LittleEndian.Uint64(data[i:])
			quote, slash := v^(ones*'"'), v^(ones*'\\')
			found := ((v-ones*' ')&^v | (quote-ones)&^quote | (slash-ones)&^slash) & highs
			if found != 0 {
				i += bits.TrailingZeros64(found) / 8
				break
			}
			i += 8
		}
		for i < len(data) && data[i] >= ' ' && data[i] != '"' && data[i] != '\\' {
			i++
		}
		if i >= len(data) || data[i] < ' ' {
			return -1
		}
		if data[i] == '"' {
			return i + 1
		}
		if i+1 >= len(data) {
			return -1
		}
		switch data[i+1] {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			i += 2
		case 'u':
			if i+6 > len(data) {
				return -1
			}
			for _, c := range data[i+2 : i+6] {
				if (c < '0' || c > '9') && (c|0x20 < 'a' || c|0x20 > 'f') {
					return -1
				}
			}
			i += 6
		default:
			return -1
		}
	}
}

func skipJSONDigits(data []byte, i int) int {
	for i < len(data) && data[i] >= '0' && data[i] <= '9' {
		i++
	}
	return i
}

// skipJSONNumber returns the index after the number that starts at data[i],
// or -1 when it is malformed.
func skipJSONNumber(data []byte, i int) int {
	if data[i] == '-' {
		i++
	}
	end := skipJSONDigits(data, i)
	if end == i || (data[i] == '0' && end != i+1) {
		return -1
	}
	if end < len(data) && data[end] == '.' {
		i = end + 1
		if end = skipJSONDigits(data, i); end == i {
			return -1
		}
	}
	if end < len(data) && data[end]|0x20 == 'e' {
		i = end + 1
		if i < len(data) && (data[i] == '+' || data[i] == '-') {
			i++
		}
		if end = skipJSONDigits(data, i); end == i {
			return -1
		}
	}
	return end
}

// skipJSONValue returns the index after the value that starts at data[i], or
// -1 when it is malformed or nested too deeply. i must not point at space.
func skipJSONValue(data []byte, i, depth int) int {
	if i >= len(data) {
		return -1
	}
	switch c := data[i]; c {
	case '"':
		return skipJSONString(data, i)
	case '{', '[':
		if depth == 0 {
			return -1
		}
		end := c + 2 // The closing brackets follow two after the opening ones.
		i = skipJSONSpace(data, i+1)
		if i < len(data) && data[i] == end {
			return i + 1
		}
		for {
			if c == '{' {
				if i >= len(data) || data[i] != '"' {
					return -1
				}
				if i = skipJSONString(data, i); i < 0 {
					return -1
				}
				i = skipJSONSpace(data, i)
				if i >= len(data) || data[i] != ':' {
					return -1
				}
				i = skipJSONSpace(data, i+1)
			}
			if i = skipJSONValue(data, i, depth-1); i < 0 {
				return -1
			}
			i = skipJSONSpace(data, i)
			if i >= len(data) {
				return -1
			}
			if data[i] == end {
				return i + 1
			}
			if data[i] != ',' {
				return -1
			}
			i = skipJSONSpace(data, i+1)
		}
	case 't':
		return skipJSONLiteral(data, i, "true")
	case 'f':
		return skipJSONLiteral(data, i, "false")
	case 'n':
		return skipJSONLiteral(data, i, "null")
	}
	return skipJSONNumber(data, i)
}

func skipJSONLiteral(data []byte, i int, literal string) int {
	if len(data)-i < len(literal) || string(data[i:i+len(literal)]) != literal {
		return -1
	}
	return i + len(literal)
}

// jsonFields walks the top level fields of one JSON object.
type jsonFields struct {
	key   []byte // key without its quotes
	value []byte

	data []byte
	next int
	done bool // the whole input was read and is valid
}

// scan reads the next field. It returns false at the end of the object, with
// done set, and on input the caller must leave to encoding/json.
func (f *jsonFields) scan() bool {
	i := skipJSONSpace(f.data, f.next)
	if f.next == 0 {
		if i >= len(f.data) || f.data[i] != '{' {
			return false
		}
		i = skipJSONSpace(f.data, i+1)
		if i < len(f.data) && f.data[i] == '}' {
			return f.finish(i)
		}
	} else {
		if i >= len(f.data) {
			return false
		}
		if f.data[i] == '}' {
			return f.finish(i)
		}
		if f.data[i] != ',' {
			return false
		}
		i = skipJSONSpace(f.data, i+1)
	}
	if i >= len(f.data) || f.data[i] != '"' {
		return false
	}
	i++
	start := i
	for i < len(f.data) && f.data[i] != '"' {
		// An escape or a non-ASCII letter can still match a field name.
		if c := f.data[i]; c < ' ' || c == '\\' || c >= 0x80 {
			return false
		}
		i++
	}
	f.key = f.data[start:min(i, len(f.data))]
	i = skipJSONSpace(f.data, i+1)
	if i >= len(f.data) || f.data[i] != ':' {
		return false
	}
	i = skipJSONSpace(f.data, i+1)
	end := skipJSONValue(f.data, i, maxScannedJSONDepth)
	if end < 0 {
		return false
	}
	f.value, f.next = f.data[i:end], end
	return true
}

func (f *jsonFields) finish(i int) bool {
	f.done = skipJSONSpace(f.data, i+1) == len(f.data)
	return false
}

// find reads data and stores the value of each name. ok is false when a name
// repeats or differs only by case, and when data is not a valid object.
func (f *jsonFields) find(names []string, values [][]byte) (ok bool) {
	for f.scan() {
		for i, name := range names {
			if len(f.key) != len(name) || !bytes.EqualFold(f.key, []byte(name)) {
				continue
			}
			if values[i] != nil || string(f.key) != name {
				return false
			}
			values[i] = f.value
			break
		}
	}
	return f.done
}

// jsonObjectFields returns the fields of a JSON object. The values may share
// memory with data.
func jsonObjectFields(data []byte) (map[string]json.RawMessage, error) {
	fields := make(map[string]json.RawMessage)
	f := jsonFields{data: data}
	for f.scan() {
		fields[string(f.key)] = f.value
	}
	if f.done {
		return fields, nil
	}
	fields = nil
	err := json.Unmarshal(data, &fields)
	return fields, err
}

// plainJSONString returns the text of a string value that needs no decoding.
func plainJSONString(value []byte) ([]byte, bool) {
	if len(value) < 2 || value[0] != '"' {
		return nil, false
	}
	value = value[1 : len(value)-1]
	for _, c := range value {
		if c == '\\' || c >= 0x80 {
			return nil, false
		}
	}
	return value, true
}

// smallJSONInt returns an integer value of up to 18 digits. null is 0, which
// is what it leaves in a new struct.
func smallJSONInt(value []byte) (n int64, ok bool) {
	if string(value) == "null" {
		return 0, true
	}
	digits := bytes.TrimPrefix(value, []byte("-"))
	if len(digits) == 0 || len(digits) > 18 {
		return 0, false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	if len(digits) != len(value) {
		n = -n
	}
	return n, true
}

// parseGatewayEvent decodes the envelope of one gateway payload. RawData may
// share memory with message.
func parseGatewayEvent(message []byte) (*Event, error) {
	if e := scanGatewayEvent(message); e != nil {
		return e, nil
	}
	var e *Event
	err := json.Unmarshal(message, &e)
	return e, err
}

// scanGatewayEvent checks and splits a payload in one pass. It returns nil
// when encoding/json has to decide.
func scanGatewayEvent(message []byte) *Event {
	var values [4][]byte
	fields := jsonFields{data: message}
	for fields.scan() {
		var i int
		switch string(fields.key) {
		case "op":
			i = 0
		case "s":
			i = 1
		case "t":
			i = 2
		case "d":
			i = 3
		default:
			return nil
		}
		if values[i] != nil {
			return nil
		}
		values[i] = fields.value
	}
	if !fields.done {
		return nil
	}

	e := &Event{RawData: values[3]}
	var ok bool
	if values[0] != nil {
		var op int64
		if op, ok = smallJSONInt(values[0]); !ok || int64(int(op)) != op {
			return nil
		}
		e.Operation = int(op)
	}
	if values[1] != nil {
		if e.Sequence, ok = smallJSONInt(values[1]); !ok {
			return nil
		}
	}
	if values[2] != nil && string(values[2]) != "null" {
		var t []byte
		if t, ok = plainJSONString(values[2]); !ok {
			return nil
		}
		if provider, known := registeredInterfaceProviders[string(t)]; known {
			e.Type = provider.Type()
		} else {
			e.Type = string(t)
		}
	}
	return e
}

// unmarshalGatewayStruct decodes data, which is known to be one valid JSON
// value, into v like json.Unmarshal does.
func unmarshalGatewayStruct(data []byte, v interface{}) error {
	if u, ok := v.(json.Unmarshaler); ok {
		return u.UnmarshalJSON(data)
	}
	return json.Unmarshal(data, v)
}

// unmarshalNullable is json.Unmarshal(data, p) for one valid JSON value and a
// type with its own UnmarshalJSON. It saves the scans that find the value's end.
func unmarshalNullable[T any, P interface {
	*T
	json.Unmarshaler
}](data []byte, p *P) error {
	if string(bytes.TrimSpace(data)) == "null" {
		*p = nil
		return nil
	}
	if *p == nil {
		*p = new(T)
	}
	return (*p).UnmarshalJSON(data)
}

// scanMessageIDs reads what State needs from a message it does not keep. It
// returns nil when the message needs a full decode.
func scanMessageIDs(data []byte) *Message {
	var values [3][]byte
	fields := jsonFields{data: data}
	if !fields.find([]string{"id", "channel_id", "guild_id"}, values[:]) {
		return nil
	}
	id, ok := plainJSONString(values[0])
	channelID, channelOK := plainJSONString(values[1])
	if !ok || !channelOK {
		return nil
	}
	m := &Message{ID: string(id), ChannelID: string(channelID)}
	if values[2] != nil {
		guildID, ok := plainJSONString(values[2])
		if !ok {
			return nil
		}
		m.GuildID = string(guildID)
	}
	return m
}

// scanPresenceUpdate decodes the usual form of a presence update, the most
// frequent event of a bot with the presence intent. It reports false when
// encoding/json has to decode p instead.
func scanPresenceUpdate(data []byte, p *PresenceUpdate) bool {
	var values [6][]byte
	fields := jsonFields{data: data}
	if !fields.find([]string{"user", "status", "activities", "client_status", "guild_id", "since"}, values[:]) {
		return false
	}
	user, status, activities, clientStatus, guildID, since := values[0], values[1], values[2], values[3], values[4], values[5]

	var decoded PresenceUpdate
	if !scanStatus(status, &decoded.Status) || (since != nil && string(since) != "null") {
		return false
	}
	if guildID != nil {
		id, ok := plainJSONString(guildID)
		if !ok {
			return false
		}
		decoded.GuildID = string(id)
	}
	if clientStatus != nil {
		var platforms [3][]byte
		fields = jsonFields{data: clientStatus}
		if !fields.find([]string{"desktop", "mobile", "web"}, platforms[:]) ||
			!scanStatus(platforms[0], &decoded.ClientStatus.Desktop) ||
			!scanStatus(platforms[1], &decoded.ClientStatus.Mobile) ||
			!scanStatus(platforms[2], &decoded.ClientStatus.Web) {
			return false
		}
	}
	if user != nil {
		var known [2][]byte
		fields = jsonFields{data: user}
		if !fields.find([]string{"avatar", "global_name"}, known[:]) || json.Unmarshal(user, &decoded.User) != nil {
			return false
		}
		decoded.avatarPresent, decoded.globalNamePresent = known[0] != nil, known[1] != nil
	}
	if activities != nil && !scanActivities(activities, &decoded.Activities) {
		return false
	}
	*p = decoded
	return true
}

// scanStatus stores a status. Most are one of the constants and need no copy.
func scanStatus(value []byte, status *Status) bool {
	if value == nil {
		return true
	}
	text, ok := plainJSONString(value)
	switch Status(text) {
	case StatusOnline:
		*status = StatusOnline
	case StatusIdle:
		*status = StatusIdle
	case StatusDoNotDisturb:
		*status = StatusDoNotDisturb
	case StatusOffline:
		*status = StatusOffline
	default:
		*status = Status(text)
	}
	return ok
}

func scanActivities(data []byte, activities *[]*Activity) bool {
	if data[0] != '[' {
		return false
	}
	*activities = []*Activity{}
	i := skipJSONSpace(data, 1)
	for data[i] != ']' {
		end := skipJSONValue(data, i, maxScannedJSONDepth)
		if end < 0 || data[i] != '{' {
			return false
		}
		activity := new(Activity)
		if activity.UnmarshalJSON(data[i:end]) != nil {
			return false
		}
		*activities = append(*activities, activity)
		if i = skipJSONSpace(data, end); data[i] == ',' {
			i = skipJSONSpace(data, i+1)
		}
	}
	return true
}
