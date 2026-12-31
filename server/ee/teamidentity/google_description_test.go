package teamidentity

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/ee/settings"
)

// googleDescription is what counts here of Google's own description of the Directory API. testdata/google_directory_v1.json is
// that part of googleDescriptionURL; TestGoogleDescriptionIsCurrent compares the two.
type googleDescription struct {
	Resources map[string]struct {
		Methods map[string]googleMethod `json:"methods"`
	} `json:"resources"`
	Schemas map[string]struct {
		Properties map[string]googleField `json:"properties"`
	} `json:"schemas"`
	Parameters map[string]googleField `json:"parameters"` // of every method
}

type googleMethod struct {
	Path       string                 `json:"path"`
	HTTPMethod string                 `json:"httpMethod"`
	Scopes     []string               `json:"scopes"`
	Parameters map[string]googleField `json:"parameters"`
	Response   googleField            `json:"response"`
}

type googleField struct {
	Type    string       `json:"type"`
	Maximum string       `json:"maximum"`
	Ref     string       `json:"$ref"`
	Items   *googleField `json:"items"`
}

const googleDescriptionURL = "https://www.googleapis.com/discovery/v1/apis/admin/directory_v1/rest"

func readGoogleDescription(t *testing.T) (d googleDescription) {
	t.Helper()
	raw, err := os.ReadFile("testdata/google_directory_v1.json")
	if err == nil {
		err = json.Unmarshal(raw, &d)
	}
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestGoogleDescriptionIsCurrent(t *testing.T) {
	if os.Getenv("PAPERBOAT_TEST_GOOGLE_DISCOVERY") == "" {
		t.Skip("PAPERBOAT_TEST_GOOGLE_DISCOVERY: asks Google")
	}
	answer, err := (&http.Client{Timeout: time.Minute}).Get(googleDescriptionURL)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	var now googleDescription
	if err := json.NewDecoder(answer.Body).Decode(&now); err != nil || answer.StatusCode != http.StatusOK {
		t.Fatal(answer.Status, err)
	}
	ours := readGoogleDescription(t)
	same := func(what string, ours, now any) {
		if !reflect.DeepEqual(ours, now) {
			t.Errorf("Google describes %s otherwise now:\n%+v\nin testdata:\n%+v", what, now, ours)
		}
	}
	for name, r := range ours.Resources {
		for method, m := range r.Methods {
			same(name+"."+method, m, now.Resources[name].Methods[method])
		}
	}
	for name, s := range ours.Schemas {
		for field, f := range s.Properties { // a new field of Google's changes nothing here
			got := now.Schemas[name].Properties[field]
			if f.Items == nil {
				got.Items = nil
			}
			same(name+"."+field, f, got)
		}
	}
	same("fields", ours.Parameters["fields"], now.Parameters["fields"])
}

// method is the method a request asks, or an error that says what of the request Google does not know.
func (d googleDescription) method(r *http.Request, scopes []string) (googleMethod, error) {
	for name, resource := range d.Resources {
		m := resource.Methods["list"]
		pattern := regexp.MustCompile(`\\\{\w+\\\}`).ReplaceAllString(regexp.QuoteMeta("/"+m.Path), `[^/]+`)
		if r.Method != m.HTTPMethod || !regexp.MustCompile("^"+pattern+"$").MatchString(r.URL.Path) {
			continue
		}
		if !slices.ContainsFunc(scopes, func(s string) bool { return slices.Contains(m.Scopes, s) }) {
			return m, fmt.Errorf("none of the scopes %v opens %s", scopes, name)
		}
		for key, values := range r.URL.Query() {
			p, ok := m.Parameters[key]
			if !ok {
				p, ok = d.Parameters[key]
			}
			value := values[0]
			switch {
			case !ok || len(values) != 1:
				return m, fmt.Errorf("%s has no parameter %s", name, key)
			case p.Type == "integer":
				n, err := strconv.Atoi(value)
				limit, _ := strconv.Atoi(p.Maximum)
				if limit == 0 {
					limit = 200 // said in words only, for groups and members
				}
				if err != nil || n < 1 || n > limit {
					return m, fmt.Errorf("%s: %s=%s", name, key, value)
				}
			case p.Type == "boolean" && value != "true" && value != "false":
				return m, fmt.Errorf("%s: %s=%s", name, key, value)
			}
		}
		return m, nil
	}
	return googleMethod{}, fmt.Errorf("Google has no %s %s", r.Method, r.URL.Path)
}

// answers says what of an answer Google would not send, by name and by type.
func (d googleDescription) answers(schema string, answer map[string]any) error {
	for key, value := range answer {
		f, ok := d.Schemas[schema].Properties[key]
		if !ok {
			return fmt.Errorf("%s has no field %s", schema, key)
		}
		fits := true
		switch v := value.(type) {
		case string:
			fits = f.Type == "string"
		case bool:
			fits = f.Type == "boolean"
		case []any:
			if fits = f.Type == "array" && f.Items != nil; fits {
				for _, one := range v {
					if err := d.answers(f.Items.Ref, one.(map[string]any)); err != nil {
						return err
					}
				}
			}
		default:
			fits = false
		}
		if !fits {
			return fmt.Errorf("%s.%s is %s, not %T", schema, key, f.Type, value)
		}
	}
	return nil
}

var googleFieldsPattern = regexp.MustCompile(`^(?:(nextPageToken),)?(\w+)\(([\w,]+)\)$`)

// asked leaves in an answer what the request's `fields` names, as Google does, and refuses a name that Google does not know.
func (d googleDescription) asked(m googleMethod, fields string, answer map[string]any) (map[string]any, error) {
	want := googleFieldsPattern.FindStringSubmatch(fields)
	if want == nil {
		return nil, fmt.Errorf("fields=%s", fields)
	}
	list, ok := d.Schemas[m.Response.Ref].Properties[want[2]]
	if !ok || list.Items == nil {
		return nil, fmt.Errorf("fields=%s: %s has no list %s", fields, m.Response.Ref, want[2])
	}
	names, out := strings.Split(want[3], ","), map[string]any{}
	for _, name := range names {
		if _, ok := d.Schemas[list.Items.Ref].Properties[name]; !ok {
			return nil, fmt.Errorf("fields=%s: %s has no field %s", fields, list.Items.Ref, name)
		}
	}
	if token, more := answer["nextPageToken"]; more && want[1] != "" {
		out["nextPageToken"] = token
	}
	var kept []any
	all, _ := answer[want[2]].([]any)
	for _, one := range all {
		item := map[string]any{}
		for _, name := range names {
			if v, ok := one.(map[string]any)[name]; ok {
				item[name] = v
			}
		}
		kept = append(kept, item)
	}
	if kept != nil { // Google leaves an empty list out
		out[want[2]] = kept
	}
	return out, nil
}

// The way to a token as https://developers.google.com/identity/protocols/oauth2/service-account describes it, and what Google
// says when it gives none or refuses a question: a refusal is shown to the admin, a limit or an outage goes away by itself.
func TestGoogleKeyExchangeAndRefusals(t *testing.T) {
	file := googleKeyFile(t)
	key, err := readGoogleKey(file)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode([]byte(key.PrivateKey))
	private, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	var tokenStatus, status int
	var tokenBody, body string
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/token" {
			if r.Header.Get("Authorization") != "Bearer t" {
				t.Errorf("asked without the token")
			}
			w.WriteHeader(status)
			fmt.Fprint(w, body)
			return
		}
		parts := strings.Split(r.PostFormValue("assertion"), ".")
		if r.PostFormValue("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || len(parts) != 3 {
			t.Errorf("token request: %v", r.PostForm)
			return
		}
		var header struct{ Alg, Typ, Kid string }
		var claims struct {
			Iss, Scope, Aud, Sub string
			Iat, Exp             int64
		}
		for i, into := range []any{&header, &claims} {
			raw, err := base64.RawURLEncoding.DecodeString(parts[i])
			if err != nil || json.Unmarshal(raw, into) != nil {
				t.Errorf("token request part %d: %v %s", i, err, raw)
			}
		}
		signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err := rsa.VerifyPKCS1v15(&private.(*rsa.PrivateKey).PublicKey, crypto.SHA256, sum[:], signature); err != nil {
			t.Errorf("signature: %v", err)
		}
		if header.Alg != "RS256" || header.Typ != "JWT" || header.Kid != key.ID {
			t.Errorf("header: %+v", header)
		}
		if claims.Iss != key.Email || claims.Aud != server.URL+"/token" || claims.Scope != strings.Join(googleScopes, " ") || claims.Exp <= claims.Iat || claims.Exp-claims.Iat > 3600 {
			t.Errorf("claims: %+v", claims)
		}
		if claims.Sub != "" && claims.Sub != key.Email {
			t.Errorf("the key acts as %s", claims.Sub)
		}
		w.WriteHeader(tokenStatus)
		fmt.Fprint(w, tokenBody)
	}))
	t.Cleanup(server.Close)
	google := Google{GoogleDirectory: settings.GoogleDirectory{BaseURL: server.URL, TokenURL: server.URL + "/token"}, HTTP: server.Client()}
	const good = `{"access_token":"t","token_type":"Bearer","expires_in":3599}`
	apiError := func(code int, reason, message string) string {
		return fmt.Sprintf(`{"error":{"code":%d,"message":%q,"errors":[{"message":%[2]q,"domain":"global","reason":%q}]}}`, code, message, reason)
	}
	for name, c := range map[string]struct {
		tokenStatus int
		token       string
		status      int
		body        string
		says        string // of a refusal; empty: it goes away by itself
	}{
		"key deleted":         {400, `{"error":"invalid_grant","error_description":"Invalid JWT Signature."}`, 0, "", "key is not valid"},
		"account deleted":     {400, `{"error":"invalid_grant","error_description":"Invalid grant: account not found"}`, 0, "", "key is not valid"},
		"missing consent":     {401, `{"error":"unauthorized_client","error_description":"Client is unauthorized to retrieve access tokens using this method, or client not authorized for any of the scopes requested."}`, 0, "", "Client is unauthorized"},
		"unknown scope":       {400, `{"error":"invalid_scope","error_description":"Invalid OAuth scope or ID token audience provided."}`, 0, "", "Invalid OAuth scope"},
		"too many tokens":     {429, `{"error":"rate_limit_exceeded"}`, 0, "", ""},
		"token outage":        {503, `<html>`, 0, "", ""},
		"wrong scope":         {200, good, 403, apiError(403, "insufficientPermissions", "Request had insufficient authentication scopes."), "insufficient authentication scopes"},
		"no admin role":       {200, good, 403, apiError(403, "forbidden", "Not Authorized to access this resource/API"), "Not Authorized"},
		"the API is off":      {200, good, 403, apiError(403, "accessNotConfigured", "Admin SDK API has not been used in project 1 before or it is disabled."), "Admin SDK API"},
		"domain not theirs":   {200, good, 404, apiError(404, "notFound", "Domain not found."), "Domain not found"},
		"too many requests":   {200, good, 429, apiError(429, "rateLimitExceeded", "Quota exceeded"), ""},
		"too many, as a 403":  {200, good, 403, apiError(403, "userRateLimitExceeded", "User Rate Limit Exceeded"), ""},
		"the day's are spent": {200, good, 403, apiError(403, "quotaExceeded", "Quota exceeded"), ""},
		"outage":              {200, good, 503, apiError(503, "backendError", "Service unavailable. Please try again"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			tokenStatus, tokenBody, status, body = c.tokenStatus, c.token, c.status, c.body
			err := google.session(context.Background(), key).try(context.Background(), "example.test")
			var refused *GoogleRefused
			if err == nil || errors.As(err, &refused) != (c.says != "") {
				t.Fatalf("%v", err)
			}
			if c.says != "" && !strings.Contains(refused.Reason, c.says) {
				t.Fatalf("it says %q", refused.Reason)
			}
		})
	}
}
