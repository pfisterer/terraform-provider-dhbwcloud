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
	"time"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// fakeProjects is a stateful os-mgt fake for the resource: a budget b1 and at most one project p1 created through POST /v1/nodes. It records every write as "METHOD path" with its decoded body.
type fakeProjects struct {
	*httptest.Server
	mu     sync.Mutex
	nodes  map[string]node
	calls  []string
	bodies map[string]node
	// createStatus is the status of the project after POST; approveAfterGets turns a pending project approved (with a keystone binding) after that many GETs of it, 0 never.
	createStatus     string
	approveAfterGets int
	gets             int
	changePending    bool
	raceApprove      bool
	releaseStatus    int
	releaseBody      string
	rejectOnGet      bool
	noBinding        bool
	failGets         bool
	// deleteOff refuses release with delete: true with 409, as an instance where deleting projects for good is switched off does.
	deleteOff bool
}

func newFakeProjects(t *testing.T) *fakeProjects {
	f := &fakeProjects{nodes: map[string]node{"b1": {"id": "b1", "name": "Budget Informatik", "kind": "budget"}}, bodies: map[string]node{}, createStatus: "approved", releaseStatus: 200}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func approvedBinding() map[string]any {
	return map[string]any{"openstack": map[string]any{"external_id": "ks-1"}}
}

func (f *fakeProjects) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	var body node
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		f.releaseBody = string(raw)
	}
	key := r.Method + " " + r.URL.Path
	if r.Method != http.MethodGet {
		f.calls = append(f.calls, key)
		f.bodies[key] = body
	}
	reply := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/nodes/")
	switch {
	case key == "POST /v1/nodes":
		// Like the real server: a project that waits reports limit {} (only paying allocations are summed) and carries what it asked for on its allocation.
		p := proj("p1", body["name"].(string), node{"status": f.createStatus, "limit": body["limit"], "funding_budget_ids": []string{body["parent_id"].(string)}, "termination_date": body["termination_date"], "authorized_users": body["authorized_users"]})
		if f.createStatus == "approved" {
			if !f.noBinding {
				p["bindings"] = approvedBinding()
			}
		} else {
			p["limit"] = map[string]any{}
			p["allocations"] = []node{{"id": "a1", "budget_id": body["parent_id"], "status": "pending", "limit": body["limit"]}}
		}
		f.nodes["p1"] = p
		reply(201, p)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/nodes/"):
		n, ok := f.nodes[id]
		if !ok {
			reply(404, node{"error": "Budget oder Projekt nicht gefunden.", "code": "not_found"})
			return
		}
		if id == "p1" && f.failGets {
			reply(500, node{"error": "kaputt"})
			return
		}
		if id == "p1" {
			f.gets++
			if f.rejectOnGet {
				n["status"] = "rejected"
			} else if f.approveAfterGets > 0 && f.gets >= f.approveAfterGets && n["status"] == "pending" {
				n["status"] = "approved"
				n["bindings"] = approvedBinding()
				n["limit"] = n["allocations"].([]node)[0]["limit"]
			}
		}
		reply(200, n)
	case key == "PUT /v1/nodes/p1":
		f.nodes["p1"]["name"] = body["name"]
		reply(200, f.nodes["p1"])
	case key == "POST /v1/nodes/p1/request-change":
		p := f.nodes["p1"]
		alloc := node{"id": "a1", "kind": "allocation", "status": "approved"}
		if p["status"] == "pending" {
			if body["limit"] != nil {
				p["allocations"].([]node)[0]["limit"] = body["limit"]
			}
			if body["termination_date"] != nil {
				p["termination_date"] = body["termination_date"]
			}
		} else if f.changePending {
			// Like the server: the project stays approved with its granted limit, the request waits on the allocation.
			alloc["status"] = "change_pending"
			// The proposal is replaced by exactly the fields sent, as the server does.
			pend := node{}
			if body["limit"] != nil {
				pend["limit"] = body["limit"]
			}
			if body["termination_date"] != nil {
				pend["termination_date"] = body["termination_date"]
			}
			p["allocations"] = []node{{"id": "a1", "budget_id": "b1", "status": "change_pending", "limit": p["limit"], "pending": pend}}
		} else {
			if body["limit"] != nil {
				p["limit"] = body["limit"] // replaces the whole limit, as the server does
			}
			if body["termination_date"] != nil {
				p["termination_date"] = body["termination_date"]
			}
		}
		if body["authorized_users"] != nil {
			p["authorized_users"] = body["authorized_users"]
		}
		reply(200, alloc)
	case key == "POST /v1/nodes/a1/release":
		if f.raceApprove {
			f.nodes["p1"]["status"] = "approved"
			f.nodes["p1"]["allocations"] = []node{{"id": "a1", "budget_id": "b1", "status": "approved"}}
			reply(200, node{"id": "a1", "kind": "allocation", "status": "ended"})
			return
		}
		f.nodes["p1"]["status"] = "rejected"
		reply(200, node{"id": "a1", "kind": "allocation", "status": "ended"})
	case key == "POST /v1/nodes/p1/release":
		if f.deleteOff && body["delete"] == true {
			reply(409, node{"error": "Projekte lassen sich hier nicht endgültig löschen.", "code": "conflict"})
			return
		}
		if f.releaseStatus != 200 {
			reply(f.releaseStatus, node{"error": "Im Status \"pending\" lässt sich das Projekt nicht löschen.", "code": "conflict"})
			return
		}
		f.nodes["p1"]["status"] = "released"
		reply(200, f.nodes["p1"])
	default:
		reply(404, node{"error": "unbekannt"})
	}
}

