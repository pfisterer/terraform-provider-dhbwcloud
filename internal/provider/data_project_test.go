package provider

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

type node = map[string]any

func proj(id, name string, extra node) node {
	n := node{"id": id, "name": name, "kind": "project", "status": "approved", "owner": "a@dhbw.de"}
	for k, v := range extra {
		n[k] = v
	}
	return n
}

// fakeNodes serves /v1/nodes/mine (paged, honouring limit/offset) and /v1/nodes/:id.
func fakeNodes(t *testing.T, items []node, byID map[string]node) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer os_mgt_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/nodes/mine":
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			if limit <= 0 {
				limit = 2
			}
			if limit > 2 {
				limit = 2 // the fake pages in twos to exercise pagination
			}
			end := min(off+limit, len(items))
			page := []node{}
			if off < len(items) {
				page = items[off:end]
			}
			_ = json.NewEncoder(w).Encode(node{"items": page, "total": len(items), "limit": limit, "offset": off})
		case strings.HasPrefix(r.URL.Path, "/v1/nodes/"):
			if n, ok := byID[strings.TrimPrefix(r.URL.Path, "/v1/nodes/")]; ok {
				_ = json.NewEncoder(w).Encode(n)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"Budget oder Projekt nicht gefunden.","code":"not_found"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type dsHarness struct {
	t   *testing.T
	srv tfprotov6.ProviderServer
	sch *tfprotov6.GetProviderSchemaResponse
}

func newDSHarness(t *testing.T, url, token string) *dsHarness {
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
	pt := sch.Provider.ValueType()
	cfg, _ := tfprotov6.NewDynamicValue(pt, tftypes.NewValue(pt, map[string]tftypes.Value{
		"os_mgt_url": tftypes.NewValue(tftypes.String, nil), "os_mgt_token": tftypes.NewValue(tftypes.String, nil),
		"dns_url": tftypes.NewValue(tftypes.String, nil), "dns_token": tftypes.NewValue(tftypes.String, nil),
	}))
	cr, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: &cfg})
	if err != nil || hasError(cr.Diagnostics) {
		t.Fatalf("configure: %v %v", err, cr.Diagnostics)
	}
	return &dsHarness{t: t, srv: srv, sch: sch}
}

// read runs ValidateDataResourceConfig and ReadDataSource for typ with the given attribute values (unset ones null) and returns the state values plus all diagnostics.
func (h *dsHarness) read(typ string, attrs map[string]string) (map[string]tftypes.Value, []*tfprotov6.Diagnostic) {
	s, ok := h.sch.DataSourceSchemas[typ]
	if !ok {
		h.t.Fatalf("data source %s is not registered", typ)
	}
	vt := s.ValueType().(tftypes.Object)
	vals := map[string]tftypes.Value{}
	for k, at := range vt.AttributeTypes {
		if v, ok := attrs[k]; ok {
			vals[k] = tftypes.NewValue(tftypes.String, v)
		} else {
			vals[k] = tftypes.NewValue(at, nil)
		}
	}
	cfg, err := tfprotov6.NewDynamicValue(vt, tftypes.NewValue(vt, vals))
	if err != nil {
		h.t.Fatal(err)
	}
	ctx := context.Background()
	vr, err := h.srv.ValidateDataResourceConfig(ctx, &tfprotov6.ValidateDataResourceConfigRequest{TypeName: typ, Config: &cfg})
	if err != nil {
		h.t.Fatal(err)
	}
	if hasError(vr.Diagnostics) {
		return nil, vr.Diagnostics
	}
	rr, err := h.srv.ReadDataSource(ctx, &tfprotov6.ReadDataSourceRequest{TypeName: typ, Config: &cfg})
	if err != nil {
		h.t.Fatal(err)
	}
	if hasError(rr.Diagnostics) {
		return nil, rr.Diagnostics
	}
	out, err := rr.State.Unmarshal(vt)
	if err != nil {
		h.t.Fatal(err)
	}
	var m map[string]tftypes.Value
	if err := out.As(&m); err != nil {
		h.t.Fatal(err)
	}
	return m, nil
}

func diagText(ds []*tfprotov6.Diagnostic) string {
	var b strings.Builder
	for _, d := range ds {
		b.WriteString(d.Summary + " " + d.Detail + "\n")
	}
	return b.String()
}

