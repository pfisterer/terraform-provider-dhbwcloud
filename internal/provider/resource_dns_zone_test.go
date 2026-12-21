package provider

import (
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const fakeTSIGKey = "c2VjcmV0LXRzaWctc2VjcmV0"

type fakeRecord struct {
	Name, Type, Value string
	TTL               int
}

// fakeDNS mimics the dynamic-zones API as the server code behaves: zone create answers {"success": zone} with the keys, zone GET answers {"zoneData": zone} (keys empty for a read-only token), the record list needs the TSIG headers and names records as FQDN with a trailing dot, create replaces the whole record set of name and type, delete removes the whole set.
type fakeDNS struct {
	*httptest.Server
	mu       sync.Mutex
	zones    map[string]bool
	records  []fakeRecord
	calls    []string
	bodies   []map[string]any // parallel to calls, nil for requests without a body
	readOnly bool
	// zoneLimit makes POST /v1/zones/{zone} answer 403 with the limit text.
	zoneLimit bool
	// zoneForbidden makes GET /v1/zones/{zone} answer 403 as for a caller who is no longer an owner; listFails makes the record list fail; noKeyOnCreate leaves the key out of the create answer.
	zoneForbidden, listFails, noKeyOnCreate bool
	// zoneGetStatus and zoneGetText, when set, make GET /v1/zones/{zone} answer that status with that text (a wrong kind of token, an expired token).
	zoneGetStatus int
	zoneGetText   string
	// zoneGetCode is the code of that answer, forbidden when empty (as older servers answer every 403).
	zoneGetCode string
	// configFails makes GET /config.json answer 500; noAdvertised leaves the advertised name out of it, as a server without one answers.
	configFails, noAdvertised bool
}

func newFakeDNS(t *testing.T) *fakeDNS {
	f := &fakeDNS{zones: map[string]bool{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeDNS) keyJSON() []map[string]string {
	if f.readOnly {
		return []map[string]string{}
	}
	return []map[string]string{{"keyname": "key-zone", "algorithm": "hmac-sha256", "key": fakeTSIGKey}}
}

func (f *fakeDNS) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reply := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	var body map[string]any
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
	}
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	f.bodies = append(f.bodies, body)
	zone := strings.TrimPrefix(r.URL.Path, "/v1/zones/")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/config.json":
		if r.Header.Get("Authorization") != "" {
			reply(400, map[string]any{"error": "config.json is public; no token expected"})
			return
		}
		if f.configFails {
			reply(500, map[string]any{"error": "down"})
			return
		}
		adv := "ns.example.org."
		if f.noAdvertised {
			adv = ""
		}
		reply(200, map[string]any{"dns_server_address": "192.0.2.53", "dns_server_port": 5353, "advertised_nameserver": adv, "version": "test"})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/zones/"):
		if f.zoneLimit {
			reply(403, map[string]any{"error": "At most 2 zones can be created per person; this account already has 2.", "code": "forbidden"})
			return
		}
		if f.readOnly {
			reply(403, map[string]any{"error": "This API token is read-only.", "code": "read_only"})
			return
		}
		f.zones[zone] = true
		keys := f.keyJSON()
		if f.noKeyOnCreate {
			keys = []map[string]string{}
		}
		reply(201, map[string]any{"success": map[string]any{"zone": zone, "zone_keys": keys}})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/zones/"):
		if f.zoneGetStatus != 0 {
			code := f.zoneGetCode
			if code == "" {
				code = "forbidden"
			}
			reply(f.zoneGetStatus, map[string]any{"error": f.zoneGetText, "code": code})
			return
		}
		if f.zoneForbidden {
			reply(403, map[string]any{"error": "Kein Eigentümer dieser Zone.", "code": "forbidden"})
			return
		}
		if !f.zones[zone] {
			reply(404, map[string]any{"error": "The zone does not exist.", "code": "not_found"})
			return
		}
		reply(200, map[string]any{"zoneData": map[string]any{"zone": zone, "zone_keys": f.keyJSON()}, "owners": []string{"a@b.de"}})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/zones/"):
		delete(f.zones, zone)
		w.WriteHeader(204)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/dns/records":
		if r.Header.Get("X-DNS-Key-Name") != "key-zone" || r.Header.Get("X-DNS-Key-Algorithm") != "hmac-sha256" || r.Header.Get("X-DNS-Key") != fakeTSIGKey {
			reply(400, map[string]any{"error": "TSIG-Header erforderlich: X-DNS-Key-Name, X-DNS-Key-Algorithm, X-DNS-Key.", "code": "bad_request"})
			return
		}
		if f.listFails {
			reply(500, map[string]any{"error": "The zone transfer failed."})
			return
		}
		z := r.URL.Query().Get("zone")
		var out []map[string]any
		for _, rec := range f.records {
			val := rec.Value
			if a, err := netip.ParseAddr(val); err == nil {
				val = a.String()
			}
			out = append(out, map[string]any{"zone": z + ".", "name": strings.ToLower(rec.Name), "type": rec.Type, "ttl": rec.TTL, "value": val})
		}
		reply(200, map[string]any{"records": out})
	case r.Method == http.MethodPost && (r.URL.Path == "/v1/dns/records/create" || r.URL.Path == "/v1/dns/records/delete"):
		if body["key_name"] != "key-zone" || body["key_algorithm"] != "hmac-sha256" || body["key"] != fakeTSIGKey {
			reply(400, map[string]any{"error": "TSIG-Zugangsdaten erforderlich: key_name, key_algorithm, key.", "code": "bad_request"})
			return
		}
		z, _ := body["zone"].(string)
		name := fakeFQDN(body["name"].(string), z)
		typ := body["type"].(string)
		var kept []fakeRecord
		for _, rec := range f.records {
			if rec.Name != name || rec.Type != typ {
				kept = append(kept, rec)
			}
		}
		f.records = kept
		if strings.HasSuffix(r.URL.Path, "create") {
			ttl, _ := body["ttl"].(float64)
			f.records = append(f.records, fakeRecord{name, typ, body["value"].(string), int(ttl)})
			reply(201, map[string]any{"status": "ok", "action": "upserted", "record": map[string]any{"name": name}})
			return
		}
		reply(200, map[string]any{"status": "ok", "action": "deleted"})
	default:
		reply(404, map[string]any{"error": "unbekannt"})
	}
}