func (f *fakeProjects) callList() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

// resHarness drives a resource through the plugin protocol the way the OpenTofu core does: plan, then apply with the planned state.
type resHarness struct{ *dsHarness }

func newResHarness(t *testing.T, url string) *resHarness {
	old := projectPollInterval
	projectPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { projectPollInterval = old })
	return &resHarness{newDSHarness(t, url, "os_mgt_test")}
}

// val converts plain Go values to a tftypes value of type typ: maps for objects and maps, slices for lists, missing object attributes are null.
func val(t *testing.T, typ tftypes.Type, v any) tftypes.Value {
	t.Helper()
	if v == nil {
		return tftypes.NewValue(typ, nil)
	}
	switch tt := typ.(type) {
	case tftypes.Object:
		in := v.(map[string]any)
		out := map[string]tftypes.Value{}
		for k, at := range tt.AttributeTypes {
			out[k] = val(t, at, in[k])
		}
		return tftypes.NewValue(typ, out)
	case tftypes.Map:
		out := map[string]tftypes.Value{}
		for k, e := range v.(map[string]any) {
			out[k] = val(t, tt.ElementType, e)
		}
		return tftypes.NewValue(typ, out)
	case tftypes.List:
		var out []tftypes.Value
		for _, e := range v.([]any) {
			out = append(out, val(t, tt.ElementType, e))
		}
		return tftypes.NewValue(typ, out)
	}
	switch x := v.(type) {
	case int:
		return tftypes.NewValue(typ, int64(x))
	default:
		return tftypes.NewValue(typ, x)
	}
}

func (h *resHarness) typ(typ string) tftypes.Object {
	s, ok := h.sch.ResourceSchemas[typ]
	if !ok {
		h.t.Fatalf("resource %s is not registered", typ)
	}
	return s.ValueType().(tftypes.Object)
}

func (h *resHarness) dyn(vt tftypes.Type, v tftypes.Value) *tfprotov6.DynamicValue {
	d, err := tfprotov6.NewDynamicValue(vt, v)
	if err != nil {
		h.t.Fatal(err)
	}
	return &d
}

const projType = "dhbwcloud_project"

// plan plans cfg on top of prior the way the core does (the proposed new state takes computed values from prior where the configuration leaves them null).
func (h *resHarness) plan(prior tftypes.Value, cfg map[string]any) *tfprotov6.PlanResourceChangeResponse {
	vt := h.typ(projType)
	config := val(h.t, vt, cfg)
	proposed := map[string]tftypes.Value{}
	var cm, pm map[string]tftypes.Value
	_ = config.As(&cm)
	if !prior.IsNull() {
		_ = prior.As(&pm)
	}
	for _, a := range h.sch.ResourceSchemas[projType].Block.Attributes {
		proposed[a.Name] = cm[a.Name]
		if a.Computed && cm[a.Name].IsNull() && pm != nil {
			proposed[a.Name] = pm[a.Name]
		}
		if a.Computed && cm[a.Name].IsNull() && pm == nil && a.Optional == false {
			proposed[a.Name] = cm[a.Name]
		}
	}
	// Defaults of the schema are part of the proposed state in the core; here the framework applies them while planning.
	ctx := context.Background()
	pr, err := h.srv.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{TypeName: projType, PriorState: h.dyn(vt, prior), ProposedNewState: h.dyn(vt, tftypes.NewValue(vt, proposed)), Config: h.dyn(vt, config)})
	if err != nil {
		h.t.Fatal(err)
	}
	return pr
}

// apply plans and applies cfg on top of prior (a null value creates). It returns the new state (null after destroy) and all diagnostics of plan and apply.
func (h *resHarness) apply(prior tftypes.Value, cfg map[string]any) (tftypes.Value, []*tfprotov6.Diagnostic) {
	vt := h.typ(projType)
	config := val(h.t, vt, cfg)
	ctx := context.Background()
	pr := h.plan(prior, cfg)
	if hasError(pr.Diagnostics) {
		return prior, pr.Diagnostics
	}
	if !prior.IsNull() {
		if planned, err := pr.PlannedState.Unmarshal(vt); err == nil && planned.Equal(prior) {
			return prior, pr.Diagnostics // no diff: the core does not apply
		}
	}
	ar, err := h.srv.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{TypeName: projType, PriorState: h.dyn(vt, prior), PlannedState: pr.PlannedState, Config: h.dyn(vt, config)})
	if err != nil {
		h.t.Fatal(err)
	}
	out, err := ar.NewState.Unmarshal(vt)
	if err != nil {
		h.t.Fatal(err)
	}
	return out, append(pr.Diagnostics, ar.Diagnostics...)
}

