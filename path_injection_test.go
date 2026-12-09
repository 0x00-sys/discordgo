package discordgo

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// minimalValidPNG is a 1x1 transparent PNG so image-decoding REST methods
// (UserAvatar, UserAvatarDecode, GuildIcon, GuildSplash) succeed end-to-end.
var minimalValidPNG = func() []byte {
	const raw = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="
	b, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		panic(err)
	}
	return b
}()

type hostilePayload struct {
	name  string
	value string
}

var pathInjectionPayloads = []hostilePayload{
	{name: "dotdot_slash", value: "../channels/999"},
	{name: "dotdot_pct2f", value: "..%2fchannels%2f999"},
	{name: "pct2e2e_slash", value: "%2e%2e/channels/999"},
	{name: "pct2e2e_pct2f", value: "%2e%2e%2fchannels%2f999"},
	{name: "bare_dotdot", value: ".."},
	{name: "bare_dot", value: "."},
	{name: "slash", value: "123/channels/999"},
	{name: "backslash", value: `123\..\channels\999`},
	{name: "query", value: "123?admin=true&limit=1"},
	{name: "fragment", value: "123#fragment"},
	{name: "pct00", value: "123%00456"},
	{name: "raw_nul", value: "123\x00456"},
	{name: "crlf", value: "123\r\nX-Injected: 1"},
	{name: "unicode_fullwidth_dot_slash", value: "\uFF0E\uFF0E/channels/999"},
	{name: "unicode_dot_leader_slash", value: "\u2024\u2024/channels/999"},
	{name: "unicode_small_dot_slash", value: "\uFE52\uFE52/channels/999"},
	{name: "unicode_fullwidth_dotdot", value: "\uFF0E\uFF0E"},
	{name: "unicode_fullwidth_slash", value: "123\uFF0Fchannels"},
	{name: "empty", value: ""},
	{name: "len_10k", value: strings.Repeat("a", 10000)},
}