func tfStr(t *testing.T, v tftypes.Value) string {
	t.Helper()
	var s string
	if err := v.As(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestProjectByNameUnique(t *testing.T) {
	items := []node{
		proj("p1", "alpha", nil),
		node{"id": "b1", "name": "beta", "kind": "budget"},
		proj("p2", "beta", node{
			"status": "approved", "termination_date": "2027-06-30", "funding_budget_ids": []string{"b1", "b2"},
			"limit":    map[string]int{"cores": 8, "ram_gb": 32},
			"bindings": map[string]any{"openstack": map[string]any{"external_id": "ks-123"}},
		}),
		proj("p3", "gamma", nil),
	}
	srv := fakeNodes(t, items, nil)
	h := newDSHarness(t, srv.URL, "os_mgt_test")
	m, ds := h.read("dhbwcloud_project", map[string]string{"name": "beta"})
	if ds != nil {
		t.Fatal(diagText(ds))
	}
	for k, want := range map[string]string{"id": "p2", "name": "beta", "status": "approved", "owner": "a@dhbw.de", "keystone_project_id": "ks-123", "termination_date": "2027-06-30"} {
		if got := str(t, m[k]); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	var budgets []tftypes.Value
	_ = m["budget_ids"].As(&budgets)
	if len(budgets) != 2 || str(t, budgets[0]) != "b1" || str(t, budgets[1]) != "b2" {
		t.Errorf("budget_ids = %v", budgets)
	}
	var limits map[string]tftypes.Value
	_ = m["limits"].As(&limits)
	if len(limits) != 2 || num(t, limits["cores"]) != 8 || num(t, limits["ram_gb"]) != 32 {
		t.Errorf("limits = %v", limits)
	}
}

func num(t *testing.T, v tftypes.Value) int64 {
	t.Helper()
	var f big.Float
	if err := v.As(&f); err != nil {
		t.Fatal(err)
	}
	i, _ := f.Int64()
	return i
}

func TestProjectByNameAmbiguousNamesBothIDs(t *testing.T) {
	srv := fakeNodes(t, []node{proj("p1", "dup", nil), proj("p2", "other", nil), proj("p3", "dup", nil)}, nil)
	h := newDSHarness(t, srv.URL, "os_mgt_test")
	_, ds := h.read("dhbwcloud_project", map[string]string{"name": "dup"})
	txt := diagText(ds)
	if ds == nil || !strings.Contains(txt, "p1") || !strings.Contains(txt, "p3") || strings.Contains(txt, "p2") {
		t.Fatalf("want error naming p1 and p3 only, got %q", txt)
	}
}

func TestProjectByNameNotFound(t *testing.T) {
	srv := fakeNodes(t, []node{proj("p1", "alpha", nil)}, nil)
	h := newDSHarness(t, srv.URL, "os_mgt_test")
	_, ds := h.read("dhbwcloud_project", map[string]string{"name": "nope"})
	if ds == nil || !strings.Contains(diagText(ds), "nope") {
		t.Fatalf("want not-found error naming the project, got %q", diagText(ds))
	}
}

func TestProjectByNameIgnoresBudgets(t *testing.T) {
	srv := fakeNodes(t, []node{{"id": "b1", "name": "same", "kind": "budget"}, proj("p1", "same", nil)}, nil)
	h := newDSHarness(t, srv.URL, "os_mgt_test")
	m, ds := h.read("dhbwcloud_project", map[string]string{"name": "same"})
	if ds != nil || str(t, m["id"]) != "p1" {
		t.Fatalf("got %v %q", m["id"], diagText(ds))
	}
}

func TestProjectNotSetUpYetHasEmptyKeystoneID(t *testing.T) {
	pending := proj("p1", "new", node{"status": "pending"})
	srv := fakeNodes(t, []node{pending}, map[string]node{"p1": pending})
	h := newDSHarness(t, srv.URL, "os_mgt_test")
	for _, attrs := range []map[string]string{{"name": "new"}, {"id": "p1"}} {
		m, ds := h.read("dhbwcloud_project", attrs)
		if ds != nil {
			t.Fatal(diagText(ds))
		}
		if m["keystone_project_id"].IsNull() || str(t, m["keystone_project_id"]) != "" || str(t, m["status"]) != "pending" {
			t.Errorf("%v: keystone_project_id=%v status=%v", attrs, m["keystone_project_id"], m["status"])
		}
		if !m["termination_date"].IsNull() {
			t.Errorf("termination_date should be null, got %v", m["termination_date"])
		}
	}
}

func TestProjectByID(t *testing.T) {
	p := proj("p1", "alpha", node{"bindings": map[string]any{"openstack": map[string]any{"external_id": "ks-1"}}})
	srv := fakeNodes(t, nil, map[string]node{"p1": p, "b1": {"id": "b1", "name": "bud", "kind": "budget"}})
	h := newDSHarness(t, srv.URL, "os_mgt_test")
	m, ds := h.read("dhbwcloud_project", map[string]string{"id": "p1"})
	if ds != nil || str(t, m["name"]) != "alpha" || str(t, m["keystone_project_id"]) != "ks-1" {
		t.Fatalf("%v %q", m, diagText(ds))
	}
	if _, ds := h.read("dhbwcloud_project", map[string]string{"id": "zzz"}); ds == nil || !strings.Contains(diagText(ds), "Nicht gefunden") {
		t.Errorf("unknown id: %q", diagText(ds))
	}
	if _, ds := h.read("dhbwcloud_project", map[string]string{"id": "b1"}); ds == nil || !strings.Contains(diagText(ds), "kein Projekt") && !strings.Contains(diagText(ds), "Kein Projekt") {
		t.Errorf("budget id: %q", diagText(ds))
	}
}

func TestProjectExactlyOneOfIDAndName(t *testing.T) {
	srv := fakeNodes(t, nil, nil)
	h := newDSHarness(t, srv.URL, "os_mgt_test")
	if _, ds := h.read("dhbwcloud_project", nil); ds == nil {
		t.Error("neither id nor name must be rejected")
	}
	if _, ds := h.read("dhbwcloud_project", map[string]string{"id": "p1", "name": "x"}); ds == nil {
		t.Error("both id and name must be rejected")
	}
}

func TestProjectMissingToken(t *testing.T) {
	h := newDSHarness(t, "http://127.0.0.1:1", "")
	_, ds := h.read("dhbwcloud_project", map[string]string{"name": "x"})
	if ds == nil || !strings.Contains(diagText(ds), "os_mgt_token") {
		t.Fatalf("got %q", diagText(ds))
	}
}

func TestProjectUnauthorized(t *testing.T) {
	srv := fakeNodes(t, nil, nil)
	h := newDSHarness(t, srv.URL, "wrong")
	_, ds := h.read("dhbwcloud_project", map[string]string{"name": "x"})
	if ds == nil || !strings.Contains(diagText(ds), "Token ungültig") {
		t.Fatalf("got %q", diagText(ds))
	}
}

func TestProjectsListsOnlyProjectsAcrossPages(t *testing.T) {
	items := []node{proj("p1", "a", nil), {"id": "b1", "name": "bud", "kind": "budget"}, proj("p2", "b", node{"limit": map[string]int{"cores": 4}}), proj("p3", "c", nil), proj("p4", "d", nil)}
	srv := fakeNodes(t, items, nil)
	h := newDSHarness(t, srv.URL, "os_mgt_test")
	m, ds := h.read("dhbwcloud_projects", nil)
	if ds != nil {
		t.Fatal(diagText(ds))
	}
	var list []tftypes.Value
	if err := m["projects"].As(&list); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, v := range list {
		var o map[string]tftypes.Value
		_ = v.As(&o)
		ids = append(ids, str(t, o["id"]))
	}
	if strings.Join(ids, ",") != "p1,p2,p3,p4" {
		t.Fatalf("ids = %v", ids)
	}
	var o map[string]tftypes.Value
	_ = list[1].As(&o)
	var limits map[string]tftypes.Value
	_ = o["limits"].As(&limits)
	if num(t, limits["cores"]) != 4 {
		t.Errorf("limits = %v", limits)
	}
}

func TestProjectsEmpty(t *testing.T) {
	srv := fakeNodes(t, nil, nil)
	h := newDSHarness(t, srv.URL, "os_mgt_test")
	m, ds := h.read("dhbwcloud_projects", nil)
	if ds != nil {
		t.Fatal(diagText(ds))
	}
	var list []tftypes.Value
	if err := m["projects"].As(&list); err != nil || len(list) != 0 {
		t.Fatalf("%v %v", list, err)
	}
}