func (h *resHarness) refresh(prior tftypes.Value) (tftypes.Value, []*tfprotov6.Diagnostic) {
	vt := h.typ(projType)
	rr, err := h.srv.ReadResource(context.Background(), &tfprotov6.ReadResourceRequest{TypeName: projType, CurrentState: h.dyn(vt, prior)})
	if err != nil {
		h.t.Fatal(err)
	}
	out, err := rr.NewState.Unmarshal(vt)
	if err != nil {
		h.t.Fatal(err)
	}
	return out, rr.Diagnostics
}

func (h *resHarness) destroy(prior tftypes.Value) []*tfprotov6.Diagnostic {
	vt := h.typ(projType)
	null := tftypes.NewValue(vt, nil)
	ar, err := h.srv.ApplyResourceChange(context.Background(), &tfprotov6.ApplyResourceChangeRequest{TypeName: projType, PriorState: h.dyn(vt, prior), PlannedState: h.dyn(vt, null), Config: h.dyn(vt, null)})
	if err != nil {
		h.t.Fatal(err)
	}
	return ar.Diagnostics
}

func (h *resHarness) null() tftypes.Value { return tftypes.NewValue(h.typ(projType), nil) }

func attrs(t *testing.T, v tftypes.Value) map[string]tftypes.Value {
	t.Helper()
	var m map[string]tftypes.Value
	if err := v.As(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func warnText(ds []*tfprotov6.Diagnostic) string {
	var b strings.Builder
	for _, d := range ds {
		if d.Severity == tfprotov6.DiagnosticSeverityWarning {
			b.WriteString(d.Summary + " " + d.Detail + "\n")
		}
	}
	return b.String()
}

func baseCfg(extra map[string]any) map[string]any {
	c := map[string]any{"name": "Lab", "parent_id": "b1", "limits": map[string]any{"cores": 8, "ram": 16}, "reason": "Praktikum"}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func TestProjectCreateWaitsUntilApprovedAndSetsKeystoneID(t *testing.T) {
	f := newFakeProjects(t)
	f.createStatus, f.approveAfterGets = "pending", 3
	h := newResHarness(t, f.URL)
	st, ds := h.apply(h.null(), baseCfg(nil))
	if ds != nil && hasError(ds) {
		t.Fatal(diagText(ds))
	}
	m := attrs(t, st)
	for k, want := range map[string]string{"id": "p1", "status": "approved", "keystone_project_id": "ks-1", "parent_id": "b1", "wait_timeout": "10m"} {
		if got := str(t, m[k]); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	var wait bool
	_ = m["wait_for_active"].As(&wait)
	if !wait {
		t.Error("wait_for_active should default to true")
	}
	body := f.bodies["POST /v1/nodes"]
	if body["kind"] != "project" || body["name"] != "Lab" || body["parent_id"] != "b1" || body["reason"] != "Praktikum" {
		t.Errorf("create body = %v", body)
	}
	if lim, _ := body["limit"].(map[string]any); lim["cores"] != float64(8) || lim["ram"] != float64(16) {
		t.Errorf("limit = %v", body["limit"])
	}
	if strings.Count(f.callList(), "POST /v1/nodes") != 1 {
		t.Errorf("calls: %s", f.callList())
	}
}

func TestProjectCreateStaysPendingAfterTimeoutWarnsKeepsStateAndFilesNoSecondRequest(t *testing.T) {
	f := newFakeProjects(t)
	f.createStatus = "pending"
	h := newResHarness(t, f.URL)
	cfg := baseCfg(map[string]any{"wait_timeout": "100ms"})
	st, ds := h.apply(h.null(), cfg)
	if hasError(ds) {
		t.Fatalf("a pending project is a warning, not an error: %q", diagText(ds))
	}
	if w := warnText(ds); !strings.Contains(w, "Projekt wartet auf Genehmigung durch die Verwaltenden des Budgets Budget Informatik") {
		t.Fatalf("want a warning naming the budget, got %q", w)
	}
	if st.IsNull() {
		t.Fatal("state must keep the pending project")
	}
	m := attrs(t, st)
	if str(t, m["id"]) != "p1" || str(t, m["status"]) != "pending" {
		t.Errorf("state id=%v status=%v", m["id"], m["status"])
	}
	// The next run: refresh shows the requested limits (the server reports {} for a waiting project), the plan has no diff, nothing is written.
	st2, ds := h.refresh(st)
	if hasError(ds) || st2.IsNull() || str(t, attrs(t, st2)["status"]) != "pending" {
		t.Fatalf("refresh: %q %v", diagText(ds), st2)
	}
	var limits map[string]tftypes.Value
	_ = attrs(t, st2)["limits"].As(&limits)
	if len(limits) != 2 || num(t, limits["cores"]) != 8 {
		t.Errorf("refreshed limits of a pending project = %v", limits)
	}
	if _, ds := h.apply(st2, cfg); hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if c := f.callList(); strings.Count(c, "POST /v1/nodes") != 1 || strings.Contains(c, "request-change") || strings.Contains(c, "PUT") {
		t.Errorf("calls: %s", c)
	}
}

func TestProjectCreateApprovedWithoutKeystoneIDAfterTimeoutWarnsKeepsState(t *testing.T) {
	f := newFakeProjects(t)
	f.noBinding = true
	h := newResHarness(t, f.URL)
	st, ds := h.apply(h.null(), baseCfg(map[string]any{"wait_timeout": "50ms"}))
	if hasError(ds) || !strings.Contains(warnText(ds), "keystone_project_id") {
		t.Fatalf("diagnostics: %q", diagText(ds))
	}
	if m := attrs(t, st); str(t, m["id"]) != "p1" || str(t, m["status"]) != "approved" || str(t, m["keystone_project_id"]) != "" {
		t.Errorf("state: %v", m)
	}
}

func TestProjectCreateFailingPollWarnsKeepsState(t *testing.T) {
	f := newFakeProjects(t)
	f.createStatus, f.failGets = "pending", true
	h := newResHarness(t, f.URL)
	st, ds := h.apply(h.null(), baseCfg(nil))
	if hasError(ds) || warnText(ds) == "" {
		t.Fatalf("a failing poll after creation must only warn: %q", diagText(ds))
	}
	if st.IsNull() || str(t, attrs(t, st)["id"]) != "p1" {
		t.Errorf("state: %v", st)
	}
}

func TestProjectCreateWaitForActiveFalseReturnsImmediately(t *testing.T) {
	f := newFakeProjects(t)
	f.createStatus = "pending"
	h := newResHarness(t, f.URL)
	projectPollInterval = time.Hour // a poll would hang the test
	done := make(chan struct{})
	var st tftypes.Value
	var ds []*tfprotov6.Diagnostic
	go func() { st, ds = h.apply(h.null(), baseCfg(map[string]any{"wait_for_active": false})); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("create waited although wait_for_active = false")
	}
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if m := attrs(t, st); str(t, m["status"]) != "pending" || str(t, m["id"]) != "p1" {
		t.Errorf("state: %v", m)
	}
}

func TestProjectCreateRejectedWhileWaitingFailsWithoutState(t *testing.T) {
	f := newFakeProjects(t)
	f.createStatus, f.rejectOnGet = "pending", true
	h := newResHarness(t, f.URL)
	st, ds := h.apply(h.null(), baseCfg(nil))
	if !hasError(ds) || !strings.Contains(diagText(ds), "abgelehnt") {
		t.Fatalf("got %q", diagText(ds))
	}
	if !st.IsNull() {
		t.Error("a rejected project must not stay in the state")
	}
}

func TestProjectUpdateNameOnlyUsesPutOnly(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, ds := h.apply(h.null(), baseCfg(nil))
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	st, ds = h.apply(st, baseCfg(map[string]any{"name": "Lab 2"}))
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if str(t, attrs(t, st)["name"]) != "Lab 2" {
		t.Errorf("name = %v", attrs(t, st)["name"])
	}
	calls := f.callList()
	if !strings.Contains(calls, "PUT /v1/nodes/p1") || strings.Contains(calls, "request-change") {
		t.Errorf("calls: %s", calls)
	}
	if b := f.bodies["PUT /v1/nodes/p1"]; b["name"] != "Lab 2" || len(b) != 1 {
		t.Errorf("put body = %v", b)
	}
}

func TestProjectUpdateLimitsUsesRequestChangeAndWarnsWhenPending(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(nil))
	f.changePending = true
	st, ds := h.apply(st, baseCfg(map[string]any{"limits": map[string]any{"cores": 16, "ram": 16}, "reason": "mehr Kerne"}))
	if hasError(ds) {
		t.Fatalf("a pending change must not be an error: %s", diagText(ds))
	}
	if w := warnText(ds); !strings.Contains(w, "Budget Informatik") {
		t.Errorf("want a warning naming the budget, got %q", w)
	}
	calls := f.callList()
	if !strings.Contains(calls, "POST /v1/nodes/p1/request-change") || strings.Contains(calls, "PUT /v1/nodes/p1") {
		t.Errorf("calls: %s", calls)
	}
	b := f.bodies["POST /v1/nodes/p1/request-change"]
	if lim, _ := b["limit"].(map[string]any); lim["cores"] != float64(16) || b["reason"] != "mehr Kerne" {
		t.Errorf("change body = %v", b)
	}
	var limits map[string]tftypes.Value
	_ = attrs(t, st)["limits"].As(&limits)
	if num(t, limits["cores"]) != 16 {
		t.Errorf("state keeps the planned limits, got %v", limits)
	}
	// The change waits on the allocation: a refresh shows the requested values, the plan has no diff and no second request is filed (that would notify the managers again and invalidate an approval in progress).
	st, _ = h.refresh(st)
	_ = attrs(t, st)["limits"].As(&limits)
	if num(t, limits["cores"]) != 16 {
		t.Errorf("refresh should show the requested limit while the change waits, got %v", limits)
	}
	if _, ds := h.apply(st, baseCfg(map[string]any{"limits": map[string]any{"cores": 16, "ram": 16}, "reason": "mehr Kerne"})); hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if n := strings.Count(f.callList(), "request-change"); n != 1 {
		t.Errorf("want one request-change in total, got %d: %s", n, f.callList())
	}
}

func TestProjectWaitingEndDateChangeIsReadBackFromThePendingChange(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(map[string]any{"termination_date": "2027-03-31"}))
	f.changePending = true
	cfg := baseCfg(map[string]any{"termination_date": "2027-09-30"})
	st, ds := h.apply(st, cfg)
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	st, _ = h.refresh(st)
	if got := str(t, attrs(t, st)["termination_date"]); got != "2027-09-30" {
		t.Errorf("termination_date = %q", got)
	}
	h.apply(st, cfg)
	if n := strings.Count(f.callList(), "request-change"); n != 1 {
		t.Errorf("want one request-change in total, got %d", n)
	}
}

func TestProjectImportThenLimitsChangeKeepsServerDefaults(t *testing.T) {
	f := newFakeProjects(t)
	f.nodes["p1"] = proj("p1", "Lab", node{"funding_budget_ids": []string{"b1"}, "limit": map[string]any{"cores": 8, "ram": 16, "ws-profile-gpu": 1}, "bindings": approvedBinding()})
	h := newResHarness(t, f.URL)
	vt := h.typ(projType)
	ir, err := h.srv.ImportResourceState(context.Background(), &tfprotov6.ImportResourceStateRequest{TypeName: projType, ID: "p1"})
	if err != nil || hasError(ir.Diagnostics) {
		t.Fatal(err, diagText(ir.Diagnostics))
	}
	imported, _ := ir.ImportedResources[0].State.Unmarshal(vt)
	st, ds := h.refresh(imported)
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if _, ds := h.apply(st, baseCfg(map[string]any{"limits": map[string]any{"cores": 16, "ram": 16}})); hasError(ds) {
		t.Fatal(diagText(ds))
	}
	lim, _ := f.bodies["POST /v1/nodes/p1/request-change"]["limit"].(map[string]any)
	if lim["cores"] != float64(16) || lim["ws-profile-gpu"] != float64(1) {
		t.Errorf("the default key must survive: %v", lim)
	}
}

func TestProjectDeleteRacingAnApprovalFallsBackToReleaseWithDelete(t *testing.T) {
	f := newFakeProjects(t)
	f.createStatus, f.raceApprove = "pending", true
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(map[string]any{"wait_for_active": false}))
	if ds := h.destroy(st); hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if b := f.bodies["POST /v1/nodes/p1/release"]; b["delete"] != true {
		t.Errorf("calls: %s, release body %v", f.callList(), b)
	}
}

func TestProjectDeleteOfPendingProjectWithoutPendingAllocationFails(t *testing.T) {
	f := newFakeProjects(t)
	f.createStatus = "pending"
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(map[string]any{"wait_for_active": false}))
	f.nodes["p1"]["allocations"] = []node{}
	if ds := h.destroy(st); !hasError(ds) {
		t.Error("destroy must not report success while the request stays")
	}
}