// allEndpointFuncs maps every exported Endpoint* function variable (including
// function aliases) in endpoints.go so reflection can invoke all of them.
// TestEndpointFuncsCoverage parses endpoints.go with go/ast to ensure no
// exported Endpoint* function is ever omitted.
func allEndpointFuncs() map[string]any {
	return map[string]any{
		"EndpointApplication":                         EndpointApplication,
		"EndpointApplicationActivityInstance":         EndpointApplicationActivityInstance,
		"EndpointApplicationAttachment":               EndpointApplicationAttachment,
		"EndpointApplicationCommandPermissions":       EndpointApplicationCommandPermissions,
		"EndpointApplicationCommandsGuildPermissions": EndpointApplicationCommandsGuildPermissions,
		"EndpointApplicationEmoji":                    EndpointApplicationEmoji,
		"EndpointApplicationEmojis":                   EndpointApplicationEmojis,
		"EndpointApplicationGlobalCommand":            EndpointApplicationGlobalCommand,
		"EndpointApplicationGlobalCommands":           EndpointApplicationGlobalCommands,
		"EndpointApplicationGuildCommand":             EndpointApplicationGuildCommand,
		"EndpointApplicationGuildCommands":            EndpointApplicationGuildCommands,
		"EndpointApplicationIdentities":               EndpointApplicationIdentities,
		"EndpointApplicationIdentityDelete":           EndpointApplicationIdentityDelete,
		"EndpointApplicationIdentityProfile":          EndpointApplicationIdentityProfile,
		"EndpointApplicationRoleConnectionMetadata":   EndpointApplicationRoleConnectionMetadata,
		"EndpointApplicationSKUs":                     EndpointApplicationSKUs,
		"EndpointAvatarDecoration":                    EndpointAvatarDecoration,
		"EndpointChannel":                             EndpointChannel,
		"EndpointChannelActiveThreads":                EndpointChannelActiveThreads,
		"EndpointChannelFollow":                       EndpointChannelFollow,
		"EndpointChannelInvites":                      EndpointChannelInvites,
		"EndpointChannelJoinedPrivateArchivedThreads": EndpointChannelJoinedPrivateArchivedThreads,
		"EndpointChannelMemberPermissions":            EndpointChannelMemberPermissions,
		"EndpointChannelMessage":                      EndpointChannelMessage,
		"EndpointChannelMessageCrosspost":             EndpointChannelMessageCrosspost,
		"EndpointChannelMessagePin":                   EndpointChannelMessagePin,
		"EndpointChannelMessageThread":                EndpointChannelMessageThread,
		"EndpointChannelMessages":                     EndpointChannelMessages,
		"EndpointChannelMessagesBulkDelete":           EndpointChannelMessagesBulkDelete,
		"EndpointChannelMessagesPins":                 EndpointChannelMessagesPins,
		"EndpointChannelPermission":                   EndpointChannelPermission,
		"EndpointChannelPermissions":                  EndpointChannelPermissions,
		"EndpointChannelPrivateArchivedThreads":       EndpointChannelPrivateArchivedThreads,
		"EndpointChannelPublicArchivedThreads":        EndpointChannelPublicArchivedThreads,
		"EndpointChannelRolePermissions":              EndpointChannelRolePermissions,
		"EndpointChannelSendSoundboardSound":          EndpointChannelSendSoundboardSound,
		"EndpointChannelThreads":                      EndpointChannelThreads,
		"EndpointChannelThreadsSearch":                EndpointChannelThreadsSearch,
		"EndpointChannelTyping":                       EndpointChannelTyping,
		"EndpointChannelVoiceStatus":                  EndpointChannelVoiceStatus,
		"EndpointChannelWebhooks":                     EndpointChannelWebhooks,
		"EndpointDefaultUserAvatar":                   EndpointDefaultUserAvatar,
		"EndpointEmoji":                               EndpointEmoji,
		"EndpointEmojiAnimated":                       EndpointEmojiAnimated,
		"EndpointEntitlement":                         EndpointEntitlement,
		"EndpointEntitlementConsume":                  EndpointEntitlementConsume,
		"EndpointEntitlements":                        EndpointEntitlements,
		"EndpointFollowupMessage":                     EndpointFollowupMessage,
		"EndpointFollowupMessageActions":              EndpointFollowupMessageActions,
		"EndpointGameDirectMessageModerationMetadata": EndpointGameDirectMessageModerationMetadata,
		"EndpointGroupIcon":                           EndpointGroupIcon,
		"EndpointGuild":                               EndpointGuild,
		"EndpointGuildActiveThreads":                  EndpointGuildActiveThreads,
		"EndpointGuildAuditLogs":                      EndpointGuildAuditLogs,
		"EndpointGuildAutoModeration":                 EndpointGuildAutoModeration,
		"EndpointGuildAutoModerationRule":             EndpointGuildAutoModerationRule,
		"EndpointGuildAutoModerationRules":            EndpointGuildAutoModerationRules,
		"EndpointGuildBan":                            EndpointGuildBan,
		"EndpointGuildBanner":                         EndpointGuildBanner,
		"EndpointGuildBannerAnimated":                 EndpointGuildBannerAnimated,
		"EndpointGuildBans":                           EndpointGuildBans,
		"EndpointGuildBulkBan":                        EndpointGuildBulkBan,
		"EndpointGuildChannels":                       EndpointGuildChannels,
		"EndpointGuildCurrentMember":                  EndpointGuildCurrentMember,
		"EndpointGuildEmbed":                          EndpointGuildEmbed,
		"EndpointGuildEmoji":                          EndpointGuildEmoji,
		"EndpointGuildEmojis":                         EndpointGuildEmojis,
		"EndpointGuildIcon":                           EndpointGuildIcon,
		"EndpointGuildIconAnimated":                   EndpointGuildIconAnimated,
		"EndpointGuildIncidentActions":                EndpointGuildIncidentActions,
		"EndpointGuildIntegration":                    EndpointGuildIntegration,
		"EndpointGuildIntegrations":                   EndpointGuildIntegrations,
		"EndpointGuildInvites":                        EndpointGuildInvites,
		"EndpointGuildJoinRequest":                    EndpointGuildJoinRequest,
		"EndpointGuildJoinRequests":                   EndpointGuildJoinRequests,
		"EndpointGuildMember":                         EndpointGuildMember,
		"EndpointGuildMemberAvatar":                   EndpointGuildMemberAvatar,
		"EndpointGuildMemberAvatarAnimated":           EndpointGuildMemberAvatarAnimated,
		"EndpointGuildMemberBanner":                   EndpointGuildMemberBanner,
		"EndpointGuildMemberBannerAnimated":           EndpointGuildMemberBannerAnimated,
		"EndpointGuildMemberPermissions":              EndpointGuildMemberPermissions,
		"EndpointGuildMemberRole":                     EndpointGuildMemberRole,
		"EndpointGuildMemberVoiceState":               EndpointGuildMemberVoiceState,
		"EndpointGuildMembers":                        EndpointGuildMembers,
		"EndpointGuildMembersSearch":                  EndpointGuildMembersSearch,
		"EndpointGuildMessagesSearch":                 EndpointGuildMessagesSearch,
		"EndpointGuildNewMemberWelcome":               EndpointGuildNewMemberWelcome,
		"EndpointGuildOnboarding":                     EndpointGuildOnboarding,
		"EndpointGuildPreview":                        EndpointGuildPreview,
		"EndpointGuildPrune":                          EndpointGuildPrune,
		"EndpointGuildRole":                           EndpointGuildRole,
		"EndpointGuildRoleMemberCounts":               EndpointGuildRoleMemberCounts,
		"EndpointGuildRolePermissions":                EndpointGuildRolePermissions,
		"EndpointGuildRoles":                          EndpointGuildRoles,
		"EndpointGuildScheduledEvent":                 EndpointGuildScheduledEvent,
		"EndpointGuildScheduledEventException":        EndpointGuildScheduledEventException,
		"EndpointGuildScheduledEventExceptionUsers":   EndpointGuildScheduledEventExceptionUsers,
		"EndpointGuildScheduledEventExceptions":       EndpointGuildScheduledEventExceptions,
		"EndpointGuildScheduledEventUserCounts":       EndpointGuildScheduledEventUserCounts,
		"EndpointGuildScheduledEventUsers":            EndpointGuildScheduledEventUsers,
		"EndpointGuildScheduledEvents":                EndpointGuildScheduledEvents,
		"EndpointGuildSoundboardSound":                EndpointGuildSoundboardSound,
		"EndpointGuildSoundboardSounds":               EndpointGuildSoundboardSounds,
		"EndpointGuildSplash":                         EndpointGuildSplash,
		"EndpointGuildSticker":                        EndpointGuildSticker,
		"EndpointGuildStickers":                       EndpointGuildStickers,
		"EndpointGuildTemplate":                       EndpointGuildTemplate,
		"EndpointGuildTemplateSync":                   EndpointGuildTemplateSync,
		"EndpointGuildTemplates":                      EndpointGuildTemplates,
		"EndpointGuildThreads":                        EndpointGuildThreads,
		"EndpointGuildVanityURL":                      EndpointGuildVanityURL,
		"EndpointGuildWebhooks":                       EndpointGuildWebhooks,
		"EndpointGuildWelcomeScreen":                  EndpointGuildWelcomeScreen,
		"EndpointGuildWidget":                         EndpointGuildWidget,
		"EndpointGuildWidgetImage":                    EndpointGuildWidgetImage,
		"EndpointGuildWidgetJSON":                     EndpointGuildWidgetJSON,
		"EndpointInteraction":                         EndpointInteraction,
		"EndpointInteractionResponse":                 EndpointInteractionResponse,
		"EndpointInteractionResponseActions":          EndpointInteractionResponseActions,
		"EndpointInvite":                              EndpointInvite,
		"EndpointInviteTargetUser":                    EndpointInviteTargetUser,
		"EndpointInviteTargetUsers":                   EndpointInviteTargetUsers,
		"EndpointInviteTargetUsersBulkAdd":            EndpointInviteTargetUsersBulkAdd,
		"EndpointInviteTargetUsersBulkDelete":         EndpointInviteTargetUsersBulkDelete,
		"EndpointInviteTargetUsersJobStatus":          EndpointInviteTargetUsersJobStatus,
		"EndpointLobby":                               EndpointLobby,
		"EndpointLobbyChannelLinking":                 EndpointLobbyChannelLinking,
		"EndpointLobbyMember":                         EndpointLobbyMember,
		"EndpointLobbyMemberInvites":                  EndpointLobbyMemberInvites,
		"EndpointLobbyMembers":                        EndpointLobbyMembers,
		"EndpointLobbyMembersBulk":                    EndpointLobbyMembersBulk,
		"EndpointLobbyMessage":                        EndpointLobbyMessage,
		"EndpointLobbyMessageModerationMetadata":      EndpointLobbyMessageModerationMetadata,
		"EndpointLobbyMessages":                       EndpointLobbyMessages,
		"EndpointMessageReaction":                     EndpointMessageReaction,
		"EndpointMessageReactions":                    EndpointMessageReactions,
		"EndpointMessageReactionsAll":                 EndpointMessageReactionsAll,
		"EndpointOAuth2Application":                   EndpointOAuth2Application,
		"EndpointOAuth2ApplicationAssets":             EndpointOAuth2ApplicationAssets,
		"EndpointOAuth2ApplicationsBot":               EndpointOAuth2ApplicationsBot,
		"EndpointOauth2Application":                   EndpointOauth2Application,
		"EndpointOauth2ApplicationAssets":             EndpointOauth2ApplicationAssets,
		"EndpointOauth2ApplicationsBot":               EndpointOauth2ApplicationsBot,
		"EndpointPoll":                                EndpointPoll,
		"EndpointPollAnswerVoters":                    EndpointPollAnswerVoters,
		"EndpointPollExpire":                          EndpointPollExpire,
		"EndpointRoleIcon":                            EndpointRoleIcon,
		"EndpointStageInstance":                       EndpointStageInstance,
		"EndpointSticker":                             EndpointSticker,
		"EndpointStickerPack":                         EndpointStickerPack,
		"EndpointSubscription":                        EndpointSubscription,
		"EndpointSubscriptions":                       EndpointSubscriptions,
		"EndpointThreadMember":                        EndpointThreadMember,
		"EndpointThreadMembers":                       EndpointThreadMembers,
		"EndpointUser":                                EndpointUser,
		"EndpointUserApplicationEntitlements":         EndpointUserApplicationEntitlements,
		"EndpointUserApplicationIdentities":           EndpointUserApplicationIdentities,
		"EndpointUserApplicationRoleConnection":       EndpointUserApplicationRoleConnection,
		"EndpointUserAvatar":                          EndpointUserAvatar,
		"EndpointUserAvatarAnimated":                  EndpointUserAvatarAnimated,
		"EndpointUserBanner":                          EndpointUserBanner,
		"EndpointUserBannerAnimated":                  EndpointUserBannerAnimated,
		"EndpointUserChannels":                        EndpointUserChannels,
		"EndpointUserConnections":                     EndpointUserConnections,
		"EndpointUserGuild":                           EndpointUserGuild,
		"EndpointUserGuildMember":                     EndpointUserGuildMember,
		"EndpointUserGuilds":                          EndpointUserGuilds,
		"EndpointWebhook":                             EndpointWebhook,
		"EndpointWebhookMessage":                      EndpointWebhookMessage,
		"EndpointWebhookToken":                        EndpointWebhookToken,
	}
}

// discoverEndpointFuncNames parses endpoints.go and returns every exported
// Endpoint* variable whose RHS is a func literal or an alias to one.
func discoverEndpointFuncNames(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "endpoints.go", nil, 0)
	if err != nil {
		t.Fatalf("parse endpoints.go: %v", err)
	}

	directFuncs := make(map[string]bool)
	aliases := make(map[string]string)

	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if !name.IsExported() || !strings.HasPrefix(name.Name, "Endpoint") {
					continue
				}
				if i >= len(vs.Values) {
					continue
				}
				switch rhs := vs.Values[i].(type) {
				case *ast.FuncLit:
					directFuncs[name.Name] = true
				case *ast.Ident:
					aliases[name.Name] = rhs.Name
				}
			}
		}
	}

	var names []string
	for name := range directFuncs {
		names = append(names, name)
	}
	for alias, target := range aliases {
		if directFuncs[target] {
			names = append(names, alias)
		}
	}
	sort.Strings(names)
	return names
}