// fakeFQDN mirrors canonicalRecordName of the server.
func fakeFQDN(name, zone string) string {
	if name == "" || name == "@" {
		return zone + "."
	}
	if strings.HasSuffix(name, ".") {
		return name
	}
	return name + "." + zone + "."
}

func (f *fakeDNS) seed(recs ...fakeRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, recs...)
}

func (f *fakeDNS) callList() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func (f *fakeDNS) recordsNow() []fakeRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRecord(nil), f.records...)
}

// dnsHarness drives a resource of the DNS API through the plugin protocol: plan, apply, refresh, destroy, import.
type dnsHarness struct {
	t   *testing.T
	srv tfprotov6.ProviderServer
	sch *tfprotov6.GetProviderSchemaResponse
	typ string
}

func newDNSHarness(t *testing.T, url, typ string) *dnsHarness {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DHBW_CLOUD_CREDENTIALS_FILE", "")
	t.Setenv("DHBW_CLOUD_DNS_URL", url)
	t.Setenv("DHBW_CLOUD_DNS_TOKEN", "dynz_token_test")
	t.Setenv("DHBW_CLOUD_OS_MGT_TOKEN", "")
	srv, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sch, err := srv.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	pt := sch.Provider.ValueType()
	cfg, _ := tfprotov6.NewDynamicValue(pt, tftypes.NewValue(pt, map[string]tftypes.Value{
		"os_mgt_url": tftypes.NewValue(tftypes.String, nil), "os_mgt_token": tftypes.NewValue(tftypes.String, nil),
		"dns_url": tftypes.NewValue(tftypes.String, nil), "dns_token": tftypes.NewValue(tftypes.String, nil),
	}))
	cr, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: &cfg})
	if err != nil || hasError(cr.Diagnostics) {
		t.Fatalf("configure: %v %v", err, cr.Diagnostics)
	}
	return &dnsHarness{t: t, srv: srv, sch: sch, typ: typ}
}

func (h *dnsHarness) vt() tftypes.Object {
	s, ok := h.sch.ResourceSchemas[h.typ]
	if !ok {
		h.t.Fatalf("resource %s is not registered", h.typ)
	}
	return s.ValueType().(tftypes.Object)
}