func TestProjectUpdateLimitsApprovedAtOnceNoWarning(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(nil))
	st, ds := h.apply(st, baseCfg(map[string]any{"limits": map[string]any{"cores": 4, "ram": 16}, "termination_date": "2027-06-30"}))
	if hasError(ds) || warnText(ds) != "" {
		t.Fatalf("diagnostics: %s", diagText(ds))
	}
	b := f.bodies["POST /v1/nodes/p1/request-change"]
	if b["termination_date"] != "2027-06-30" {
		t.Errorf("change body = %v", b)
	}
	if str(t, attrs(t, st)["termination_date"]) != "2027-06-30" {
		t.Errorf("state = %v", attrs(t, st)["termination_date"])
	}
}

func TestProjectUpdateMembersUsesRequestChange(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(nil))
	members := []any{map[string]any{"token": "user:a@dhbw.de", "role": "member"}, map[string]any{"token": "group:kurs", "role": "reader"}}
	st, ds := h.apply(st, baseCfg(map[string]any{"members": members}))
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	b := f.bodies["POST /v1/nodes/p1/request-change"]
	au, _ := b["authorized_users"].([]any)
	if len(au) != 2 || au[0].(map[string]any)["token"] != "user:a@dhbw.de" || au[1].(map[string]any)["role"] != "reader" {
		t.Errorf("change body = %v", b)
	}
	if b["limit"] != nil {
		t.Errorf("unchanged limits must not be sent: %v", b)
	}
	// A refresh keeps the configured spelling when the API only differs in case.
	f.nodes["p1"]["authorized_users"] = []node{{"token": "user:a@dhbw.de", "role": "member"}, {"token": "group:kurs", "role": "reader"}}
	st2, _ := h.refresh(st)
	var l []tftypes.Value
	_ = attrs(t, st2)["members"].As(&l)
	if len(l) != 2 {
		t.Errorf("members = %v", l)
	}
}

