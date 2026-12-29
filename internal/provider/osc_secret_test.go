package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	osaasclient "github.com/EyevinnOSC/client-go"
)

// secretServer is the /mysecrets part of the deploy manager.
type secretServer struct {
	mu      sync.Mutex
	secrets map[string]string // "service/name" to value
	refuse  map[string]int    // "METHOD service" to the status it is answered with
}

func (s *secretServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	// The real one, Fastify, can refuse this before it gets to the route.
	if len(body) == 0 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"Body cannot be empty when content-type is set to 'application/json'"}`))
		return
	}
	serviceID, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/mysecrets/"), "/")
	if status, ok := s.refuse[r.Method+" "+serviceID]; ok {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"reason":"refused"}`))
		return
	}
	switch r.Method {
	case http.MethodPost:
		var in struct{ SecretName, SecretData string }
		_ = json.Unmarshal(body, &in)
		s.secrets[serviceID+"/"+in.SecretName] = in.SecretData
	case http.MethodDelete:
		delete(s.secrets, serviceID+"/"+name)
	case http.MethodGet:
		out := []map[string]string{}
		for k := range s.secrets {
			if svc, n, _ := strings.Cut(k, "/"); svc == serviceID {
				out = append(out, map[string]string{"secretName": n, "secretData": "***"})
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}
}

func (s *secretServer) stored() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for k, v := range s.secrets {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

func secretTest(t *testing.T) (*secretServer, *SecretResource) {
	t.Helper()
	interval := readInterval
	readInterval = time.Millisecond
	t.Cleanup(func() { readInterval = interval })
	s := &secretServer{secrets: map[string]string{}, refuse: map[string]int{}}
	return s, &SecretResource{osaasContext: deployManager(t, s)}
}

// newRun is the resource in a later terraform run, which is a new provider process.
func newRun(r *SecretResource) *SecretResource {
	c := r.osaasContext
	return &SecretResource{osaasContext: &osaasclient.Context{PersonalAccessToken: c.PersonalAccessToken, Environment: c.Environment}}
}

func secretModel(value string, services ...string) *SecretResourceModel {
	ids := []types.String{}
	for _, s := range services {
		ids = append(ids, types.StringValue(s))
	}
	return &SecretResourceModel{ServiceIds: ids, SecretName: types.StringValue("key"),
		SecretValue: types.StringValue(value), Ref: types.StringValue("{{secrets.key}}")}
}

func secretSchema() schema.Schema {
	var sr resource.SchemaResponse
	(&SecretResource{}).Schema(context.Background(), resource.SchemaRequest{}, &sr)
	return sr.Schema
}

func secretState(t *testing.T, m *SecretResourceModel) tfsdk.State {
	t.Helper()
	ctx := context.Background()
	s := secretSchema()
	state := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
	if m != nil {
		if d := state.Set(ctx, m); d.HasError() {
			t.Fatalf("set state: %v", d)
		}
	}
	return state
}

func secretPlan(t *testing.T, m *SecretResourceModel) tfsdk.Plan {
	s := secretState(t, m)
	return tfsdk.Plan{Schema: s.Schema, Raw: s.Raw}
}

// got reads a state back, or nil if the resource is not in it.
func got(t *testing.T, state tfsdk.State) *SecretResourceModel {
	t.Helper()
	if state.Raw.IsNull() {
		return nil
	}
	var m SecretResourceModel
	if d := state.Get(context.Background(), &m); d.HasError() {
		t.Fatalf("get state: %v", d)
	}
	return &m
}

func create(t *testing.T, r *SecretResource, m *SecretResourceModel) *resource.CreateResponse {
	resp := &resource.CreateResponse{State: secretState(t, nil)}
	r.Create(context.Background(), resource.CreateRequest{Plan: secretPlan(t, m)}, resp)
	return resp
}

func update(t *testing.T, r *SecretResource, from, to *SecretResourceModel) *resource.UpdateResponse {
	// The framework starts the response from the prior state.
	resp := &resource.UpdateResponse{State: secretState(t, from)}
	r.Update(context.Background(), resource.UpdateRequest{State: secretState(t, from), Plan: secretPlan(t, to)}, resp)
	return resp
}

func destroy(t *testing.T, r *SecretResource, m *SecretResourceModel) *resource.DeleteResponse {
	resp := &resource.DeleteResponse{State: secretState(t, m)}
	r.Delete(context.Background(), resource.DeleteRequest{State: secretState(t, m)}, resp)
	return resp
}

func read(t *testing.T, r *SecretResource, m *SecretResourceModel) *resource.ReadResponse {
	resp := &resource.ReadResponse{State: secretState(t, m)}
	r.Read(context.Background(), resource.ReadRequest{State: secretState(t, m)}, resp)
	return resp
}

func ids(m *SecretResourceModel) string {
	var out []string
	for _, id := range m.ServiceIds {
		out = append(out, id.ValueString())
	}
	return strings.Join(out, ",")
}

func wantStored(t *testing.T, s *secretServer, want ...string) {
	t.Helper()
	if stored := s.stored(); !slices.Equal(stored, want) {
		t.Errorf("stored = %v, want %v", stored, want)
	}
}

func TestSecretCreateAndDestroy(t *testing.T) {
	s, r := secretTest(t)
	m := secretModel("v1", "a", "b")
	if resp := create(t, r, m); resp.Diagnostics.HasError() {
		t.Fatalf("create: %v", resp.Diagnostics)
	}
	wantStored(t, s, "a/key=v1", "b/key=v1")

	resp := destroy(t, newRun(r), m)
	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() > 0 {
		t.Fatalf("destroy: %v", resp.Diagnostics)
	}
	wantStored(t, s)

	// A secret that is already gone is answered with success.
	if resp := destroy(t, newRun(r), m); resp.Diagnostics.HasError() {
		t.Errorf("destroy again: %v", resp.Diagnostics)
	}
}

func TestSecretCreateRefused(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError} {
		s, r := secretTest(t)
		s.refuse["POST a"] = status
		resp := create(t, r, secretModel("v1", "a"))
		if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics[0].Detail(), `service "a"`) {
			t.Errorf("%d: diagnostics = %v, want an error naming the service", status, resp.Diagnostics)
		}
		if got(t, resp.State) != nil {
			t.Errorf("%d: nothing was stored, so nothing should be in the state", status)
		}
	}

	s, r := secretTest(t)
	s.refuse["POST b"] = http.StatusForbidden
	resp := create(t, r, secretModel("v1", "a", "b"))
	if m := got(t, resp.State); !resp.Diagnostics.HasError() || m == nil || ids(m) != "a" {
		t.Errorf("partial create: state = %v, diagnostics %v", m, resp.Diagnostics)
	}
}