func checkRawURLRouteInvariants(baseRaw, gotRaw string, targetSegIdx int, allowEmptyTarget bool) string {
	if strings.ContainsAny(gotRaw, "\r\n\x00 ") {
		return fmt.Sprintf("raw URL contains control char or space: %q", gotRaw)
	}
	if strings.Contains(gotRaw, "#") {
		return fmt.Sprintf("raw URL contains fragment #: %q", gotRaw)
	}
	if strings.Contains(gotRaw, "?") {
		return fmt.Sprintf("raw URL contains query ?: %q", gotRaw)
	}

	baseURL, err := url.Parse(baseRaw)
	if err != nil {
		return fmt.Sprintf("benign URL failed to parse: %v", err)
	}
	gotURL, err := url.Parse(gotRaw)
	if err != nil {
		return fmt.Sprintf("url.Parse failed: %v", err)
	}
	if gotURL.Scheme != baseURL.Scheme || gotURL.Host != baseURL.Host {
		return fmt.Sprintf("scheme/host changed: got %s://%s want %s://%s", gotURL.Scheme, gotURL.Host, baseURL.Scheme, baseURL.Host)
	}
	if gotURL.RawQuery != "" || gotURL.Fragment != "" {
		return fmt.Sprintf("injected query=%q fragment=%q", gotURL.RawQuery, gotURL.Fragment)
	}

	baseRawPath := strings.TrimPrefix(baseRaw, baseURL.Scheme+"://"+baseURL.Host)
	gotRawPath := strings.TrimPrefix(gotRaw, gotURL.Scheme+"://"+gotURL.Host)

	baseSegs := strings.Split(baseRawPath, "/")
	gotSegs := strings.Split(gotRawPath, "/")
	if len(gotSegs) != len(baseSegs) {
		return fmt.Sprintf("raw segment count changed: got %d (%q) want %d (%q)", len(gotSegs), gotRawPath, len(baseSegs), baseRawPath)
	}
	for i := range baseSegs {
		if i == targetSegIdx {
			if !allowEmptyTarget && gotSegs[i] == "" {
				return fmt.Sprintf("target segment %d is empty in %q", i, gotRawPath)
			}
			if strings.ContainsAny(gotSegs[i], `\/?#`) {
				return fmt.Sprintf("target segment %d contains delimiter: %q", i, gotSegs[i])
			}
			continue
		}
		if gotSegs[i] != baseSegs[i] {
			return fmt.Sprintf("non-target segment %d changed: got %q want %q in %q", i, gotSegs[i], baseSegs[i], gotRawPath)
		}
	}

	// Verify the exact path http.NewRequest puts on the wire (EscapedPath preserves %2F and %2E%2E).
	req, err := http.NewRequest(http.MethodGet, gotRaw, nil)
	if err != nil {
		return fmt.Sprintf("http.NewRequest failed: %v", err)
	}
	baseReq, err := http.NewRequest(http.MethodGet, baseRaw, nil)
	if err != nil {
		return fmt.Sprintf("benign http.NewRequest failed: %v", err)
	}

	baseWire := baseReq.URL.EscapedPath()
	gotWire := req.URL.EscapedPath()
	baseWireSegs := strings.Split(baseWire, "/")
	gotWireSegs := strings.Split(gotWire, "/")
	if len(gotWireSegs) != len(baseWireSegs) {
		return fmt.Sprintf("wire EscapedPath segment count changed: got %q want template of %q", gotWire, baseWire)
	}
	for i := range baseWireSegs {
		if i == targetSegIdx {
			if gotWireSegs[i] == "." || gotWireSegs[i] == ".." {
				return fmt.Sprintf("wire target segment is raw dot-segment %q in %q", gotWireSegs[i], gotWire)
			}
			continue
		}
		if gotWireSegs[i] != baseWireSegs[i] {
			return fmt.Sprintf("wire non-target segment %d changed: got %q want %q (%q)", i, gotWireSegs[i], baseWireSegs[i], gotWire)
		}
	}

	// Verify path.Clean on the wire path cannot collapse or escape segments.
	baseClean := path.Clean(baseWire)
	gotClean := path.Clean(gotWire)
	baseCleanSegs := strings.Split(baseClean, "/")
	gotCleanSegs := strings.Split(gotClean, "/")
	if len(gotCleanSegs) != len(baseCleanSegs) {
		return fmt.Sprintf("cleaned wire path segment count changed: got %q want template of %q", gotClean, baseClean)
	}
	for i := range baseCleanSegs {
		if i == targetSegIdx {
			if gotCleanSegs[i] == "." || gotCleanSegs[i] == ".." {
				return fmt.Sprintf("cleaned wire target segment is dot-segment %q in %q", gotCleanSegs[i], gotClean)
			}
			continue
		}
		if gotCleanSegs[i] != baseCleanSegs[i] {
			return fmt.Sprintf("cleaned wire non-target segment %d changed: got %q want %q (%q)", i, gotCleanSegs[i], baseCleanSegs[i], gotClean)
		}
	}

	return ""
}