func TestProjectParentIDForcesReplacement(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(nil))
	vt := h.typ(projType)
	cfg := val(t, vt, baseCfg(map[string]any{"parent_id": "b2"}))
	var cm, pm map[string]tftypes.Value
	_ = cfg.As(&cm)
	_ = st.As(&pm)
	proposed := map[string]tftypes.Value{}
	for _, a := range h.sch.ResourceSchemas[projType].Block.Attributes {
		proposed[a.Name] = cm[a.Name]
		if a.Computed && cm[a.Name].IsNull() {
			proposed[a.Name] = pm[a.Name]
		}
	}
	pr, err := h.srv.PlanResourceChange(context.Background(), &tfprotov6.PlanResourceChangeRequest{TypeName: projType, PriorState: h.dyn(vt, st), ProposedNewState: h.dyn(vt, tftypes.NewValue(vt, proposed)), Config: h.dyn(vt, cfg)})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range pr.RequiresReplace {
		if p.String() == `AttributeName("parent_id")` {
			found = true
		}
	}
	if !found {
		t.Errorf("RequiresReplace = %v", pr.RequiresReplace)
	}
}

func TestProjectReadMissingOrGoneRemovesFromState(t *testing.T) {
	for _, tc := range []struct {
		name string
		gone func(f *fakeProjects)
	}{
		{"404", func(f *fakeProjects) { delete(f.nodes, "p1") }},
		{"released", func(f *fakeProjects) { f.nodes["p1"]["status"] = "released" }},
		{"archived", func(f *fakeProjects) { f.nodes["p1"]["status"] = "archived" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeProjects(t)
			h := newResHarness(t, f.URL)
			st, _ := h.apply(h.null(), baseCfg(nil))
			tc.gone(f)
			out, ds := h.refresh(st)
			if hasError(ds) || !out.IsNull() {
				t.Fatalf("want removal without error, got %v %q", out, diagText(ds))
			}
		})
	}
}

