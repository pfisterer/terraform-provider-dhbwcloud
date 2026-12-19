package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const cloudsYAML = "clouds:\n  demo:\n    auth:\n      auth_url: https://keystone.example/v3\n      application_credential_id: cred-1\n      application_credential_secret: 's3cret: \"quoted\"'\n    auth_type: v3applicationcredential\n"

type recorded struct {
	Method, Path string
	Body         string
}

// fakeOSMgt answers the three endpoints the ephemeral resource uses and records every request.
type fakeOSMgt struct {
	*httptest.Server
	mu           sync.Mutex
	reqs         []recorded
	configBody   string
	yaml         string
	deleteStatus int
	// listBody and listStatus answer GET /v1/openstack-credentials (the caller's credentials); empty list and 200 by default.
	listBody   string
	listStatus int
}

func newFakeOSMgt(t *testing.T) *fakeOSMgt {
	f := &fakeOSMgt{
		configBody:   `{"openstackCredentials":{"maxTtlHours":24,"authUrl":"https://keystone.example/v3","region":"RegionOne"}}`,
		deleteStatus: http.StatusNoContent,
		yaml:         cloudsYAML,
		listBody:     `[]`,
		listStatus:   http.StatusOK,
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, recorded{r.Method, r.URL.Path, string(b)})
		cfg, del, y, lb, ls := f.configBody, f.deleteStatus, f.yaml, f.listBody, f.listStatus
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer os_mgt_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/config":
			_, _ = w.Write([]byte(cfg))
		case r.Method == "GET" && r.URL.Path == "/v1/openstack-credentials":
			w.WriteHeader(ls)
			_, _ = w.Write([]byte(lb))
		case r.Method == "POST" && r.URL.Path == "/v1/openstack-credentials":
			w.WriteHeader(http.StatusCreated)
			out, _ := json.Marshal(map[string]any{
				"credentials": []map[string]any{{"id": "cred-1", "name": "opentofu-abc", "node_id": "n1", "expires_at": "2026-12-19T14:00:00Z"}},
				"clouds_yaml": y,
			})
			_, _ = w.Write(out)
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/v1/openstack-credentials/"):
			w.WriteHeader(del)
			if del >= 400 {
				_, _ = w.Write([]byte(`{"error":"Die Zugangsdaten wurden nicht gefunden.","code":"not_found"}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeOSMgt) count(method, path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

func (f *fakeOSMgt) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func (f *fakeOSMgt) last(method string) recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.reqs) - 1; i >= 0; i-- {
		if f.reqs[i].Method == method {
			return f.reqs[i]
		}
	}
	return recorded{}
}

type ephemeralHarness struct {
	t   *testing.T
	srv tfprotov6.ProviderServer
	typ tftypes.Type
}

// newHarness configures the real provider (through env) against url and returns a protocol-level handle on the ephemeral resource.
func newHarness(t *testing.T, url, token string) *ephemeralHarness {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DHBW_CLOUD_CREDENTIALS_FILE", "")
	t.Setenv("DHBW_CLOUD_OS_MGT_URL", url)
	t.Setenv("DHBW_CLOUD_OS_MGT_TOKEN", token)
	t.Setenv("DHBW_CLOUD_DNS_TOKEN", "")
	srv, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sch, err := srv.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	es, ok := sch.EphemeralResourceSchemas["dhbwcloud_openstack_credentials"]
	if !ok {
		t.Fatal("ephemeral resource dhbwcloud_openstack_credentials is not registered")
	}
	pt := sch.Provider.ValueType()
	cfg, err := tfprotov6.NewDynamicValue(pt, tftypes.NewValue(pt, map[string]tftypes.Value{
		"os_mgt_url": tftypes.NewValue(tftypes.String, nil), "os_mgt_token": tftypes.NewValue(tftypes.String, nil),
		"dns_url": tftypes.NewValue(tftypes.String, nil), "dns_token": tftypes.NewValue(tftypes.String, nil),
	}))
	if err != nil {
		t.Fatal(err)
	}
	cr, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: &cfg})
	if err != nil || hasError(cr.Diagnostics) {
		t.Fatalf("configure: %v %v", err, cr.Diagnostics)
	}
	return &ephemeralHarness{t: t, srv: srv, typ: es.ValueType()}
}

func hasError(ds []*tfprotov6.Diagnostic) bool {
	for _, d := range ds {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			return true
		}
	}
	return false
}

func (h *ephemeralHarness) config(project string, ttl *int64, name *string) *tfprotov6.DynamicValue {
	str := func(s *string) tftypes.Value {
		if s == nil {
			return tftypes.NewValue(tftypes.String, nil)
		}
		return tftypes.NewValue(tftypes.String, *s)
	}
	ttlV := tftypes.NewValue(tftypes.Number, nil)
	if ttl != nil {
		ttlV = tftypes.NewValue(tftypes.Number, *ttl)
	}
	dv, err := tfprotov6.NewDynamicValue(h.typ, tftypes.NewValue(h.typ, map[string]tftypes.Value{
		"project_id": str(&project), "ttl_hours": ttlV, "name": str(name),
		"auth_url": str(nil), "region": str(nil), "application_credential_id": str(nil),
		"application_credential_secret": str(nil), "expires_at": str(nil),
	}))
	if err != nil {
		h.t.Fatal(err)
	}
	return &dv
}

func (h *ephemeralHarness) validate(cfg *tfprotov6.DynamicValue) []*tfprotov6.Diagnostic {
	r, err := h.srv.ValidateEphemeralResourceConfig(context.Background(), &tfprotov6.ValidateEphemeralResourceConfigRequest{TypeName: "dhbwcloud_openstack_credentials", Config: cfg})
	if err != nil {
		h.t.Fatal(err)
	}
	return r.Diagnostics
}

func (h *ephemeralHarness) open(cfg *tfprotov6.DynamicValue) *tfprotov6.OpenEphemeralResourceResponse {
	r, err := h.srv.OpenEphemeralResource(context.Background(), &tfprotov6.OpenEphemeralResourceRequest{TypeName: "dhbwcloud_openstack_credentials", Config: cfg})
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *ephemeralHarness) close(private []byte) []*tfprotov6.Diagnostic {
	r, err := h.srv.CloseEphemeralResource(context.Background(), &tfprotov6.CloseEphemeralResourceRequest{TypeName: "dhbwcloud_openstack_credentials", Private: private})
	if err != nil {
		h.t.Fatal(err)
	}
	return r.Diagnostics
}

func (h *ephemeralHarness) result(r *tfprotov6.OpenEphemeralResourceResponse) map[string]tftypes.Value {
	v, err := r.Result.Unmarshal(h.typ)
	if err != nil {
		h.t.Fatal(err)
	}
	m := map[string]tftypes.Value{}
	if err := v.As(&m); err != nil {
		h.t.Fatal(err)
	}
	return m
}

func str(t *testing.T, v tftypes.Value) string {
	var s string
	if err := v.As(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEphemeralOpenSendsDefaultsAndReturnsCredential(t *testing.T) {
	f := newFakeOSMgt(t)
	h := newHarness(t, f.URL, "os_mgt_test")
	r := h.open(h.config("node-1", nil, nil))
	if hasError(r.Diagnostics) {
		t.Fatalf("diagnostics: %v", r.Diagnostics)
	}
	var body struct {
		NodeIDs        []string `json:"node_ids"`
		Name           string   `json:"name"`
		ExpiresInHours *int     `json:"expires_in_hours"`
		Ephemeral      bool     `json:"ephemeral"`
	}
	if err := json.Unmarshal([]byte(f.last("POST").Body), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.NodeIDs) != 1 || body.NodeIDs[0] != "node-1" || body.Name != "opentofu" || body.ExpiresInHours == nil || *body.ExpiresInHours != 2 || !body.Ephemeral {
		t.Errorf("request body = %+v", body)
	}
	m := h.result(r)
	for k, want := range map[string]string{
		"auth_url": "https://keystone.example/v3", "region": "RegionOne", "application_credential_id": "cred-1",
		"application_credential_secret": `s3cret: "quoted"`, "expires_at": "2026-12-19T14:00:00Z",
	} {
		if got := str(t, m[k]); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if len(r.Private) == 0 {
		t.Error("no private data for Close")
	}
}

func TestEphemeralSecretIsSensitiveInSchema(t *testing.T) {
	srv, _ := providerserver.NewProtocol6WithError(New("test")())()
	sch, err := srv.GetProviderSchema(context.Background(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	attrs := map[string]*tfprotov6.SchemaAttribute{}
	for _, a := range sch.EphemeralResourceSchemas["dhbwcloud_openstack_credentials"].Block.Attributes {
		attrs[a.Name] = a
	}
	for n, a := range attrs {
		if got, want := a.Sensitive, n == "application_credential_secret"; got != want {
			t.Errorf("%s sensitive = %v", n, got)
		}
	}
	if !attrs["project_id"].Required {
		t.Error("project_id must be required")
	}
	for _, n := range []string{"ttl_hours", "name"} {
		if !attrs[n].Optional {
			t.Errorf("%s must be optional", n)
		}
	}
	for _, n := range []string{"auth_url", "region", "application_credential_id", "application_credential_secret", "expires_at"} {
		if !attrs[n].Computed {
			t.Errorf("%s must be computed", n)
		}
	}
}

func TestEphemeralCustomTTLAndName(t *testing.T) {
	f := newFakeOSMgt(t)
	h := newHarness(t, f.URL, "os_mgt_test")
	ttl, name := int64(6), "ci"
	if r := h.open(h.config("n", &ttl, &name)); hasError(r.Diagnostics) {
		t.Fatal(r.Diagnostics)
	}
	b := f.last("POST").Body
	if !strings.Contains(b, `"expires_in_hours":6`) || !strings.Contains(b, `"name":"ci"`) {
		t.Errorf("body = %s", b)
	}
}

func TestEphemeralCloseDeletesExactlyThatID(t *testing.T) {
	f := newFakeOSMgt(t)
	h := newHarness(t, f.URL, "os_mgt_test")
	r := h.open(h.config("n", nil, nil))
	if ds := h.close(r.Private); len(ds) != 0 {
		t.Errorf("diagnostics: %v", ds)
	}
	if f.count("DELETE", "/v1/openstack-credentials/cred-1") != 1 {
		t.Errorf("requests: %+v", f.reqs)
	}
}

func TestEphemeralCloseNotFoundIsWarning(t *testing.T) {
	f := newFakeOSMgt(t)
	h := newHarness(t, f.URL, "os_mgt_test")
	r := h.open(h.config("n", nil, nil))
	f.mu.Lock()
	f.deleteStatus = http.StatusNotFound
	f.mu.Unlock()
	ds := h.close(r.Private)
	if len(ds) == 0 || hasError(ds) || ds[0].Severity != tfprotov6.DiagnosticSeverityWarning {
		t.Errorf("diagnostics: %v", ds)
	}
}

func TestEphemeralCloseNetworkErrorIsWarning(t *testing.T) {
	f := newFakeOSMgt(t)
	h := newHarness(t, f.URL, "os_mgt_test")
	r := h.open(h.config("n", nil, nil))
	f.Close()
	ds := h.close(r.Private)
	if len(ds) == 0 || hasError(ds) {
		t.Errorf("diagnostics: %v", ds)
	}
}

func TestEphemeralTTLOutOfRangeFailsValidationBeforeAnyCall(t *testing.T) {
	f := newFakeOSMgt(t)
	h := newHarness(t, f.URL, "os_mgt_test")
	for _, v := range []int64{0, -1, 25} {
		v := v
		if !hasError(h.validate(h.config("n", &v, nil))) {
			t.Errorf("ttl_hours = %d passed validation", v)
		}
	}
	for _, v := range []int64{1, 24} {
		v := v
		if hasError(h.validate(h.config("n", &v, nil))) {
			t.Errorf("ttl_hours = %d rejected", v)
		}
	}
	if f.total() != 0 {
		t.Errorf("API was called: %+v", f.reqs)
	}
}

func TestEphemeralConfigReadOncePerProvider(t *testing.T) {
	f := newFakeOSMgt(t)
	h := newHarness(t, f.URL, "os_mgt_test")
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r := h.open(h.config("n", nil, nil)); hasError(r.Diagnostics) {
				t.Error(r.Diagnostics)
			}
		}()
	}
	wg.Wait()
	if n := f.count("GET", "/v1/config"); n != 1 {
		t.Errorf("/v1/config read %d times", n)
	}
	if n := f.count("POST", "/v1/openstack-credentials"); n != 5 {
		t.Errorf("created %d credentials", n)
	}
}

func TestEphemeralFeatureNotEnabled(t *testing.T) {
	f := newFakeOSMgt(t)
	f.configBody = `{}`
	h := newHarness(t, f.URL, "os_mgt_test")
	r := h.open(h.config("n", nil, nil))
	if !hasError(r.Diagnostics) || !strings.Contains(r.Diagnostics[0].Detail+r.Diagnostics[0].Summary, "nicht aktiviert") {
		t.Errorf("diagnostics: %v", r.Diagnostics)
	}
	if f.count("POST", "/v1/openstack-credentials") != 0 {
		t.Error("credential was requested")
	}
}

func TestEphemeralMissingToken(t *testing.T) {
	f := newFakeOSMgt(t)
	h := newHarness(t, f.URL, "")
	r := h.open(h.config("n", nil, nil))
	if !hasError(r.Diagnostics) || !strings.Contains(r.Diagnostics[0].Detail, "os_mgt_token") {
		t.Errorf("diagnostics: %v", r.Diagnostics)
	}
}

func TestEphemeralCreateErrorsAreMapped(t *testing.T) {
	f := newFakeOSMgt(t)
	h := newHarness(t, f.URL, "wrong")
	r := h.open(h.config("n", nil, nil))
	if !hasError(r.Diagnostics) || !strings.Contains(r.Diagnostics[0].Summary, "Token ungültig") {
		t.Errorf("diagnostics: %v", r.Diagnostics)
	}
}

func TestEphemeralMalformedCloudsYAMLNeverLeaksSecretAndDeletes(t *testing.T) {
	for name, y := range map[string]string{
		"malformed":   "clouds:\n  demo:\n    auth:\n      application_credential_secret: TOPSECRET\n      : [broken\n    - x: {\n",
		"no match":    "clouds:\n  demo:\n    auth:\n      application_credential_id: other\n      application_credential_secret: TOPSECRET\n",
		"wrong shape": "clouds: TOPSECRET\napplication_credential_secret: TOPSECRET\n  bad",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeOSMgt(t)
			f.yaml = y
			h := newHarness(t, f.URL, "os_mgt_test")
			r := h.open(h.config("n", nil, nil))
			if !hasError(r.Diagnostics) {
				t.Fatalf("no error: %v", r.Diagnostics)
			}
			if strings.Contains(diagText(r.Diagnostics), "TOPSECRET") {
				t.Errorf("secret in diagnostics: %s", diagText(r.Diagnostics))
			}
			if f.count("DELETE", "/v1/openstack-credentials/cred-1") != 1 {
				t.Errorf("credential not deleted: %+v", f.reqs)
			}
		})
	}
}

func TestEphemeralPicksMatchingEntryOfSeveral(t *testing.T) {
	f := newFakeOSMgt(t)
	f.yaml = "clouds:\n  a:\n    auth:\n      application_credential_id: other\n      application_credential_secret: wrong\n  b:\n    auth:\n      application_credential_id: cred-1\n      application_credential_secret: right\n"
	h := newHarness(t, f.URL, "os_mgt_test")
	r := h.open(h.config("n", nil, nil))
	if hasError(r.Diagnostics) {
		t.Fatal(r.Diagnostics)
	}
	if got := str(t, h.result(r)["application_credential_secret"]); got != "right" {
		t.Errorf("secret = %q", got)
	}
}

func TestEphemeralCleanupFailureWarnsWithID(t *testing.T) {
	f := newFakeOSMgt(t)
	f.yaml = "nonsense"
	f.deleteStatus = http.StatusInternalServerError
	h := newHarness(t, f.URL, "os_mgt_test")
	r := h.open(h.config("n", nil, nil))
	if !hasError(r.Diagnostics) || !strings.Contains(diagText(r.Diagnostics), "cred-1") {
		t.Errorf("diagnostics: %v", r.Diagnostics)
	}
}

func TestEphemeralTTLAboveServerLimit(t *testing.T) {
	f := newFakeOSMgt(t)
	f.configBody = `{"openstackCredentials":{"maxTtlHours":4,"authUrl":"https://k/v3","region":"R"}}`
	h := newHarness(t, f.URL, "os_mgt_test")
	ttl := int64(6)
	r := h.open(h.config("n", &ttl, nil))
	if !hasError(r.Diagnostics) || f.count("POST", "/v1/openstack-credentials") != 0 {
		t.Errorf("diagnostics: %v", r.Diagnostics)
	}
}

func TestEphemeralCloseWithoutPrivateDataIsWarning(t *testing.T) {
	f := newFakeOSMgt(t)
	h := newHarness(t, f.URL, "os_mgt_test")
	ds := h.close(nil)
	if hasError(ds) {
		t.Errorf("diagnostics: %v", ds)
	}
}

func TestEphemeralOpenDeletesOnlyExpiredLeftoversOfEarlierRuns(t *testing.T) {
	// OpenTofu does not call Close after a failed apply; the next Open removes what such runs left behind, once it has expired.
	f := newFakeOSMgt(t)
	f.listBody = `[
		{"id":"cred-1","name":"opentofu #new","expires_at":"2000-01-01T00:00:00Z"},
		{"id":"old-1","name":"opentofu #a1b2","expires_at":"2020-01-01T00:00:00Z"},
		{"id":"live-1","name":"opentofu #c3d4","expires_at":"2999-01-01T00:00:00Z"},
		{"id":"other-1","name":"laptop #e5f6","expires_at":"2020-01-01T00:00:00Z"},
		{"id":"plain-1","name":"opentofu","expires_at":"2020-01-01T00:00:00Z"},
		{"id":"never-1","name":"opentofu #g7h8"}
	]`
	h := newHarness(t, f.URL, "os_mgt_test")
	r := h.open(h.config("n", nil, nil))
	if hasError(r.Diagnostics) || warnText(r.Diagnostics) != "" {
		t.Fatalf("diagnostics: %s", diagText(r.Diagnostics))
	}
	if f.count("DELETE", "/v1/openstack-credentials/old-1") != 1 {
		t.Errorf("the expired leftover was not deleted: %+v", f.reqs)
	}
	for _, id := range []string{"cred-1", "live-1", "other-1", "plain-1", "never-1"} {
		if f.count("DELETE", "/v1/openstack-credentials/"+id) != 0 {
			t.Errorf("%s must stay", id)
		}
	}
}

func TestEphemeralOpenUsesTheConfiguredNameForCleanup(t *testing.T) {
	f := newFakeOSMgt(t)
	f.listBody = `[{"id":"old-1","name":"opentofu #a1b2","expires_at":"2020-01-01T00:00:00Z"},{"id":"old-2","name":"ci #a1b2","expires_at":"2020-01-01T00:00:00Z"}]`
	h := newHarness(t, f.URL, "os_mgt_test")
	name := "ci"
	if r := h.open(h.config("n", nil, &name)); hasError(r.Diagnostics) {
		t.Fatal(diagText(r.Diagnostics))
	}
	if f.count("DELETE", "/v1/openstack-credentials/old-2") != 1 || f.count("DELETE", "/v1/openstack-credentials/old-1") != 0 {
		t.Errorf("requests: %+v", f.reqs)
	}
}

func TestEphemeralCleanupProblemsAreOnlyWarnings(t *testing.T) {
	f := newFakeOSMgt(t)
	f.listStatus, f.listBody = http.StatusServiceUnavailable, `{"error":"OpenStack ist gerade nicht erreichbar.","code":"unavailable"}`
	h := newHarness(t, f.URL, "os_mgt_test")
	r := h.open(h.config("n", nil, nil))
	if hasError(r.Diagnostics) || !strings.Contains(warnText(r.Diagnostics), "nicht aufgeräumt") || str(t, h.result(r)["application_credential_id"]) != "cred-1" {
		t.Fatalf("a failing list must only warn: %s", diagText(r.Diagnostics))
	}

	f2 := newFakeOSMgt(t)
	f2.listBody = `[{"id":"old-1","name":"opentofu #a1b2","expires_at":"2020-01-01T00:00:00Z"}]`
	f2.deleteStatus = http.StatusInternalServerError
	h2 := newHarness(t, f2.URL, "os_mgt_test")
	r2 := h2.open(h2.config("n", nil, nil))
	if hasError(r2.Diagnostics) || !strings.Contains(warnText(r2.Diagnostics), "old-1") {
		t.Fatalf("a failing delete must only warn and name the id: %s", diagText(r2.Diagnostics))
	}
}
