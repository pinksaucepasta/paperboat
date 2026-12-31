package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/nativeprivateaccess"
)

// LAN service and exit grant requests reach the resolver with their service and target; refused shapes never do, and
// each denial has its own code (port_not_allowed is the client's "No access" page).
func TestNativePrivateGrantLANKindsAndDenialCodes(t *testing.T) {
	signer, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var got nativeprivateaccess.Request
	var result error
	service := &nativeprivateaccess.Service{Signer: signer, Issuer: "https://api.example.test", Resolver: nativePrivateResolverFunc(func(_ context.Context, r nativeprivateaccess.Request) (nativeprivateaccess.Target, error) {
		got = r
		return nativeprivateaccess.Target{}, result
	})}
	post := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/v1/native-private-access/grants", strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "user_lan"}, Client: &auth.ClientPrincipal{SessionID: "session_lan"}}))
		w := httptest.NewRecorder()
		nativePrivateGrant(service).ServeHTTP(w, r)
		return w
	}
	const op = `"operation_id":"operation_10000000-0000-4000-8000-000000000031","resource_id":"machine_lan","protocol":"tcp"`
	lan := `{` + op + `,"resource_kind":"machine_lan_service","route_id":"tcp:8080","service_id":"pn_nas","target_address":"192.168.1.10:8080"}`
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{nativeprivateaccess.ErrPortNotAllowed, 403, "port_not_allowed"},
		{nativeprivateaccess.ErrServiceNotPublished, 409, "service_not_published"},
		{nativeprivateaccess.ErrDenied, 403, "forbidden"},
		{machineservices.ErrPortBlockedByOwner, 403, "port_blocked_by_owner"},
		{machineservices.ErrPortBlockedByTeam, 403, "port_blocked_by_team"},
	} {
		got, result = nativeprivateaccess.Request{}, c.err
		w := post(lan)
		if w.Code != c.status || !strings.Contains(w.Body.String(), `"code":"`+c.code+`"`) || got.ServiceID != "pn_nas" || got.TargetAddress != "192.168.1.10:8080" || got.ResourceKind != "machine_lan_service" {
			t.Errorf("%v: %d %s, resolver got %+v", c.err, w.Code, w.Body.String(), got)
		}
	}
	udp := strings.NewReplacer(`"protocol":"tcp"`, `"protocol":"udp"`, "tcp:8080", "udp:8080").Replace(lan)
	if w := post(udp); w.Code != 403 || got.RouteID != "udp:8080" || got.Protocol != "udp" {
		t.Errorf("udp: %d %s, resolver got %+v", w.Code, w.Body.String(), got)
	}
	for _, body := range []string{
		strings.Replace(udp, "udp:8080", "tcp:8080", 1), // the route and the protocol disagree
		strings.NewReplacer(`"protocol":"udp"`, `"protocol":"sctp"`, "udp:8080", "sctp:8080").Replace(udp),
		`{` + op + `,"resource_kind":"machine_lan_service","route_id":"tcp:22","service_id":"pn_nas","target_address":"127.0.0.1:22"}`,
		`{` + op + `,"resource_kind":"machine_lan_service","route_id":"tcp:80","service_id":"pn_nas","target_address":"169.254.169.254:80"}`,
		`{` + op + `,"resource_kind":"machine_lan_service","route_id":"tcp:22","target_address":"192.168.1.10:22"}`,
		`{` + op + `,"resource_kind":"machine_exit","route_id":"tcp:443","target_address":"10.0.0.1:443","workspace":"personal"}`,
		`{` + op + `,"resource_kind":"machine_exit","route_id":"tcp:443","target_address":"example.test:443"}`, // whose exit node
		`{` + op + `,"resource_kind":"machine_service","route_id":"tcp:22","target_address":"192.168.1.10:22"}`,
		`{` + op + `,"resource_kind":"machine_tunnel","route_id":"tcp:22"}`,
	} {
		got = nativeprivateaccess.Request{}
		if w := post(body); w.Code != 400 || got.ResourceKind != "" {
			t.Errorf("%s: %d %s, resolver got %+v", body, w.Code, w.Body.String(), got)
		}
	}
}