func TestProjectDeleteReleasesWithDelete(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(nil))
	if ds := h.destroy(st); hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if b := f.bodies["POST /v1/nodes/p1/release"]; b["delete"] != true {
		t.Errorf("release body = %v (raw %s)", b, f.releaseBody)
	}
}

func TestProjectDeleteOfPendingProjectWithdrawsTheRequest(t *testing.T) {
	f := newFakeProjects(t)
	f.createStatus = "pending"
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(map[string]any{"wait_for_active": false}))
	if ds := h.destroy(st); hasError(ds) {
		t.Fatal(diagText(ds))
	}
	c := f.callList()
	if !strings.Contains(c, "POST /v1/nodes/a1/release") || strings.Contains(c, "/v1/nodes/p1/release") {
		t.Errorf("calls: %s", c)
	}
	if b := f.bodies["POST /v1/nodes/a1/release"]; b["delete"] == true {
		t.Errorf("a withdrawal must not ask for deletion: %v", b)
	}
}

func TestProjectDeleteAlreadyReleasedIsSuccess(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(nil))
	f.nodes["p1"]["status"] = "released"
	if ds := h.destroy(st); hasError(ds) {
		t.Fatal(diagText(ds))
	}
}

func TestProjectUpdateLimitsKeepsKeysTheConfigNeverNamed(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(nil))
	// The server added a default availability when it created the project.
	f.nodes["p1"]["limit"] = map[string]any{"cores": 8, "ram": 16, "ws-profile-gpu": 1}
	st, ds := h.apply(st, baseCfg(map[string]any{"limits": map[string]any{"cores": 16, "ram": 16}}))
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	lim, _ := f.bodies["POST /v1/nodes/p1/request-change"]["limit"].(map[string]any)
	if lim["cores"] != float64(16) || lim["ws-profile-gpu"] != float64(1) {
		t.Errorf("request-change must carry the server's other keys: %v", lim)
	}
	// A key removed from the configuration is no longer managed and stays as the server has it (set it to 0 to give it back).
	_, ds = h.apply(st, baseCfg(map[string]any{"limits": map[string]any{"cores": 16}}))
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	lim, _ = f.bodies["POST /v1/nodes/p1/request-change"]["limit"].(map[string]any)
	if lim["ram"] != float64(16) || lim["ws-profile-gpu"] != float64(1) {
		t.Errorf("limit = %v", lim)
	}
}

func TestProjectImportReadsAllAttributes(t *testing.T) {
	f := newFakeProjects(t)
	f.nodes["p9"] = proj("p9", "Imported", node{
		"status": "approved", "termination_date": "2027-01-31", "funding_budget_ids": []string{"b1"},
		"limit": map[string]int{"cores": 2}, "bindings": approvedBinding(),
		"authorized_users": []node{{"token": "user:x@dhbw.de", "role": "member"}},
	})
	h := newResHarness(t, f.URL)
	vt := h.typ(projType)
	ir, err := h.srv.ImportResourceState(context.Background(), &tfprotov6.ImportResourceStateRequest{TypeName: projType, ID: "p9"})
	if err != nil || hasError(ir.Diagnostics) || len(ir.ImportedResources) != 1 {
		t.Fatalf("import: %v %v", err, diagText(ir.Diagnostics))
	}
	imported, err := ir.ImportedResources[0].State.Unmarshal(vt)
	if err != nil {
		t.Fatal(err)
	}
	st, ds := h.refresh(imported)
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	m := attrs(t, st)
	for k, want := range map[string]string{"id": "p9", "name": "Imported", "parent_id": "b1", "status": "approved", "keystone_project_id": "ks-1", "termination_date": "2027-01-31", "wait_timeout": "10m"} {
		if got := str(t, m[k]); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	var limits map[string]tftypes.Value
	_ = m["limits"].As(&limits)
	if len(limits) != 1 || num(t, limits["cores"]) != 2 {
		t.Errorf("limits = %v", limits)
	}
	var members []tftypes.Value
	_ = m["members"].As(&members)
	if len(members) != 1 || str(t, attrs(t, members[0])["token"]) != "user:x@dhbw.de" {
		t.Errorf("members = %v", members)
	}
}

func TestProjectRefreshIgnoresLimitKeysTheServerAdded(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(nil))
	f.nodes["p1"]["limit"] = map[string]int{"cores": 8, "ram": 16, "feature_x": 1}
	st, _ = h.refresh(st)
	var limits map[string]tftypes.Value
	_ = attrs(t, st)["limits"].As(&limits)
	if len(limits) != 2 {
		t.Errorf("limits = %v", limits)
	}
}

