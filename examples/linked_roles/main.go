package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/bwmarrin/discordgo"
	"github.com/joho/godotenv"
	"golang.org/x/oauth2"
)

var oauthConfig = oauth2.Config{
	Endpoint: oauth2.Endpoint{
		AuthURL:   "https://discord.com/oauth2/authorize",
		TokenURL:  "https://discord.com/api/oauth2/token",
		AuthStyle: oauth2.AuthStyleInParams,
	},
	Scopes: []string{"identify", "role_connections.write"},
}

var (
	appID        = flag.String("app", "", "Application ID")
	token        = flag.String("token", "", "Application token")
	clientSecret = flag.String("secret", "", "OAuth2 secret")
	redirectURL  = flag.String("redirect", "", "OAuth2 Redirect URL")
)

const flowCookie = "linked_roles_oauth"

func setFlowCookie(w http.ResponseWriter, value string, maxAge int) {
	callback, err := url.Parse(oauthConfig.RedirectURL)
	if err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: flowCookie, Value: value, Path: callback.Path, MaxAge: maxAge,
		HttpOnly: true, Secure: callback.Scheme == "https", SameSite: http.SameSiteLaxMode,
	})
}

func startAuthorization(w http.ResponseWriter, r *http.Request) {
	state, verifier := oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	// This example keeps one pending authorization per browser for ten minutes.
	setFlowCookie(w, state+"."+verifier, 600)
	w.Header().Set("Cache-Control", "no-store")
	authURL := oauthConfig.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))
	http.Redirect(w, r, authURL, http.StatusFound)
}

func exchangeCode(w http.ResponseWriter, r *http.Request) (*oauth2.Token, error) {
	cookie, err := r.Cookie(flowCookie)
	if err != nil {
		return nil, err
	}
	state, verifier, ok := strings.Cut(cookie.Value, ".")
	q := r.URL.Query()
	if !ok || state == "" || verifier == "" || q.Get("state") != state || q.Get("code") == "" {
		return nil, fmt.Errorf("invalid OAuth2 callback")
	}
	setFlowCookie(w, "", -1)
	return oauthConfig.Exchange(r.Context(), q.Get("code"), oauth2.VerifierOption(verifier))
}

func main() {
	flag.Parse()
	godotenv.Load()
	oauthConfig.ClientID = *appID
	oauthConfig.ClientSecret = *clientSecret
	oauthConfig.RedirectURL, _ = url.JoinPath(*redirectURL, "/linked-roles-callback")

	s, _ := discordgo.New("Bot " + *token)

	_, err := s.ApplicationRoleConnectionMetadataUpdate(*appID, []*discordgo.ApplicationRoleConnectionMetadata{
		{
			Type:                     discordgo.ApplicationRoleConnectionMetadataIntegerGreaterThanOrEqual,
			Key:                      "loc",
			Name:                     "Lines of Code",
			NameLocalizations:        map[discordgo.Locale]string{},
			Description:              "Total lines of code written",
			DescriptionLocalizations: map[discordgo.Locale]string{},
		},
		{
			Type:                     discordgo.ApplicationRoleConnectionMetadataBooleanEqual,
			Key:                      "gopher",
			Name:                     "Gopher",
			NameLocalizations:        map[discordgo.Locale]string{},
			Description:              "Writes in Go",
			DescriptionLocalizations: map[discordgo.Locale]string{},
		},
		{
			Type:                     discordgo.ApplicationRoleConnectionMetadataDatetimeGreaterThanOrEqual,
			Key:                      "first_line",
			Name:                     "First line written",
			NameLocalizations:        map[discordgo.Locale]string{},
			Description:              "Days since the first line of code",
			DescriptionLocalizations: map[discordgo.Locale]string{},
		},
	})
	if err != nil {
		panic(err)
	}

	fmt.Println("Updated application metadata")
	http.HandleFunc("/linked-roles", startAuthorization)
	http.HandleFunc("/linked-roles-callback", func(w http.ResponseWriter, r *http.Request) {
		tokens, err := exchangeCode(w, r)
		if err != nil {
			http.Error(w, "OAuth2 authorization failed", http.StatusBadRequest)
			return
		}

		// Construct a temporary session with user's OAuth2 access_token.
		ts, _ := discordgo.New("Bearer " + tokens.AccessToken)

		// Retrive the user data.
		u, err := ts.User("@me")
		if err != nil {
			w.Write([]byte(err.Error()))
			return
		}

		// Fetch external metadata...
		// NOTE: Hardcoded for the sake of the example.
		metadata := map[string]string{
			"gopher":     "1", // 1 for true, 0 for false
			"loc":        "10000",
			"first_line": "1970-01-01", // YYYY-MM-DD
		}

		// And submit it back to discord.
		_, err = ts.UserApplicationRoleConnectionUpdate(*appID, &discordgo.ApplicationRoleConnection{
			PlatformName:     "Discord Gophers",
			PlatformUsername: u.Username,
			Metadata:         metadata,
		})
		if err != nil {
			w.Write([]byte(err.Error()))
			return
		}

		// Retrieve it to check if everything is ok.
		info, err := ts.UserApplicationRoleConnection(*appID)
		if err != nil {
			w.Write([]byte(err.Error()))
			return
		}
		jsonMetadata, _ := json.Marshal(info.Metadata)
		// And show it to the user.
		w.Write([]byte(fmt.Sprintf("Your updated metadata is: %s", jsonMetadata)))
	})
	http.ListenAndServe(":8010", nil)
}