func (h *dnsHarness) dyn(v tftypes.Value) *tfprotov6.DynamicValue {
	d, err := tfprotov6.NewDynamicValue(h.vt(), v)
	if err != nil {
		h.t.Fatal(err)
	}
	return &d
}

func (h *dnsHarness) null() tftypes.Value { return tftypes.NewValue(h.vt(), nil) }

func (h *dnsHarness) cfgValue(cfg map[string]any) tftypes.Value {
	vals := map[string]tftypes.Value{}
	for k, at := range h.vt().AttributeTypes {
		switch v := cfg[k].(type) {
		case nil:
			vals[k] = tftypes.NewValue(at, nil)
		case int:
			vals[k] = tftypes.NewValue(at, int64(v))
		default:
			vals[k] = tftypes.NewValue(at, v)
		}
	}
	return tftypes.NewValue(h.vt(), vals)
}

// plan runs validation and PlanResourceChange; it returns the planned state, whether a replacement is required and the diagnostics.
func (h *dnsHarness) plan(prior tftypes.Value, cfg map[string]any) (*tfprotov6.PlanResourceChangeResponse, []*tfprotov6.Diagnostic) {
	ctx := context.Background()
	config := h.cfgValue(cfg)
	vr, err := h.srv.ValidateResourceConfig(ctx, &tfprotov6.ValidateResourceConfigRequest{TypeName: h.typ, Config: h.dyn(config)})
	if err != nil {
		h.t.Fatal(err)
	}
	if hasError(vr.Diagnostics) {
		return nil, vr.Diagnostics
	}
	var cm, pm map[string]tftypes.Value
	_ = config.As(&cm)
	if !prior.IsNull() {
		_ = prior.As(&pm)
	}
	proposed := map[string]tftypes.Value{}
	for _, a := range h.sch.ResourceSchemas[h.typ].Block.Attributes {
		proposed[a.Name] = cm[a.Name]
		if a.Computed && cm[a.Name].IsNull() && pm != nil {
			proposed[a.Name] = pm[a.Name]
		}
	}
	pr, err := h.srv.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{TypeName: h.typ, PriorState: h.dyn(prior), ProposedNewState: h.dyn(tftypes.NewValue(h.vt(), proposed)), Config: h.dyn(config)})
	if err != nil {
		h.t.Fatal(err)
	}
	return pr, pr.Diagnostics
}

func (h *dnsHarness) apply(prior tftypes.Value, cfg map[string]any) (tftypes.Value, []*tfprotov6.Diagnostic) {
	pr, ds := h.plan(prior, cfg)
	if hasError(ds) {
		return prior, ds
	}
	ar, err := h.srv.ApplyResourceChange(context.Background(), &tfprotov6.ApplyResourceChangeRequest{TypeName: h.typ, PriorState: h.dyn(prior), PlannedState: pr.PlannedState, Config: h.dyn(h.cfgValue(cfg))})
	if err != nil {
		h.t.Fatal(err)
	}
	out, err := ar.NewState.Unmarshal(h.vt())
	if err != nil {
		h.t.Fatal(err)
	}
	return out, append(ds, ar.Diagnostics...)
}

func (h *dnsHarness) refresh(prior tftypes.Value) (tftypes.Value, []*tfprotov6.Diagnostic) {
	rr, err := h.srv.ReadResource(context.Background(), &tfprotov6.ReadResourceRequest{TypeName: h.typ, CurrentState: h.dyn(prior)})
	if err != nil {
		h.t.Fatal(err)
	}
	out, err := rr.NewState.Unmarshal(h.vt())
	if err != nil {
		h.t.Fatal(err)
	}
	return out, rr.Diagnostics
}

func (h *dnsHarness) destroy(prior tftypes.Value) []*tfprotov6.Diagnostic {
	null := h.null()
	ar, err := h.srv.ApplyResourceChange(context.Background(), &tfprotov6.ApplyResourceChangeRequest{TypeName: h.typ, PriorState: h.dyn(prior), PlannedState: h.dyn(null), Config: h.dyn(null)})
	if err != nil {
		h.t.Fatal(err)
	}
	return ar.Diagnostics
}