func TestSecretDestroyRefused(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError} {
		s, r := secretTest(t)
		m := secretModel("v1", "a", "b")
		create(t, r, m)
		s.refuse["DELETE a"] = status
		resp := destroy(t, newRun(r), m)
		if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics[0].Detail(), `service "a"`) {
			t.Errorf("%d: diagnostics = %v, want an error naming the service", status, resp.Diagnostics)
		}
		if got(t, resp.State) == nil {
			t.Errorf("%d: the resource left the state", status)
		}
		wantStored(t, s, "a/key=v1") // b was still tried
		if m := got(t, resp.State); m != nil && ids(m) != "a" {
			t.Errorf("%d: state = %s, want only the service that refused", status, ids(m))
		}
	}
}

// Under create_before_destroy the new resource is created before the old one is deleted,
// both under the same name.
func TestSecretReplacedCreateBeforeDestroy(t *testing.T) {
	s, r := secretTest(t)
	old := secretModel("v1", "a", "b")
	create(t, r, old)

	run := newRun(r)
	create(t, run, secretModel("v2", "a"))
	resp := destroy(t, run, old)
	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 1 {
		t.Errorf("destroy: %v, want one warning", resp.Diagnostics)
	}
	wantStored(t, s, "a/key=v2")
}

func TestSecretUpdate(t *testing.T) {
	s, r := secretTest(t)
	old := secretModel("v1", "a", "b")
	create(t, r, old)

	resp := update(t, newRun(r), old, secretModel("v2", "b", "c"))
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %v", resp.Diagnostics)
	}
	wantStored(t, s, "b/key=v2", "c/key=v2")
	if m := got(t, resp.State); ids(m) != "b,c" || m.SecretValue.ValueString() != "v2" {
		t.Errorf("state = %s %s", ids(m), m.SecretValue)
	}
}

func TestSecretUpdateRefused(t *testing.T) {
	s, r := secretTest(t)
	old := secretModel("v1", "a", "b")
	create(t, r, old)

	s.refuse["POST b"] = http.StatusInternalServerError
	resp := update(t, newRun(r), old, secretModel("v2", "c", "b"))
	if !resp.Diagnostics.HasError() {
		t.Fatal("a refused write passed")
	}
	// Nothing was deleted, c is tracked, and the value is written again by the next apply.
	wantStored(t, s, "a/key=v1", "b/key=v1", "c/key=v2")
	if m := got(t, resp.State); ids(m) != "a,b,c" || !m.SecretValue.IsNull() {
		t.Errorf("state = %s %s", ids(m), m.SecretValue)
	}

	s, r = secretTest(t)
	create(t, r, old)
	s.refuse["DELETE a"] = http.StatusForbidden
	resp = update(t, newRun(r), old, secretModel("v2", "b"))
	if !resp.Diagnostics.HasError() {
		t.Fatal("a refused delete passed")
	}
	wantStored(t, s, "a/key=v1", "b/key=v2")
	if m := got(t, resp.State); ids(m) != "b,a" {
		t.Errorf("state = %s, want the service that still has the secret", ids(m))
	}
}

