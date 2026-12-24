//go:build linux

package mobile

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// service.publish sends the console's New service request, naming an unnamed device after its address; exit.offer
// sends the offer. A refusal reads as the server's reason, and nothing incomplete leaves the phone.
func TestPublishAndExitOfferSendTheConsolesRequests(t *testing.T) {
	var sent, refusal string
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sent = r.Method + " " + r.URL.Path + " " + strings.TrimSpace(string(raw))
		if refusal != "" {
			refuse(w, http.StatusConflict, refusal)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"name":"host-20","fqdn":"host-20.nas.example.test","offered":true}}`)
	})
	for _, test := range []struct{ method, args, want string }{
		{"service.publish", `{"machineId":"mch_1","kind":"port","name":"jellyfin","port":8096,"target":"","ports":""}`,
			`POST /v1/services {"machine_id":"mch_1","name":"jellyfin","kind":"port","port":8096,"scope":"machine"}`},
		{"service.publish", `{"machineId":"mch_1","kind":"host","name":"","port":0,"target":"192.168.1.20","ports":"22,80"}`,
			`POST /v1/services {"machine_id":"mch_1","name":"host-20","kind":"host","target":"192.168.1.20","ports":"22,80"}`},
		{"exit.offer", `{"machineId":"mch_1","offered":true}`, `PUT /v1/machines/mch_1/exit-node {"offered":true}`},
		{"exit.offer", `{"machineId":"mch_1","offered":false}`, `PUT /v1/machines/mch_1/exit-node {"offered":false}`},
	} {
		out, err := c.Call(test.method, test.args)
		if err != nil || sent != test.want {
			t.Errorf("%s %s = %v; sent %q, want %q", test.method, test.args, err, sent, test.want)
		}
		if test.method == "service.publish" && !strings.Contains(out, `"host-20.nas.example.test"`) {
			t.Errorf("publish answered %q, want the address", out)
		}
	}
	sent = ""
	for method, args := range map[string]string{"service.publish": `{"machineId":"mch_1","kind":"port","port":80}`, "exit.offer": `{"machineId":"mch_1"}`} {
		if code := callCode(c, method, args); code != "invalid_request" || sent != "" {
			t.Errorf("%s %s = %q (sent %q), want invalid_request and nothing sent", method, args, code, sent)
		}
	}
	refusal = "name_is_machine"
	_, err := c.Call("service.publish", `{"machineId":"mch_1","kind":"port","name":"nas","port":80}`)
	if err == nil || !strings.Contains(err.Error(), "A machine already has this name") {
		t.Errorf("refusal = %v, want its reason", err)
	}
}