// importState imports by id and refreshes, like tofu import does.
func (h *dnsHarness) importState(id string) (tftypes.Value, []*tfprotov6.Diagnostic) {
	ir, err := h.srv.ImportResourceState(context.Background(), &tfprotov6.ImportResourceStateRequest{TypeName: h.typ, ID: id})
	if err != nil {
		h.t.Fatal(err)
	}
	if hasError(ir.Diagnostics) || len(ir.ImportedResources) != 1 {
		return h.null(), ir.Diagnostics
	}
	st, err := ir.ImportedResources[0].State.Unmarshal(h.vt())
	if err != nil {
		h.t.Fatal(err)
	}
	return h.refresh(st)
}

func (h *dnsHarness) attrMap(v tftypes.Value) map[string]tftypes.Value {
	var m map[string]tftypes.Value
	if err := v.As(&m); err != nil {
		h.t.Fatal(err)
	}
	return m
}

func (h *dnsHarness) attr(v tftypes.Value, name string) string {
	a := h.attrMap(v)[name]
	if a.IsNull() {
		return "<null>"
	}
	if a.Type().Is(tftypes.Number) {
		var n big.Float
		_ = a.As(&n)
		return n.Text('f', 0)
	}
	var s string
	if err := a.As(&s); err != nil {
		h.t.Fatal(err)
	}
	return s
}

const zoneType = "dhbwcloud_dns_zone"