func TestProjectInvalidWaitTimeoutIsRejected(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	vt := h.typ(projType)
	cfg := h.dyn(vt, val(t, vt, baseCfg(map[string]any{"wait_timeout": "bald"})))
	vr, err := h.srv.ValidateResourceConfig(context.Background(), &tfprotov6.ValidateResourceConfigRequest{TypeName: projType, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if !hasError(vr.Diagnostics) || !strings.Contains(diagText(vr.Diagnostics), "wait_timeout") {
		t.Errorf("got %q", diagText(vr.Diagnostics))
	}
}

func TestProjectMembersSpellingOfTheServerDoesNotDiff(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	members := []any{map[string]any{"token": "group:Kurs#member", "role": "Member"}}
	st, ds := h.apply(h.null(), baseCfg(map[string]any{"members": members}))
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	f.nodes["p1"]["authorized_users"] = []node{{"token": "group:Kurs", "role": "member"}}
	st2, _ := h.refresh(st)
	if _, ds := h.apply(st2, baseCfg(map[string]any{"members": members})); hasError(ds) || strings.Count(f.callList(), "request-change") > 0 {
		t.Errorf("calls: %s", f.callList())
	}
}

func TestProjectTwoWaitingChangesOfDifferentAttributesDoNotDropEachOther(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(map[string]any{"termination_date": "2027-03-31"}))
	f.changePending = true
	cfg1 := baseCfg(map[string]any{"termination_date": "2027-03-31", "limits": map[string]any{"cores": 16, "ram": 16}})
	st, ds := h.apply(st, cfg1)
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	cfg2 := baseCfg(map[string]any{"termination_date": "2027-09-30", "limits": map[string]any{"cores": 16, "ram": 16}})
	st, ds = h.apply(st, cfg2)
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	pend := f.nodes["p1"]["allocations"].([]node)[0]["pending"].(node)
	if pend["limit"] == nil || pend["termination_date"] != "2027-09-30" {
		t.Fatalf("the proposal must carry both changes: %v", pend)
	}
	st, _ = h.refresh(st)
	for i := 0; i < 2; i++ {
		var ds2 []*tfprotov6.Diagnostic
		st, ds2 = h.apply(st, cfg2)
		if hasError(ds2) {
			t.Fatal(diagText(ds2))
		}
		st, _ = h.refresh(st)
	}
	if n := strings.Count(f.callList(), "request-change"); n != 2 {
		t.Errorf("want two request-changes (one per config change), got %d", n)
	}
}

func TestProjectRemovingALimitKeyFilesNoEmptyRequest(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(map[string]any{"limits": map[string]any{"cores": 8, "ram": 16, "extra": 1}}))
	st, ds := h.apply(st, baseCfg(nil))
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if strings.Contains(f.callList(), "request-change") {
		t.Errorf("a request that changes nothing was filed: %s", f.callList())
	}
	var limits map[string]tftypes.Value
	_ = attrs(t, st)["limits"].As(&limits)
	if len(limits) != 2 {
		t.Errorf("state limits = %v", limits)
	}
}

// planned returns the planned value of attribute name.
func planned(t *testing.T, h *resHarness, pr *tfprotov6.PlanResourceChangeResponse, name string) tftypes.Value {
	t.Helper()
	v, err := pr.PlannedState.Unmarshal(h.typ(projType))
	if err != nil {
		t.Fatal(err)
	}
	return attrs(t, v)[name]
}

func TestProjectUpdateKeepsTheKeystoneIDAndMembersInThePlan(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(nil))
	f.nodes["p1"]["authorized_users"] = []node{{"token": "user:a@dhbw.de", "role": "member"}}
	st, _ = h.refresh(st)
	for name, cfg := range map[string]map[string]any{
		"rename":       baseCfg(map[string]any{"name": "Lab 2"}),
		"limit change": baseCfg(map[string]any{"limits": map[string]any{"cores": 16, "ram": 16}}),
	} {
		pr := h.plan(st, cfg)
		if hasError(pr.Diagnostics) {
			t.Fatal(diagText(pr.Diagnostics))
		}
		if ks := planned(t, h, pr, "keystone_project_id"); !ks.IsKnown() || str(t, ks) != "ks-1" {
			t.Errorf("%s: keystone_project_id must stay known (references would be replaced), planned %v", name, ks)
		}
		if ms := planned(t, h, pr, "members"); !ms.IsKnown() || ms.IsNull() {
			t.Errorf("%s: members not configured must keep the state, planned %v", name, ms)
		}
	}
	// The apply agrees with the plan.
	if _, ds := h.apply(st, baseCfg(map[string]any{"name": "Lab 2"})); hasError(ds) {
		t.Fatal(diagText(ds))
	}
}