func TestEndpointPathInjection(t *testing.T) {
	discovered := discoverEndpointFuncNames(t)
	funcs := allEndpointFuncs()

	for _, name := range discovered {
		if _, ok := funcs[name]; !ok {
			t.Fatalf("endpoints.go declares %s which is missing from allEndpointFuncs()", name)
		}
	}
	for name := range funcs {
		found := false
		for _, d := range discovered {
			if d == name {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("allEndpointFuncs() contains %s which is no longer declared in endpoints.go", name)
		}
	}

	sentinels := []string{"111111111111111111", "222222222222222222", "333333333333333333", "444444444444444444"}

	names := make([]string, 0, len(funcs))
	for name := range funcs {
		names = append(names, name)
	}
	sort.Strings(names)

	totalStringFuncs := 0
	vulnerableFuncs := make(map[string][]string)
	totalCases := 0
	vulnerableCases := 0

	for _, name := range names {
		fn := reflect.ValueOf(funcs[name])
		ft := fn.Type()
		if ft.Kind() != reflect.Func || ft.NumOut() != 1 || ft.Out(0).Kind() != reflect.String {
			t.Fatalf("%s has unexpected signature %v", name, ft)
		}

		var stringArgPositions []int
		baseArgs := make([]reflect.Value, ft.NumIn())
		for i := 0; i < ft.NumIn(); i++ {
			switch ft.In(i).Kind() {
			case reflect.String:
				stringArgPositions = append(stringArgPositions, i)
				baseArgs[i] = reflect.ValueOf(sentinels[i])
			case reflect.Int:
				baseArgs[i] = reflect.ValueOf(1)
			default:
				t.Fatalf("%s arg %d has unsupported kind %v", name, i, ft.In(i).Kind())
			}
		}
		if len(stringArgPositions) == 0 {
			continue
		}
		totalStringFuncs++

		baseRaw := fn.Call(baseArgs)[0].String()
		baseURL, err := url.Parse(baseRaw)
		if err != nil {
			t.Fatalf("%s benign URL %q failed to parse: %v", name, baseRaw, err)
		}
		baseRawPath := strings.TrimPrefix(baseRaw, baseURL.Scheme+"://"+baseURL.Host)
		baseSegs := strings.Split(baseRawPath, "/")

		for _, pos := range stringArgPositions {
			targetIdx := -1
			for i, seg := range baseSegs {
				if strings.Contains(seg, sentinels[pos]) {
					targetIdx = i
					break
				}
			}
			if targetIdx < 0 {
				t.Fatalf("%s arg %d sentinel %q not found in %q", name, pos, sentinels[pos], baseRaw)
			}

			for _, payload := range pathInjectionPayloads {
				// Empty string is intentionally permitted on Endpoint* funcs directly
				// because restapi.go calls Endpoint*(id, "") to construct ratelimit
				// bucket keys (e.g. EndpointMessageReaction(ch, "", "", "")).
				// Session REST methods must still reject empty required path params.
				if payload.name == "empty" {
					continue
				}
				totalCases++
				args := append([]reflect.Value(nil), baseArgs...)
				args[pos] = reflect.ValueOf(payload.value)
				gotRaw := fn.Call(args)[0].String()
				if reason := checkRawURLRouteInvariants(baseRaw, gotRaw, targetIdx, false); reason != "" {
					vulnerableCases++
					vulnerableFuncs[name] = append(vulnerableFuncs[name], fmt.Sprintf("arg%d[%s]: %s", pos, payload.name, reason))
				}
			}
		}
	}

	t.Logf("ENDPOINT_SCAN total_funcs=%d string_funcs=%d vulnerable_funcs=%d total_cases=%d vulnerable_cases=%d",
		len(names), totalStringFuncs, len(vulnerableFuncs), totalCases, vulnerableCases)

	if len(vulnerableFuncs) > 0 {
		vnames := make([]string, 0, len(vulnerableFuncs))
		for k := range vulnerableFuncs {
			vnames = append(vnames, k)
		}
		sort.Strings(vnames)
		for _, k := range vnames {
			t.Logf("VULN_ENDPOINT %s (%d failures): %s", k, len(vulnerableFuncs[k]), vulnerableFuncs[k][0])
		}
		t.Fatalf("%d/%d Endpoint* funcs are vulnerable to path/query/fragment injection (%d/%d payload cases escaped)",
			len(vulnerableFuncs), totalStringFuncs, vulnerableCases, totalCases)
	}
}

// capturedWireRequest records exactly what arrived on the wire at the loopback server.
type capturedWireRequest struct {
	Method       string
	OriginalHost string
	RequestURI   string
	Path         string
	RawQuery     string
}

type loopbackRewriteTransport struct {
	serverURL   string
	allowedHost map[string]bool
	mu          sync.Mutex
	hostErrors  []string
	hosts       []string
}

func (tr *loopbackRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	origHost := req.URL.Host
	tr.mu.Lock()
	tr.hosts = append(tr.hosts, origHost)
	if !tr.allowedHost[origHost] {
		tr.hostErrors = append(tr.hostErrors, fmt.Sprintf("unexpected host %q for %s", origHost, req.URL.String()))
		tr.mu.Unlock()
		return nil, errors.New("blocked non-Discord host: " + origHost)
	}
	tr.mu.Unlock()

	target, err := url.Parse(tr.serverURL)
	if err != nil {
		return nil, err
	}
	cloned := req.Clone(req.Context())
	cloned.URL.Scheme = target.Scheme
	cloned.URL.Host = target.Host
	cloned.Host = origHost
	return http.DefaultTransport.RoundTrip(cloned)
}

func (tr *loopbackRewriteTransport) reset() {
	tr.mu.Lock()
	tr.hostErrors = nil
	tr.hosts = nil
	tr.mu.Unlock()
}

func (tr *loopbackRewriteTransport) snapshot() ([]string, []string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return append([]string(nil), tr.hosts...), append([]string(nil), tr.hostErrors...)
}

// nonRESTSessionMethods lists exported *Session methods that are NOT Discord
// REST route methods (mutex methods, event registration, websocket/voice, and
// low-level raw URL request primitives).
var nonRESTSessionMethods = map[string]bool{
	// sync.RWMutex
	"Lock": true, "Unlock": true, "RLock": true, "RUnlock": true,
	"TryLock": true, "TryRLock": true, "RLocker": true,
	// event.go
	"AddHandler": true, "AddHandlerOnce": true,
	// wsapi.go
	"Open": true, "Close": true, "CloseWithCode": true, "HeartbeatLatency": true,
	"UpdateGameStatus": true, "UpdateWatchStatus": true, "UpdateStreamingStatus": true,
	"UpdateListeningStatus": true, "UpdateCustomStatus": true, "UpdateStatusComplex": true,
	"RequestSoundboardSounds": true, "RequestChannelInfo": true,
	"RequestGuildMembers": true, "RequestGuildMembersList": true,
	"RequestGuildMembersBatch": true, "RequestGuildMembersBatchList": true,
	"GatewayWriteStruct": true, "ChannelVoiceJoin": true, "ChannelVoiceJoinManual": true,
	// Low-level raw URL request primitives in restapi.go
	"Request": true, "RequestWithBucketID": true, "RequestRaw": true, "RequestWithLockedBucket": true,
}

// optionalRouteSelectorParams marks (method, argIdx) pairs where passing ""
// intentionally selects an alternate documented route (e.g., guildID == ""
// selects global application commands instead of guild application commands).
var optionalRouteSelectorParams = map[string]map[int]bool{
	"ApplicationCommandCreate":        {1: true},
	"ApplicationCommand":              {1: true},
	"ApplicationCommandEdit":          {1: true},
	"ApplicationCommandBulkOverwrite": {1: true},
	"ApplicationCommandDelete":        {1: true},
	"ApplicationCommands":             {1: true},
}

// buildBenignValue constructs a valid non-nil benign argument for reflection calls.
func buildBenignValue(typ reflect.Type, sentinelIdx *int) reflect.Value {
	sentinels := []string{
		"111111111111111111", "222222222222222222", "333333333333333333",
		"444444444444444444", "555555555555555555", "666666666666666666",
		"777777777777777777", "888888888888888888",
	}
	nextSentinel := func() string {
		s := sentinels[*sentinelIdx%len(sentinels)]
		*sentinelIdx++
		return s
	}

	if typ == reflect.TypeOf((*io.Reader)(nil)).Elem() {
		return reflect.ValueOf(bytes.NewReader([]byte("test-data")))
	}
	if typ == reflect.TypeOf(time.Time{}) {
		return reflect.ValueOf(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	}

	switch typ.Kind() {
	case reflect.String:
		return reflect.ValueOf(nextSentinel()).Convert(typ)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v := reflect.New(typ).Elem()
		v.SetInt(1)
		return v
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v := reflect.New(typ).Elem()
		v.SetUint(1)
		return v
	case reflect.Float32, reflect.Float64:
		v := reflect.New(typ).Elem()
		v.SetFloat(1.0)
		return v
	case reflect.Bool:
		return reflect.ValueOf(false).Convert(typ)
	case reflect.Pointer:
		elemType := typ.Elem()
		ptr := reflect.New(elemType)
		switch elemType {
		case reflect.TypeOf(Interaction{}):
			ptr.Interface().(*Interaction).ID = nextSentinel()
			ptr.Interface().(*Interaction).AppID = nextSentinel()
			ptr.Interface().(*Interaction).Token = nextSentinel()
		case reflect.TypeOf(MessageEdit{}):
			ptr.Interface().(*MessageEdit).Channel = nextSentinel()
			ptr.Interface().(*MessageEdit).ID = nextSentinel()
		case reflect.TypeOf(User{}):
			ptr.Interface().(*User).ID = nextSentinel()
			ptr.Interface().(*User).Avatar = "abcdef123456"
		case reflect.TypeOf(File{}):
			ptr.Interface().(*File).Name = "file.txt"
			ptr.Interface().(*File).ContentType = "text/plain"
			ptr.Interface().(*File).Reader = bytes.NewReader([]byte("test-file"))
		case reflect.TypeOf(Application{}):
			ptr.Interface().(*Application).ID = nextSentinel()
			ptr.Interface().(*Application).Name = "test-app"
		case reflect.TypeOf(GuildStickerCreateParams{}):
			ptr.Interface().(*GuildStickerCreateParams).Name = "sticker"
			ptr.Interface().(*GuildStickerCreateParams).Tags = "tag"
			ptr.Interface().(*GuildStickerCreateParams).File = &File{
				Name:        "sticker.png",
				ContentType: "image/png",
				Reader:      bytes.NewReader(minimalValidPNG),
			}
		case reflect.TypeOf(GuildBulkBanParams{}):
			ptr.Interface().(*GuildBulkBanParams).UserIDs = []string{"111111111111111111"}
		case reflect.TypeOf(GuildParams{}):
			lvl := VerificationLevelLow
			ptr.Interface().(*GuildParams).VerificationLevel = &lvl
		case reflect.TypeOf(InteractionResponse{}):
			ptr.Interface().(*InteractionResponse).Type = InteractionResponseChannelMessageWithSource
		case reflect.TypeOf(GuildScheduledEventParams{}):
			t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			ptr.Interface().(*GuildScheduledEventParams).Name = "ev"
			ptr.Interface().(*GuildScheduledEventParams).ScheduledStartTime = &t0
		case reflect.TypeOf(GuildScheduledEventExceptionCreateParams{}):
			t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			ptr.Interface().(*GuildScheduledEventExceptionCreateParams).OriginalScheduledStartTime = t0
		case reflect.TypeOf(MessageSend{}):
			ptr.Interface().(*MessageSend).Content = "hello"
		case reflect.TypeOf(WebhookParams{}):
			ptr.Interface().(*WebhookParams).Content = "hello"
		case reflect.TypeOf(WebhookEdit{}):
			c := "hello"
			ptr.Interface().(*WebhookEdit).Content = &c
		case reflect.TypeOf(SoundboardSoundParams{}):
			ptr.Interface().(*SoundboardSoundParams).Name = "sound"
			ptr.Interface().(*SoundboardSoundParams).Sound = "data:audio/ogg;base64,T2dnUw=="
		case reflect.TypeOf(ApplicationEditParams{}):
			desc := "desc"
			ptr.Interface().(*ApplicationEditParams).Description = &desc
		case reflect.TypeOf(ApplicationIdentityProfileParams{}):
			u := "user"
			ptr.Interface().(*ApplicationIdentityProfileParams).Username = &u
		case reflect.TypeOf(UserUpdateParams{}):
			u := "user"
			ptr.Interface().(*UserUpdateParams).Username = &u
		case reflect.TypeOf(LobbyParams{}):
			m := map[string]string{"k": "v"}
			ptr.Interface().(*LobbyParams).Metadata = &m
		case reflect.TypeOf(LobbyCreateOrJoinParams{}):
			ptr.Interface().(*LobbyCreateOrJoinParams).Secret = "secret"
		case reflect.TypeOf(LobbyMemberParams{}):
			m := map[string]string{"k": "v"}
			ptr.Interface().(*LobbyMemberParams).Metadata = &m
		case reflect.TypeOf(LobbyMessageSendParams{}):
			ptr.Interface().(*LobbyMessageSendParams).Content = "hello"
		case reflect.TypeOf(GuildJoinRequestActionParams{}):
			ptr.Interface().(*GuildJoinRequestActionParams).Action = GuildJoinRequestApplicationStatusApproved
		case reflect.TypeOf(ChannelEdit{}):
			ptr.Interface().(*ChannelEdit).Name = "chan"
		case reflect.TypeOf(RoleParams{}):
			ptr.Interface().(*RoleParams).Name = "role"
		case reflect.TypeOf(EmojiParams{}):
			ptr.Interface().(*EmojiParams).Name = "emoji"
		case reflect.TypeOf(StageInstanceParams{}):
			ptr.Interface().(*StageInstanceParams).ChannelID = "111111111111111111"
			ptr.Interface().(*StageInstanceParams).Topic = "topic"
		case reflect.TypeOf(AutoModerationRule{}):
			ptr.Interface().(*AutoModerationRule).Name = "rule"
		case reflect.TypeOf(ThreadStart{}):
			ptr.Interface().(*ThreadStart).Name = "thread"
		case reflect.TypeOf(GuildOnboarding{}):
			// default struct ok
		default:
			if elemType.Kind() == reflect.String {
				s := nextSentinel()
				ptr.Elem().SetString(s)
			} else if elemType.Kind() == reflect.Int {
				ptr.Elem().SetInt(1)
			} else if elemType.Kind() == reflect.Bool {
				ptr.Elem().SetBool(true)
			} else if elemType == reflect.TypeOf(time.Time{}) {
				ptr.Elem().Set(reflect.ValueOf(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
			}
		}
		return ptr
	case reflect.Slice:
		elem := typ.Elem()
		if elem.Kind() == reflect.String {
			s := reflect.MakeSlice(typ, 1, 1)
			s.Index(0).SetString("111111111111111111")
			return s
		}
		if elem.Kind() == reflect.Uint8 {
			return reflect.ValueOf([]byte("test"))
		}
		s := reflect.MakeSlice(typ, 1, 1)
		s.Index(0).Set(buildBenignValue(elem, sentinelIdx))
		return s
	case reflect.Map:
		m := reflect.MakeMap(typ)
		if typ.Key().Kind() == reflect.String && typ.Elem().Kind() == reflect.String {
			m.SetMapIndex(reflect.ValueOf("k"), reflect.ValueOf("v"))
		}
		return m
	case reflect.Struct:
		v := reflect.New(typ).Elem()
		switch typ {
		case reflect.TypeOf(GuildChannelCreateData{}):
			v.FieldByName("Name").SetString("chan")
		case reflect.TypeOf(SoundboardSoundParams{}):
			v.FieldByName("Name").SetString("sound")
		}
		return v
	default:
		return reflect.Zero(typ)
	}
}

type stringMutator struct {
	label     string
	argIdx    int
	sentinel  string
	isStruct  bool
	setTarget func(args []reflect.Value, val string)
}

func collectStringMutators(method reflect.Method, baseArgs []reflect.Value) []stringMutator {
	var muts []stringMutator
	ft := method.Type
	numArgs := ft.NumIn() - 1 // exclude receiver
	if ft.IsVariadic() {
		numArgs-- // exclude trailing ...RequestOption
	}
	for i := 0; i < numArgs; i++ {
		argType := ft.In(i + 1)
		switch {
		case argType.Kind() == reflect.String:
			idx := i
			muts = append(muts, stringMutator{
				label:    fmt.Sprintf("arg%d", idx),
				argIdx:   idx,
				sentinel: baseArgs[idx].String(),
				setTarget: func(args []reflect.Value, val string) {
					args[idx] = reflect.ValueOf(val).Convert(argType)
				},
			})
		case argType == reflect.TypeOf((*Interaction)(nil)):
			idx := i
			base := baseArgs[idx].Interface().(*Interaction)
			for _, field := range []struct {
				name string
				val  string
				set  func(*Interaction, string)
			}{
				{"Interaction.ID", base.ID, func(in *Interaction, v string) { in.ID = v }},
				{"Interaction.AppID", base.AppID, func(in *Interaction, v string) { in.AppID = v }},
				{"Interaction.Token", base.Token, func(in *Interaction, v string) { in.Token = v }},
			} {
				f := field
				muts = append(muts, stringMutator{
					label:    f.name,
					argIdx:   idx,
					sentinel: f.val,
					isStruct: true,
					setTarget: func(args []reflect.Value, val string) {
						cp := *base
						f.set(&cp, val)
						args[idx] = reflect.ValueOf(&cp)
					},
				})
			}
		case argType == reflect.TypeOf((*MessageEdit)(nil)):
			idx := i
			base := baseArgs[idx].Interface().(*MessageEdit)
			for _, field := range []struct {
				name string
				val  string
				set  func(*MessageEdit, string)
			}{
				{"MessageEdit.Channel", base.Channel, func(me *MessageEdit, v string) { me.Channel = v }},
				{"MessageEdit.ID", base.ID, func(me *MessageEdit, v string) { me.ID = v }},
			} {
				f := field
				muts = append(muts, stringMutator{
					label:    f.name,
					argIdx:   idx,
					sentinel: f.val,
					isStruct: true,
					setTarget: func(args []reflect.Value, val string) {
						cp := *base
						f.set(&cp, val)
						args[idx] = reflect.ValueOf(&cp)
					},
				})
			}
		case argType == reflect.TypeOf((*User)(nil)):
			idx := i
			base := baseArgs[idx].Interface().(*User)
			for _, field := range []struct {
				name string
				val  string
				set  func(*User, string)
			}{
				{"User.ID", base.ID, func(u *User, v string) { u.ID = v }},
				{"User.Avatar", base.Avatar, func(u *User, v string) { u.Avatar = v }},
			} {
				f := field
				muts = append(muts, stringMutator{
					label:    f.name,
					argIdx:   idx,
					sentinel: f.val,
					isStruct: true,
					setTarget: func(args []reflect.Value, val string) {
						cp := *base
						f.set(&cp, val)
						args[idx] = reflect.ValueOf(&cp)
					},
				})
			}
		}
	}
	return muts
}

func cloneArgsForCall(baseArgs []reflect.Value) []reflect.Value {
	out := make([]reflect.Value, len(baseArgs))
	copy(out, baseArgs)
	// Refresh io.Reader / *File readers so every call starts at offset 0.
	for i, v := range out {
		if !v.IsValid() {
			continue
		}
		switch val := v.Interface().(type) {
		case *bytes.Reader:
			out[i] = reflect.ValueOf(bytes.NewReader([]byte("test-data")))
		case *File:
			cp := *val
			cp.Reader = bytes.NewReader([]byte("test-file"))
			out[i] = reflect.ValueOf(&cp)
		case *GuildStickerCreateParams:
			cp := *val
			if cp.File != nil {
				fcp := *cp.File
				fcp.Reader = bytes.NewReader(minimalValidPNG)
				cp.File = &fcp
			}
			out[i] = reflect.ValueOf(&cp)
		}
	}
	return out
}

func extractReturnedError(results []reflect.Value) error {
	errType := reflect.TypeOf((*error)(nil)).Elem()
	for _, r := range results {
		if r.Type().Implements(errType) && !r.IsNil() {
			return r.Interface().(error)
		}
	}
	return nil
}

func checkWireRequestAgainstBenign(base, got capturedWireRequest, targetSegIdx int, inPath, inQuery bool) string {
	if got.OriginalHost != base.OriginalHost {
		return fmt.Sprintf("host changed: got %q want %q", got.OriginalHost, base.OriginalHost)
	}
	if strings.ContainsAny(got.RequestURI, "\r\n\x00 ") {
		return fmt.Sprintf("wire RequestURI contains control char or space: %q", got.RequestURI)
	}
	if strings.Contains(got.RequestURI, "#") {
		return fmt.Sprintf("wire RequestURI contains fragment #: %q", got.RequestURI)
	}

	baseRawPath, baseRawQuery, _ := strings.Cut(base.RequestURI, "?")
	gotRawPath, gotRawQuery, _ := strings.Cut(got.RequestURI, "?")

	if inPath {
		if gotRawQuery != baseRawQuery {
			return fmt.Sprintf("path argument modified query string: got %q want %q (URI %q)", gotRawQuery, baseRawQuery, got.RequestURI)
		}
		baseSegs := strings.Split(baseRawPath, "/")
		gotSegs := strings.Split(gotRawPath, "/")
		if len(gotSegs) != len(baseSegs) {
			return fmt.Sprintf("raw path segment count changed: got %d (%q) want %d (%q)", len(gotSegs), gotRawPath, len(baseSegs), baseRawPath)
		}
		for i := range baseSegs {
			if i == targetSegIdx {
				if gotSegs[i] == "" {
					return fmt.Sprintf("target path segment %d became empty in %q", i, gotRawPath)
				}
				if strings.ContainsAny(gotSegs[i], `\/?#`) {
					return fmt.Sprintf("target path segment %d contains delimiter: %q", i, gotSegs[i])
				}
				continue
			}
			if gotSegs[i] != baseSegs[i] {
				return fmt.Sprintf("non-target path segment %d changed: got %q want %q (%q)", i, gotSegs[i], baseSegs[i], gotRawPath)
			}
		}

		// Verify path.Clean on the raw wire path cannot collapse segments, and
		// verify the decoded target segment contains no dot-segments, backslashes,
		// or control characters even if a reverse proxy unescapes %2F or %2E.
		baseClean := path.Clean(baseRawPath)
		gotClean := path.Clean(gotRawPath)
		baseCleanSegs := strings.Split(baseClean, "/")
		gotCleanSegs := strings.Split(gotClean, "/")
		if len(gotCleanSegs) != len(baseCleanSegs) {
			return fmt.Sprintf("cleaned wire path segment count changed: got %q want template of %q", gotClean, baseClean)
		}
		for i := range baseCleanSegs {
			if i == targetSegIdx {
				if gotCleanSegs[i] == "." || gotCleanSegs[i] == ".." {
					return fmt.Sprintf("cleaned wire segment is dot-segment %q in %q", gotCleanSegs[i], gotClean)
				}
				continue
			}
			if gotCleanSegs[i] != baseCleanSegs[i] {
				return fmt.Sprintf("cleaned wire non-target segment %d changed: got %q want %q (%q)", i, gotCleanSegs[i], baseCleanSegs[i], gotClean)
			}
		}
		if targetSegIdx >= 0 && targetSegIdx < len(gotSegs) {
			unesc, err := url.PathUnescape(gotSegs[targetSegIdx])
			if err != nil {
				return fmt.Sprintf("target segment failed PathUnescape: %q (%v)", gotSegs[targetSegIdx], err)
			}
			if unesc == "." || unesc == ".." || containsDotSubsegment(unesc) {
				return fmt.Sprintf("unescaped target segment contains dot-segment %q (raw %q)", unesc, gotSegs[targetSegIdx])
			}
			if strings.ContainsAny(unesc, "\\\r\n\x00") {
				return fmt.Sprintf("unescaped target segment contains unsafe char %q (raw %q)", unesc, gotSegs[targetSegIdx])
			}
		}
		return ""
	}

	if inQuery {
		if gotRawPath != baseRawPath {
			return fmt.Sprintf("query argument modified raw path: got %q want %q", gotRawPath, baseRawPath)
		}
		baseVals, err := url.ParseQuery(baseRawQuery)
		if err != nil {
			return fmt.Sprintf("benign query parse failed: %v", err)
		}
		gotVals, err := url.ParseQuery(gotRawQuery)
		if err != nil {
			return fmt.Sprintf("mutated query parse failed: %v (raw %q)", err, gotRawQuery)
		}
		for k := range gotVals {
			if _, ok := baseVals[k]; !ok {
				return fmt.Sprintf("injected unexpected query key %q in %q", k, gotRawQuery)
			}
		}
		return ""
	}

	// Body-only or unused argument: URL must remain completely unchanged.
	if got.RequestURI != base.RequestURI {
		return fmt.Sprintf("non-URL argument changed RequestURI: got %q want %q", got.RequestURI, base.RequestURI)
	}
	return ""
}

func TestSessionRESTPathInjection(t *testing.T) {
	var (
		recMu    sync.Mutex
		recorded []capturedWireRequest
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recMu.Lock()
		recorded = append(recorded, capturedWireRequest{
			Method:       r.Method,
			OriginalHost: r.Host,
			RequestURI:   r.RequestURI,
			Path:         r.URL.Path,
			RawQuery:     r.URL.RawQuery,
		})
		recMu.Unlock()

		// Return PNG bytes for CDN image paths, minimal valid JSON otherwise.
		if strings.HasSuffix(r.URL.Path, ".png") || strings.HasSuffix(r.URL.Path, ".gif") {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(minimalValidPNG)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// Special JSON for endpoints that inspect fields (UserAvatar, GuildIcon,
		// GuildSplash, UserChannelPermissions, etc.).
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v"+APIVersion+"/users/"):
			_, _ = w.Write([]byte(`{"id":"111111111111111111","username":"u","avatar":"abcdef123456"}`))
		case strings.HasPrefix(r.URL.Path, "/api/v"+APIVersion+"/guilds/") && !strings.Contains(strings.TrimPrefix(r.URL.Path, "/api/v"+APIVersion+"/guilds/"), "/"):
			_, _ = w.Write([]byte(`{"id":"111111111111111111","name":"g","icon":"abcdef123456","splash":"abcdef123456","roles":[{"id":"111111111111111111","permissions":"0"}]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v"+APIVersion+"/channels/") && !strings.Contains(strings.TrimPrefix(r.URL.Path, "/api/v"+APIVersion+"/channels/"), "/"):
			_, _ = w.Write([]byte(`{"id":"222222222222222222","guild_id":"111111111111111111","type":0}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()

	transport := &loopbackRewriteTransport{
		serverURL: server.URL,
		allowedHost: map[string]bool{
			"discord.com":        true,
			"cdn.discordapp.com": true,
			"status.discord.com": true,
		},
	}

	s, err := New("Bot test-token")
	if err != nil {
		t.Fatal(err)
	}
	s.StateEnabled = false
	s.State = nil
	s.ShouldRetryOnRateLimit = false
	s.MaxRestRetries = 0
	s.Client = &http.Client{
		Timeout:   5 * time.Second,
		Transport: transport,
	}

	resetCapture := func() {
		recMu.Lock()
		recorded = nil
		recMu.Unlock()
		transport.reset()
	}
	getCapture := func() ([]capturedWireRequest, []string) {
		recMu.Lock()
		reqs := append([]capturedWireRequest(nil), recorded...)
		recMu.Unlock()
		_, hostErrs := transport.snapshot()
		return reqs, hostErrs
	}

	st := reflect.TypeOf(s)
	sv := reflect.ValueOf(s)

	totalExported := st.NumMethod()
	testedMethods := 0
	methodsWithPathOrQueryStrings := 0
	exploitableMethods := make(map[string][]string)
	totalHostileChecks := 0
	unintendedRoutes := 0

	for i := 0; i < totalExported; i++ {
		m := st.Method(i)
		if nonRESTSessionMethods[m.Name] {
			continue
		}
		ft := m.Type
		numNonVar := ft.NumIn() - 1
		if ft.IsVariadic() {
			numNonVar--
		}
		sentinelIdx := 0
		baseArgs := make([]reflect.Value, numNonVar)
		for j := 0; j < numNonVar; j++ {
			baseArgs[j] = buildBenignValue(ft.In(j+1), &sentinelIdx)
		}
		muts := collectStringMutators(m, baseArgs)
		if len(muts) == 0 {
			continue
		}
		testedMethods++

		// Run benign invocation to establish exact route template.
		resetCapture()
		callArgs := append([]reflect.Value{sv}, cloneArgsForCall(baseArgs)...)
		_ = m.Func.Call(callArgs)
		baseReqs, hostErrs := getCapture()
		if len(hostErrs) > 0 {
			t.Fatalf("method %s benign call hit invalid host: %v", m.Name, hostErrs)
		}
		if len(baseReqs) == 0 {
			t.Fatalf("method %s benign call sent 0 HTTP requests (fix buildBenignValue for this method)", m.Name)
		}

		// Determine for each string mutator EVERY benign request & segment/query it populates.
		type reqBinding struct {
			inPath       bool
			inQuery      bool
			targetSegIdx int
		}
		type mutBinding struct {
			mut       stringMutator
			perReq    map[int]reqBinding
			hasInPath bool
			hasQuery  bool
		}
		var bindings []mutBinding
		for _, mut := range muts {
			b := mutBinding{mut: mut, perReq: make(map[int]reqBinding)}
			for ri, br := range baseReqs {
				rawPath, rawQuery, _ := strings.Cut(br.RequestURI, "?")
				segs := strings.Split(rawPath, "/")
				rb := reqBinding{targetSegIdx: -1}
				for si, seg := range segs {
					if strings.Contains(seg, mut.sentinel) {
						rb.inPath = true
						rb.targetSegIdx = si
						b.hasInPath = true
						break
					}
				}
				if strings.Contains(rawQuery, mut.sentinel) {
					rb.inQuery = true
					b.hasQuery = true
				}
				if rb.inPath || rb.inQuery {
					b.perReq[ri] = rb
				}
			}
			bindings = append(bindings, b)
		}

		hasURLParam := false
		for _, b := range bindings {
			if b.hasInPath || b.hasQuery {
				hasURLParam = true
				break
			}
		}
		if hasURLParam {
			methodsWithPathOrQueryStrings++
		}

		for _, b := range bindings {
			if !b.hasInPath && !b.hasQuery {
				continue
			}
			for _, payload := range pathInjectionPayloads {
				// Skip empty string on documented optional route selectors
				// (e.g. ApplicationCommand* guildID == "" -> global commands).
				if payload.name == "empty" && !b.mut.isStruct && optionalRouteSelectorParams[m.Name][b.mut.argIdx] {
					continue
				}
				// Skip empty string on query-only parameters (empty query value is legitimately omitted).
				if payload.name == "empty" && !b.hasInPath && b.hasQuery {
					continue
				}

				totalHostileChecks++
				resetCapture()
				args := cloneArgsForCall(baseArgs)
				b.mut.setTarget(args, payload.value)
				callArgs := append([]reflect.Value{sv}, args...)
				results := m.Func.Call(callArgs)
				reqs, hostErrs := getCapture()

				if len(hostErrs) > 0 {
					unintendedRoutes++
					exploitableMethods[m.Name] = append(exploitableMethods[m.Name],
						fmt.Sprintf("%s[%s]: %s", b.mut.label, payload.name, hostErrs[0]))
					continue
				}

				if len(reqs) == 0 {
					// Rejected before sending any HTTP request. Verify a typed error was returned
					// (unless the method has no error return value, like GuildTemplateCreate).
					err := extractReturnedError(results)
					hasErrReturn := false
					errType := reflect.TypeOf((*error)(nil)).Elem()
					for r := 0; r < ft.NumOut(); r++ {
						if ft.Out(r).Implements(errType) {
							hasErrReturn = true
							break
						}
					}
					if hasErrReturn {
						if err == nil {
							unintendedRoutes++
							exploitableMethods[m.Name] = append(exploitableMethods[m.Name],
								fmt.Sprintf("%s[%s]: sent 0 requests but returned nil error", b.mut.label, payload.name))
						} else if !errors.Is(err, ErrInvalidPathSegment) {
							var urlErr *url.Error
							if !errors.As(err, &urlErr) {
								unintendedRoutes++
								exploitableMethods[m.Name] = append(exploitableMethods[m.Name],
									fmt.Sprintf("%s[%s]: sent 0 requests with untyped error %T: %v", b.mut.label, payload.name, err, err))
							}
						}
					}
					continue
				}

				if len(reqs) > len(baseReqs) {
					unintendedRoutes++
					exploitableMethods[m.Name] = append(exploitableMethods[m.Name],
						fmt.Sprintf("%s[%s]: sent %d requests, benign sent %d", b.mut.label, payload.name, len(reqs), len(baseReqs)))
					continue
				}
				for ri, req := range reqs {
					rb := b.perReq[ri]
					if reason := checkWireRequestAgainstBenign(baseReqs[ri], req, rb.targetSegIdx, rb.inPath, rb.inQuery); reason != "" {
						unintendedRoutes++
						exploitableMethods[m.Name] = append(exploitableMethods[m.Name],
							fmt.Sprintf("%s[%s] req#%d: %s", b.mut.label, payload.name, ri, reason))
						break
					}
				}
			}
		}
	}

	t.Logf("SESSION_REST_SCAN exported_methods=%d string_rest_methods=%d url_param_methods=%d exploitable_methods=%d total_hostile_checks=%d unintended_routes=%d",
		totalExported, testedMethods, methodsWithPathOrQueryStrings, len(exploitableMethods), totalHostileChecks, unintendedRoutes)

	if len(exploitableMethods) > 0 {
		mnames := make([]string, 0, len(exploitableMethods))
		for k := range exploitableMethods {
			mnames = append(mnames, k)
		}
		sort.Strings(mnames)
		for _, k := range mnames {
			t.Logf("EXPLOITABLE_METHOD %s (%d failures): %s", k, len(exploitableMethods[k]), exploitableMethods[k][0])
		}
		t.Fatalf("%d/%d Session REST methods with URL params are exploitable (%d/%d hostile checks reached unintended routes)",
			len(exploitableMethods), methodsWithPathOrQueryStrings, unintendedRoutes, totalHostileChecks)
	}
}

func newLoopbackSession(t *testing.T, handler http.HandlerFunc) (*Session, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	s, err := New("Bot test-token")
	if err != nil {
		t.Fatal(err)
	}
	s.StateEnabled = false
	s.State = nil
	s.ShouldRetryOnRateLimit = false
	s.MaxRestRetries = 0
	s.Client = &http.Client{
		Timeout: 5 * time.Second,
		Transport: &loopbackRewriteTransport{
			serverURL: server.URL,
			allowedHost: map[string]bool{
				"discord.com":        true,
				"cdn.discordapp.com": true,
				"status.discord.com": true,
			},
		},
	}
	return s, server
}

func TestPathSegmentValidInputsPreserved(t *testing.T) {
	var gotURIs []string
	var mu sync.Mutex
	s, _ := newLoopbackSession(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotURIs = append(gotURIs, r.Method+" "+r.RequestURI)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})

	// @me and @original
	if _, err := s.User("@me"); err != nil {
		t.Fatalf("User(@me) error = %v", err)
	}
	if _, err := s.InteractionResponse(&Interaction{AppID: "111", Token: "tok-abc_123.xyz"}); err != nil {
		t.Fatalf("InteractionResponse error = %v", err)
	}
	mu.Lock()
	specialURIs := append([]string(nil), gotURIs...)
	mu.Unlock()
	wantSpecial := []string{
		"GET /api/v" + APIVersion + "/users/@me",
		"GET /api/v" + APIVersion + "/webhooks/111/tok-abc_123.xyz/messages/@original",
	}
	if len(specialURIs) != len(wantSpecial) || specialURIs[0] != wantSpecial[0] || specialURIs[1] != wantSpecial[1] {
		t.Fatalf("@me/@original wire RequestURIs = %v, want %v", specialURIs, wantSpecial)
	}

	// Custom name:id emoji, raw unicode emoji, keycap #️⃣, and already pre-encoded emoji (no double-encoding!).
	emojiCases := []struct {
		input   string
		wantSeg string
	}{
		{"hello:1234567654321", "hello:1234567654321"},
		{"👍", "%F0%9F%91%8D"},
		{"%F0%9F%91%8D", "%F0%9F%91%8D"},
		{"#\uFE0F\u20E3", "%23%EF%B8%8F%E2%83%A3"},
		{"%23%EF%B8%8F%E2%83%A3", "%23%EF%B8%8F%E2%83%A3"},
		{"hello%3A1234567654321", "hello:1234567654321"},
	}

	s.Ratelimiter.customRateLimits = nil
	for _, tc := range emojiCases {
		mu.Lock()
		gotURIs = nil
		mu.Unlock()
		if err := s.MessageReactionAdd("111", "222", tc.input); err != nil {
			t.Fatalf("MessageReactionAdd(%q) error = %v", tc.input, err)
		}
		want := "PUT /api/v" + APIVersion + "/channels/111/messages/222/reactions/" + tc.wantSeg + "/@me"
		mu.Lock()
		got := ""
		if len(gotURIs) > 0 {
			got = gotURIs[0]
		}
		mu.Unlock()
		if got != want {
			t.Fatalf("MessageReactionAdd(%q) wire RequestURI = %q, want %q", tc.input, got, want)
		}
	}
}

func TestPathSegmentWirePreservesPercent2F(t *testing.T) {
	var (
		mu            sync.Mutex
		gotRequestURI string
	)
	s, _ := newLoopbackSession(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotRequestURI = r.RequestURI
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})

	cases := []struct {
		externalID string
		wantURI    string
	}{
		{
			externalID: "player/one ?#%+",
			wantURI:    "/api/v" + APIVersion + "/applications/111/users/222/identities/player%2Fone%20%3F%23%25+/profile",
		},
		{
			// Literal '%' without '/' leaves url.URL.RawPath empty after url.Parse;
			// validation must inspect u.EscapedPath() so valid literal '%' is accepted.
			externalID: "player%one",
			wantURI:    "/api/v" + APIVersion + "/applications/111/users/222/identities/player%25one/profile",
		},
	}
	for _, tc := range cases {
		if _, err := s.ApplicationIdentityProfile("111", "222", tc.externalID); err != nil {
			t.Fatalf("ApplicationIdentityProfile(%q) error = %v", tc.externalID, err)
		}
		mu.Lock()
		got := gotRequestURI
		mu.Unlock()
		if got != tc.wantURI {
			t.Fatalf("ApplicationIdentityProfile(%q) wire r.RequestURI = %q, want %q", tc.externalID, got, tc.wantURI)
		}
	}
}

func TestEndToEndConfusedDeputyBlocked(t *testing.T) {
	var requests atomic.Int32
	s, _ := newLoopbackSession(t, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	})

	cases := []struct {
		name string
		call func() error
	}{
		{"InviteDelete traversal", func() error { _, err := s.InviteDelete("../channels/123"); return err }},
		{"InviteDelete encoded slash", func() error { _, err := s.InviteDelete("..%2fchannels%2f123"); return err }},
		{"InviteDelete dotdot", func() error { _, err := s.InviteDelete(".."); return err }},
		{"InviteDelete empty", func() error { _, err := s.InviteDelete(""); return err }},
		{"GuildMember empty userID", func() error { _, err := s.GuildMember("123", ""); return err }},
		{"GuildMemberRoleRemove dotdot", func() error { return s.GuildMemberRoleRemove("123", "..", "456") }},
		{"WebhookDeleteWithToken traversal", func() error { _, err := s.WebhookDeleteWithToken("123", "../channels/456"); return err }},
		{"InteractionRespond traversal", func() error {
			return s.InteractionRespond(&Interaction{ID: "123", Token: "../channels/456"}, &InteractionResponse{Type: InteractionResponsePong})
		}},
		{"MessageReactionAdd encoded traversal", func() error { return s.MessageReactionAdd("111", "222", "..%2fchannels%2f999") }},
		{"MessageReactionAdd encoded dotdot", func() error { return s.MessageReactionAdd("111", "222", "%2e%2e") }},
		{"MessageReactionAdd encoded nul", func() error { return s.MessageReactionAdd("111", "222", "123%00456") }},
		{"MessageReactionRemove empty emoji", func() error { return s.MessageReactionRemove("111", "222", "", "@me") }},
		{"GuildTemplate unicode dot", func() error { _, err := s.GuildTemplate("\uFF0E\uFF0E/channels/999"); return err }},
		{"ChannelDelete 10k string", func() error { _, err := s.ChannelDelete(strings.Repeat("a", 10000)); return err }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if !errors.Is(err, ErrInvalidPathSegment) {
				t.Fatalf("error = %v, want errors.Is(_, ErrInvalidPathSegment)", err)
			}
		})
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("blocked hostile calls sent %d HTTP requests, want 0", got)
	}
}

func TestQueryParamEncodingSafety(t *testing.T) {
	var (
		mu            sync.Mutex
		gotRequestURI string
	)
	s, _ := newLoopbackSession(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotRequestURI = r.RequestURI
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	if err := s.GuildMemberDeleteWithReason("111", "222", "bad&admin=true#frag"); err != nil {
		t.Fatalf("GuildMemberDeleteWithReason error = %v", err)
	}
	mu.Lock()
	uri := gotRequestURI
	mu.Unlock()
	_, rawQuery, _ := strings.Cut(uri, "?")
	vals, err := url.ParseQuery(rawQuery)
	if err != nil {
		t.Fatalf("ParseQuery(%q): %v", rawQuery, err)
	}
	if len(vals) != 1 || vals.Get("reason") != "bad&admin=true#frag" {
		t.Fatalf("query params = %v, want only reason=bad&admin=true#frag", vals)
	}
	if strings.Contains(uri, "#") {
		t.Fatalf("RequestURI leaked raw fragment: %q", uri)
	}

	u := &User{ID: "111", Avatar: "abc", Banner: "def"}
	g := &Guild{ID: "111", Icon: "abc"}
	role := &Role{ID: "111", Icon: "abc"}
	for name, got := range map[string]string{
		"User.AvatarURL": u.AvatarURL("128&evil=1#frag"),
		"User.BannerURL": u.BannerURL("128&evil=1#frag"),
		"Guild.IconURL":  g.IconURL("128&evil=1#frag"),
		"Role.IconURL":   role.IconURL("128&evil=1#frag"),
	} {
		parsed, err := url.Parse(got)
		if err != nil {
			t.Fatalf("%s url.Parse(%q): %v", name, got, err)
		}
		if parsed.Fragment != "" || len(parsed.Query()) != 1 || parsed.Query().Get("size") != "128&evil=1#frag" {
			t.Fatalf("%s = %q (query=%v frag=%q), expected single encoded size param", name, got, parsed.Query(), parsed.Fragment)
		}
	}
}

func TestRedactedURLWithEncodedSlashToken(t *testing.T) {
	raw := EndpointWebhookMessage("111", "secret/part?x=1", "222")
	red := redactedURL(raw)
	if strings.Contains(red, "secret") || strings.Contains(red, "part") {
		t.Fatalf("redactedURL(%q) = %q, leaked webhook token", raw, red)
	}
	if !strings.Contains(red, "/webhooks/111/"+redactedURLValue+"/messages/222") {
		t.Fatalf("redactedURL(%q) = %q, unexpected path", raw, red)
	}

	// Percent-encoded marker segment (%77ebhooks) must still redact the token.
	encMarker := "https://discord.com/api/v10/%77ebhooks/111/secret-token/messages/222"
	redEnc := redactedURL(encMarker)
	if strings.Contains(redEnc, "secret-token") {
		t.Fatalf("redactedURL(%q) = %q, leaked token after percent-encoded marker", encMarker, redEnc)
	}
	if !strings.Contains(redEnc, "/111/"+redactedURLValue+"/messages/222") {
		t.Fatalf("redactedURL(%q) = %q, missing redacted token", encMarker, redEnc)
	}
}

func TestRatelimitBucketKeysUnchanged(t *testing.T) {
	if got, want := EndpointMessageReaction("123", "", "", ""), EndpointAPI+"channels/123/messages//reactions//"; got != want {
		t.Fatalf("reaction bucket key = %q, want %q", got, want)
	}
	if got, want := EndpointGuildMember("123", ""), EndpointAPI+"guilds/123/members/"; got != want {
		t.Fatalf("guild member bucket key = %q, want %q", got, want)
	}
	if got, want := EndpointInvite(""), EndpointAPI+"invites/"; got != want {
		t.Fatalf("invite bucket key = %q, want %q", got, want)
	}
}

func FuzzPathSegment(f *testing.F) {
	for _, p := range pathInjectionPayloads {
		f.Add(p.value)
	}
	f.Add("@me")
	f.Add("@original")
	f.Add("👍")
	f.Add("%F0%9F%91%8D")
	f.Add("#\uFE0F\u20E3")
	f.Add("hello:123456789")
	f.Add("player/one ?#%+")

	baseInvite := EndpointInvite("111111111111111111")
	baseMember := EndpointGuildMember("111111111111111111", "222222222222222222")
	baseReaction := EndpointMessageReaction("111111111111111111", "222222222222222222", "333333333333333333", "@me")
	baseWebhook := EndpointWebhookToken("111111111111111111", "222222222222222222")
	baseIdentity := EndpointApplicationIdentityProfile("111111111111111111", "222222222222222222", "333333333333333333")

	f.Fuzz(func(t *testing.T, input string) {
		if input == "" {
			return
		}
		checks := []struct {
			name   string
			base   string
			got    string
			segIdx int
		}{
			{"EndpointInvite", baseInvite, EndpointInvite(input), 4},
			{"EndpointGuildMember", baseMember, EndpointGuildMember("111111111111111111", input), 6},
			{"EndpointMessageReaction", baseReaction, EndpointMessageReaction("111111111111111111", "222222222222222222", input, "@me"), 8},
			{"EndpointWebhookToken", baseWebhook, EndpointWebhookToken("111111111111111111", input), 5},
			{"EndpointApplicationIdentityProfile", baseIdentity, EndpointApplicationIdentityProfile("111111111111111111", "222222222222222222", input), 8},
		}
		for _, c := range checks {
			if reason := checkRawURLRouteInvariants(c.base, c.got, c.segIdx, false); reason != "" {
				t.Fatalf("%s(%q) violated route invariant: %s", c.name, input, reason)
			}
		}
	})
}