func TestZoneCreateReturnsTSIGFields(t *testing.T) {
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	st, ds := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	for k, want := range map[string]string{"name": "lab.example.org", "id": "lab.example.org", "tsig_key_name": "key-zone", "tsig_algorithm": "hmac-sha256", "tsig_key": fakeTSIGKey} {
		if got := h.attr(st, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if !strings.Contains(f.callList(), "POST /v1/zones/lab.example.org") {
		t.Errorf("calls: %s", f.callList())
	}
}

func TestZoneTSIGKeyIsSensitive(t *testing.T) {
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	for _, a := range h.sch.ResourceSchemas[zoneType].Block.Attributes {
		if a.Name == "tsig_key" && !a.Sensitive {
			t.Error("tsig_key must be sensitive")
		}
	}
}

func TestZoneLimitReachedPassesAPIMessage(t *testing.T) {
	f := newFakeDNS(t)
	f.zoneLimit = true
	h := newDNSHarness(t, f.URL, zoneType)
	st, ds := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	if !hasError(ds) || !strings.Contains(diagText(ds), "At most 2 zones can be created per person") {
		t.Fatalf("want the API text, got %q", diagText(ds))
	}
	if !st.IsNull() {
		t.Error("no state after a failed create")
	}
}

func TestZoneNameMustBeLowercaseWithoutTrailingDot(t *testing.T) {
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	for _, n := range []string{"Lab.Example.org", "lab.example.org."} {
		if _, ds := h.apply(h.null(), map[string]any{"name": n}); !hasError(ds) {
			t.Errorf("%q should be rejected", n)
		}
	}
}

func TestZoneReadGoneRemovesFromState(t *testing.T) {
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	st, _ := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	delete(f.zones, "lab.example.org")
	out, ds := h.refresh(st)
	if hasError(ds) || !out.IsNull() {
		t.Fatalf("zone gone: want removal, got null=%v %s", out.IsNull(), diagText(ds))
	}
}

func TestZoneReadWithReadOnlyTokenKeepsKeys(t *testing.T) {
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	st, _ := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	f.readOnly = true
	out, ds := h.refresh(st)
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if h.attr(out, "tsig_key") != fakeTSIGKey {
		t.Error("a read-only token gets no key; the state must keep the known one")
	}
}

func TestZoneDestroyAndImport(t *testing.T) {
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	st, _ := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	imp, ds := h.importState("lab.example.org")
	if hasError(ds) || h.attr(imp, "name") != "lab.example.org" || h.attr(imp, "tsig_key") != fakeTSIGKey {
		t.Fatalf("import: %s %v", diagText(ds), imp)
	}
	if ds := h.destroy(st); hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if !strings.Contains(f.callList(), "DELETE /v1/zones/lab.example.org") || f.zones["lab.example.org"] {
		t.Errorf("calls: %s", f.callList())
	}
}

func TestZoneNameForcesReplacement(t *testing.T) {
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	st, _ := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	pr, ds := h.plan(st, map[string]any{"name": "other.example.org"})
	if hasError(ds) || len(pr.RequiresReplace) == 0 {
		t.Fatalf("name change must require replacement: %v %s", pr, diagText(ds))
	}
}

func TestClientsWithoutDNSTokenReportedByResource(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DHBW_CLOUD_CREDENTIALS_FILE", "")
	t.Setenv("DHBW_CLOUD_DNS_TOKEN", "")
	h := newDNSHarnessNoToken(t)
	_, ds := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	if !hasError(ds) || !strings.Contains(diagText(ds), "dns_token") {
		t.Fatalf("want missing token hint, got %q", diagText(ds))
	}
}

func newDNSHarnessNoToken(t *testing.T) *dnsHarness {
	srv, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sch, _ := srv.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	pt := sch.Provider.ValueType()
	cfg, _ := tfprotov6.NewDynamicValue(pt, tftypes.NewValue(pt, map[string]tftypes.Value{
		"os_mgt_url": tftypes.NewValue(tftypes.String, nil), "os_mgt_token": tftypes.NewValue(tftypes.String, nil),
		"dns_url": tftypes.NewValue(tftypes.String, nil), "dns_token": tftypes.NewValue(tftypes.String, nil),
	}))
	if _, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	return &dnsHarness{t: t, srv: srv, sch: sch, typ: zoneType}
}

func TestZoneImportNormalisesSpelling(t *testing.T) {
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	st, ds := h.importState("Lab.Example.org.")
	if hasError(ds) || st.IsNull() || h.attr(st, "name") != "lab.example.org" || h.attr(st, "id") != "lab.example.org" {
		t.Fatalf("import must use the canonical name: %s %v", diagText(ds), st)
	}
}

func TestZoneReadForbiddenRemovesFromStateWithWarning(t *testing.T) {
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	st, _ := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	f.zoneForbidden = true
	out, ds := h.refresh(st)
	if hasError(ds) || !out.IsNull() || !strings.Contains(warnText(ds), "lab.example.org") {
		t.Fatalf("want removal with a warning, null=%v %s", out.IsNull(), diagText(ds))
	}
}

func TestZoneCreateWithoutKeyInAnswerStoresNulls(t *testing.T) {
	f := newFakeDNS(t)
	f.noKeyOnCreate = true
	h := newDNSHarness(t, f.URL, zoneType)
	st, ds := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	if hasError(ds) || h.attr(st, "tsig_key") != "<null>" || h.attr(st, "tsig_key_name") != "<null>" {
		t.Fatalf("want null key fields and a warning: %s %v", diagText(ds), st)
	}
}

// wrongAnswers are the answers of GET /v1/zones/{zone} that must never drop a resource from the state: the zone still exists, the token is the problem.
var wrongAnswers = []struct {
	name   string
	status int
	text   string
}{
	{"ingest token", 403, "This token may only deliver zone events."},
	{"platform identity", 403, "Platform service not configured."},
	{"expired token", 401, "Token invalid."},
}

func TestZoneReadWrongTokenKeepsStateWithError(t *testing.T) {
	for _, w := range wrongAnswers {
		t.Run(w.name, func(t *testing.T) {
			f := newFakeDNS(t)
			h := newDNSHarness(t, f.URL, zoneType)
			st, _ := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
			f.zoneGetStatus, f.zoneGetText = w.status, w.text
			out, ds := h.refresh(st)
			if !hasError(ds) || out.IsNull() || h.attr(out, "tsig_key") != fakeTSIGKey {
				t.Fatalf("want an error and the state kept, null=%v %s", out.IsNull(), diagText(ds))
			}
		})
	}
}

func TestZoneReadEnglishNotOwnerAlsoRemoves(t *testing.T) {
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	st, _ := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	f.zoneGetStatus, f.zoneGetText = 403, "Not an owner of this zone."
	out, ds := h.refresh(st)
	if hasError(ds) || !out.IsNull() {
		t.Fatalf("want removal, null=%v %s", out.IsNull(), diagText(ds))
	}
}

func TestZoneReadNotOwnerCodeRemovesWhateverTheText(t *testing.T) {
	// A server with the code not_owner is recognised by the code, so a reworded or translated text does not turn the removal into an error.
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	st, _ := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	f.zoneGetStatus, f.zoneGetText, f.zoneGetCode = 403, "This zone is not yours.", "not_owner"
	out, ds := h.refresh(st)
	if hasError(ds) || !out.IsNull() || !strings.Contains(warnText(ds), "lab.example.org") {
		t.Fatalf("want removal with a warning, null=%v %s", out.IsNull(), diagText(ds))
	}
}
