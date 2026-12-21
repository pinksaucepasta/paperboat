package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/shared/devicetype"
)

// The OpenAPI enums for the device type are the shared list, so the console and the app read the one list from the
// spec: Machine.device_type and device_type_detected (plus "" for unknown), Machine.device_type_override (plus null
// for Automatic), the PATCH body's device_type (plus "" for Automatic).
func TestOpenAPIDeviceTypeEnumsEqualSharedList(t *testing.T) {
	raw, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths      map[string]map[string]json.RawMessage
		Components struct{ Schemas map[string]map[string]any }
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	enumOf := func(schema any, extra any) []string {
		t.Helper()
		values, _ := schema.(map[string]any)["enum"].([]any)
		var ids []string
		sawExtra := false
		for _, v := range values {
			if v == extra {
				sawExtra = true
			} else if s, ok := v.(string); ok {
				ids = append(ids, s)
			} else {
				t.Fatalf("unexpected enum value %v", v)
			}
		}
		if !sawExtra {
			t.Fatalf("enum %v lacks %v", values, extra)
		}
		return ids
	}
	machine := doc.Components.Schemas["Machine"]["properties"].(map[string]any)
	var patch struct {
		RequestBody struct {
			Content map[string]struct{ Schema map[string]any }
		}
	}
	if err := json.Unmarshal(doc.Paths["/v1/machines/{machine_id}"]["patch"], &patch); err != nil {
		t.Fatal(err)
	}
	body := patch.RequestBody.Content["application/json"].Schema
	for name, got := range map[string][]string{
		"Machine.device_type":          enumOf(machine["device_type"], ""),
		"Machine.device_type_detected": enumOf(machine["device_type_detected"], ""),
		"Machine.device_type_override": enumOf(machine["device_type_override"], nil),
		"PATCH device_type":            enumOf(body["properties"].(map[string]any)["device_type"], ""),
	} {
		if !slices.Equal(got, devicetype.All) {
			t.Errorf("%s enum = %v, want devicetype.All = %v", name, got, devicetype.All)
		}
	}
	required, _ := doc.Components.Schemas["Machine"]["required"].([]any)
	for _, field := range []string{"device_type", "device_type_detected", "device_type_override"} {
		if !slices.Contains(required, any(field)) {
			t.Errorf("Machine.%s must be required: the server always sends it", field)
		}
	}
	if _, stillRequired := body["required"]; stillRequired || body["minProperties"] != float64(1) {
		t.Errorf("PATCH body takes alias and device_type, each optional, at least one: %v", body)
	}
}

func patchMachine(handler http.HandlerFunc, user, machine, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPatch, "/v1/machines/"+machine, strings.NewReader(body))
	request.SetPathValue("machine_id", machine)
	request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: user}}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// Bodies the handler refuses before it touches the service: nothing is read or written for them.
func TestUserMachinePatchRefusesBadBodies(t *testing.T) {
	handler := userMachineRename(nil)
	for name, tc := range map[string]struct{ body, code string }{
		"empty object":        {`{}`, "invalid_request"},
		"null type with name": {`{"alias":"ok","device_type":null}`, "invalid_request"},
		"null name":           {`{"alias":null,"device_type":"phone"}`, "invalid_request"},
		"nulls only":          {`{"alias":null,"device_type":null}`, "invalid_request"},
		"number":              {`{"device_type":3}`, "invalid_request"},
		"unknown field":       {`{"alias":"ok","colour":"red"}`, "validation_failed"},
		"trailing json":       {`{"alias":"ok"} {}`, "validation_failed"},
		"not json":            {`nope`, "validation_failed"},
		"unlisted type":       {`{"device_type":"quantum-toaster"}`, "invalid_device_type"},
		"wrong case":          {`{"device_type":"Laptop"}`, "invalid_device_type"},
		"unlisted with name":  {`{"alias":"ok","device_type":"vm"}`, "invalid_device_type"},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := patchMachine(handler, "usr_any", "machine_any", tc.body)
			var body ErrorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode %d %s: %v", recorder.Code, recorder.Body.String(), err)
			}
			if recorder.Code != http.StatusBadRequest || body.Error.Code != tc.code {
				t.Fatalf("got %d %q, want 400 %q", recorder.Code, body.Error.Code, tc.code)
			}
		})
	}
}