func TestProjectEmptyKeystoneIDStaysUnknownOnUpdate(t *testing.T) {
	// A project that still waits may be approved between plan and apply; its id must be able to arrive.
	f := newFakeProjects(t)
	f.createStatus = "pending"
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(map[string]any{"wait_for_active": false}))
	pr := h.plan(st, baseCfg(map[string]any{"wait_for_active": false, "name": "Lab 2"}))
	if ks := planned(t, h, pr, "keystone_project_id"); ks.IsKnown() {
		t.Errorf("an empty keystone_project_id must stay unknown on an update, planned %v", ks)
	}
}

func TestProjectTerminationDateMustBeADate(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	vt := h.typ(projType)
	for date, ok := range map[string]bool{"2027-03-31": true, "2027-03-31T00:00:00Z": false, "31.03.2027": false, "2027-3-31": false} {
		cfg := h.dyn(vt, val(t, vt, baseCfg(map[string]any{"termination_date": date})))
		vr, err := h.srv.ValidateResourceConfig(context.Background(), &tfprotov6.ValidateResourceConfigRequest{TypeName: projType, Config: cfg})
		if err != nil {
			t.Fatal(err)
		}
		if hasError(vr.Diagnostics) == ok {
			t.Errorf("%q: valid=%v, diagnostics %q", date, ok, diagText(vr.Diagnostics))
		}
	}
}

func TestProjectChangeRequestCarriesOnlyWhatDiffersFromTheGrant(t *testing.T) {
	f := newFakeProjects(t)
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(map[string]any{"termination_date": "2027-03-31"}))
	// End only: the unchanged limit stays out (it would switch off "always the maximum" and show "X → X").
	st, ds := h.apply(st, baseCfg(map[string]any{"termination_date": "2027-06-30"}))
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	b := f.bodies["POST /v1/nodes/p1/request-change"]
	if b["termination_date"] != "2027-06-30" || b["limit"] != nil {
		t.Errorf("end-only change body = %v", b)
	}
	// Limit only: the unchanged end stays out.
	if _, ds := h.apply(st, baseCfg(map[string]any{"termination_date": "2027-06-30", "limits": map[string]any{"cores": 4, "ram": 16}})); hasError(ds) {
		t.Fatal(diagText(ds))
	}
	b = f.bodies["POST /v1/nodes/p1/request-change"]
	if lim, _ := b["limit"].(map[string]any); lim["cores"] != float64(4) || b["termination_date"] != nil {
		t.Errorf("limit-only change body = %v", b)
	}
	if n := strings.Count(f.callList(), "request-change"); n != 2 {
		t.Errorf("want two request-changes, got %d", n)
	}
}

func TestProjectChangeOfTheEndOfAWaitingProjectIsReadBack(t *testing.T) {
	f := newFakeProjects(t)
	f.createStatus = "pending"
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(map[string]any{"wait_for_active": false, "termination_date": "2027-03-31"}))
	cfg := baseCfg(map[string]any{"wait_for_active": false, "termination_date": "2027-09-30"})
	st, ds := h.apply(st, cfg)
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if b := f.bodies["POST /v1/nodes/p1/request-change"]; b["termination_date"] != "2027-09-30" || b["limit"] != nil {
		t.Errorf("change body = %v", b)
	}
	st, _ = h.refresh(st)
	if got := str(t, attrs(t, st)["termination_date"]); got != "2027-09-30" {
		t.Errorf("termination_date = %q", got)
	}
	h.apply(st, cfg)
	if n := strings.Count(f.callList(), "request-change"); n != 1 {
		t.Errorf("want one request-change in total, got %d", n)
	}
}

func TestProjectDestroyWhereDeletionIsOffFallsBackToReleaseWithWarning(t *testing.T) {
	f := newFakeProjects(t)
	f.deleteOff = true
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(nil))
	ds := h.destroy(st)
	if hasError(ds) || !strings.Contains(warnText(ds), "nur freigegeben") {
		t.Fatalf("want a warning that the project was only released, got %s", diagText(ds))
	}
	if n := strings.Count(f.callList(), "POST /v1/nodes/p1/release"); n != 2 || f.bodies["POST /v1/nodes/p1/release"]["delete"] == true || f.nodes["p1"]["status"] != "released" {
		t.Errorf("calls %s, last body %v, status %v", f.callList(), f.bodies["POST /v1/nodes/p1/release"], f.nodes["p1"]["status"])
	}
}

func TestProjectDestroyConflictOfAnotherKindStaysAnError(t *testing.T) {
	f := newFakeProjects(t)
	f.releaseStatus = 409
	h := newResHarness(t, f.URL)
	st, _ := h.apply(h.null(), baseCfg(nil))
	if ds := h.destroy(st); !hasError(ds) || !strings.Contains(diagText(ds), "Konflikt") {
		t.Fatalf("want the conflict of the plain release as an error, got %s", diagText(ds))
	}
}