// A write that fails without a change of value must not leave the state without one:
// with ignore_changes the next apply would then have nothing to write.
func TestSecretAddServiceRefused(t *testing.T) {
	s, r := secretTest(t)
	old := secretModel("v1", "a")
	create(t, r, old)

	s.refuse["POST b"] = http.StatusInternalServerError
	resp := update(t, newRun(r), old, secretModel("v1", "a", "b"))
	m := got(t, resp.State)
	if !resp.Diagnostics.HasError() || ids(m) != "a" || m.SecretValue.ValueString() != "v1" {
		t.Errorf("state = %s %s, diagnostics %v", ids(m), m.SecretValue, resp.Diagnostics)
	}
}

func TestSecretUpdateWithoutValue(t *testing.T) {
	s, r := secretTest(t)
	old := secretModel("v1", "a")
	create(t, r, old)

	unknown := secretModel("", "a", "b")
	unknown.SecretValue = types.StringNull()
	if resp := update(t, newRun(r), unknown, unknown); !resp.Diagnostics.HasError() {
		t.Error("an update without a value passed")
	}
	wantStored(t, s, "a/key=v1")
}

// A failed delete under create_before_destroy leaves a deposed object, which a later run
// deletes without writing. It must not reach the secret the replacement holds.
func TestSecretDeposedAfterRefusedDelete(t *testing.T) {
	s, r := secretTest(t)
	old := secretModel("v1", "a", "b")
	create(t, r, old)

	run := newRun(r)
	create(t, run, secretModel("v2", "a"))
	s.refuse["DELETE b"] = http.StatusForbidden
	resp := destroy(t, run, old)
	deposed := got(t, resp.State)
	if !resp.Diagnostics.HasError() || ids(deposed) != "b" {
		t.Fatalf("deposed = %s, diagnostics %v", ids(deposed), resp.Diagnostics)
	}

	delete(s.refuse, "DELETE b")
	if resp := destroy(t, newRun(r), deposed); resp.Diagnostics.HasError() {
		t.Fatalf("destroy deposed: %v", resp.Diagnostics)
	}
	wantStored(t, s, "a/key=v2")
}

func TestSecretRead(t *testing.T) {
	s, r := secretTest(t)
	m := secretModel("v1", "a", "b")
	create(t, r, m)

	if resp := read(t, r, m); resp.Diagnostics.HasError() || ids(got(t, resp.State)) != "a,b" {
		t.Errorf("read: %v", resp.Diagnostics)
	}
	delete(s.secrets, "a/key")
	if resp := read(t, r, m); resp.Diagnostics.HasError() || ids(got(t, resp.State)) != "b" {
		t.Errorf("removed from a: %v", resp.Diagnostics)
	}
	delete(s.secrets, "b/key")
	if resp := read(t, r, m); resp.Diagnostics.HasError() || got(t, resp.State) != nil {
		t.Errorf("removed everywhere: the resource should leave the state (%v)", resp.Diagnostics)
	}

	s.refuse["GET a"] = http.StatusForbidden
	s.refuse["GET b"] = http.StatusForbidden
	if resp := read(t, r, m); resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 2 || ids(got(t, resp.State)) != "a,b" {
		t.Errorf("may not list: %v", resp.Diagnostics)
	}
	s.refuse["GET a"] = http.StatusInternalServerError
	if resp := read(t, r, m); !resp.Diagnostics.HasError() || ids(got(t, resp.State)) != "a,b" {
		t.Errorf("failed list: %v", resp.Diagnostics)
	}
}

func TestSecretReplacedOnlyByName(t *testing.T) {
	s := secretSchema()
	if n := len(s.Attributes["secret_value"].(schema.StringAttribute).PlanModifiers); n != 0 {
		t.Errorf("secret_value has %d plan modifiers; replacing on a change would delete under create_before_destroy", n)
	}
	if n := len(s.Attributes["service_ids"].(schema.ListAttribute).PlanModifiers); n != 0 {
		t.Errorf("service_ids has %d plan modifiers", n)
	}
	if n := len(s.Attributes["secret_name"].(schema.StringAttribute).PlanModifiers); n != 1 {
		t.Errorf("secret_name has %d plan modifiers, want replacement", n)
	}
}
