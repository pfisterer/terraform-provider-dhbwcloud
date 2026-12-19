package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	osmgt "github.com/pfisterer/openstack-management-api/client-go"
)

var (
	_ resource.Resource                = (*projectResource)(nil)
	_ resource.ResourceWithConfigure   = (*projectResource)(nil)
	_ resource.ResourceWithImportState = (*projectResource)(nil)
)

// projectPollInterval is how often Create asks the API whether the project is approved; tests shorten it.
var projectPollInterval = 5 * time.Second

const defaultWaitTimeout = "10m"

// NewProjectResource creates the resource dhbwcloud_project: a project requested from a budget through POST /v1/nodes (parent_id and limit, one allocation), renamed with PUT, changed with request-change and released for good on destroy.
func NewProjectResource() resource.Resource { return &projectResource{} }

type projectResource struct{ clients *Clients }

type memberModel struct {
	Token types.String `tfsdk:"token"`
	Role  types.String `tfsdk:"role"`
}

var memberAttrTypes = map[string]attr.Type{"token": types.StringType, "role": types.StringType}

// projectResourceModel is the state of dhbwcloud_project. reason and the two wait settings exist only here: the API never reports them back in a form that could be compared, so Read keeps the prior values.
type projectResourceModel struct {
	ID              types.String `tfsdk:"id"`
	Name            types.String `tfsdk:"name"`
	ParentID        types.String `tfsdk:"parent_id"`
	Limits          types.Map    `tfsdk:"limits"`
	TerminationDate types.String `tfsdk:"termination_date"`
	Members         types.List   `tfsdk:"members"`
	Reason          types.String `tfsdk:"reason"`
	WaitForActive   types.Bool   `tfsdk:"wait_for_active"`
	WaitTimeout     types.String `tfsdk:"wait_timeout"`
	Status          types.String `tfsdk:"status"`
	KeystoneProject types.String `tfsdk:"keystone_project_id"`
}

func (r *projectResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

// durationValidator accepts Go durations above zero such as 10m or 90s.
type durationValidator struct{}

func (durationValidator) Description(context.Context) string { return "A duration such as 90s or 10m" }
func (v durationValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (durationValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if d, err := time.ParseDuration(req.ConfigValue.ValueString()); err != nil || d <= 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid duration", fmt.Sprintf("wait_timeout must be a duration greater than zero, e.g. 90s or 10m; got %q.", req.ConfigValue.ValueString()))
	}
}

// dateRE is the only spelling of termination_date the server keeps as given (it stores the date without time); any other spelling would differ after every refresh and file a change on every apply.
var dateRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// keepKeystoneID keeps keystone_project_id from the state in every plan once it is set: the OpenStack project of a node never changes after it is bound, so a rename or a change of limits must not make it unknown, which would plan the replacement of everything that references it (openstack_* resources take the project id as ForceNew). While it is still empty it stays unknown on an update, so an approval between plan and apply is picked up.
type keepKeystoneID struct{}

func (keepKeystoneID) Description(context.Context) string {
	return "Keeps the keystone_project_id from the state once it has been set."
}
func (m keepKeystoneID) MarkdownDescription(ctx context.Context) string { return m.Description(ctx) }
func (keepKeystoneID) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() || req.StateValue.IsUnknown() || req.StateValue.ValueString() == "" || !req.PlanValue.IsUnknown() {
		return
	}
	resp.PlanValue = req.StateValue
}

func (r *projectResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A project in the DHBW Cloud self-service. The project is requested from a budget (parent_id) and only comes into existence once the budget's administrators have approved it, unless the budget approves automatically. Caution: terraform destroy of an approved project releases it and deletes it permanently, including all servers, volumes and networks in it; this cannot be undone. If the project is still waiting for approval, destroy only withdraws the request.",
		Attributes: map[string]schema.Attribute{
			"id":   schema.StringAttribute{Computed: true, Description: "Node ID of the project in the self-service.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, Description: "Name of the project. A rename takes effect immediately and needs no approval."},
			"parent_id": schema.StringAttribute{Required: true, Description: "ID of the budget the project is requested from and draws its resources from. A change replaces the project, so the old one is deleted permanently.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"limits": schema.MapAttribute{Required: true, ElementType: types.Int64Type, Description: "Requested resources (resource to amount), e.g. cores, ram (memory in GB) and storage (storage in GB). The keys are the resource IDs as the portal and GET /v1/config of the os-mgt API name them; an unknown key is rejected on apply. A later change is a change request and may wait for approval; while it waits, state and refresh show the requested values, and only after the decision the approved ones. A request contains only what differs from the approved state or is already in the pending request; a pure change of the end date therefore leaves the resources untouched. If the request is rejected or approved differently, the next plan shows the difference, and an apply files the request again until you adjust the configuration. Keys added by the server that are not listed here are ignored; a key you remove from the configuration is no longer managed and keeps its value (set it to 0 to give it back)."},
			"termination_date": schema.StringAttribute{Optional: true, Computed: true, Validators: []validator.String{stringvalidator.RegexMatches(dateRE, "must be a date of the form YYYY-MM-DD, e.g. 2027-03-31")}, Description: "End date of the project as a date (YYYY-MM-DD, without a time of day; this is how the server stores it). If not set, the latest possible end of the budget applies. A change is a change request and may wait for approval; while it waits, the state shows the requested date. After a rejection the next plan shows the difference, and an apply files the request again.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"members": schema.ListNestedAttribute{Optional: true, Computed: true, Description: "People and groups with access to the project. If not set, the members stay unchanged; an empty list removes all.",
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"token": schema.StringAttribute{Required: true, Description: "user:<email> or group:<name>."},
					"role":  schema.StringAttribute{Required: true, Description: "member or reader."},
				}},
			},
			"reason":          schema.StringAttribute{Optional: true, Description: "Reason for the request; it is sent on create and with change requests and is not read back from the portal."},
			"wait_for_active": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true), Description: "On create, wait until the project has been approved and set up in OpenStack. Default true."},
			"wait_timeout": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(defaultWaitTimeout), Validators: []validator.String{durationValidator{}},
				Description: "How long to wait for approval on create, e.g. 10m. After that the run ends with a warning, not an error; the project stays in the state as a request (status = pending), and another run does not file a second request. Dependent resources then see keystone_project_id = \"\" and must be able to cope with that, e.g. with a precondition. If the request was rejected, the next refresh removes the project from the state, and the next run files the request again (the administrators are notified again)."},
			"status": schema.StringAttribute{Computed: true, Description: "Status in the self-service, e.g. pending (waiting for approval) or approved. When the project is changed, the plan shows it as (known after apply), because the status can change before the apply (for example through an approval)."},
			"keystone_project_id": schema.StringAttribute{Computed: true, Description: "ID of the OpenStack project; empty until the project has been set up. Once set, it does not change any more, not even when the project is changed; resources that use it are therefore not replaced.",
				PlanModifiers: []planmodifier.String{keepKeystoneID{}}},
		},
	}
}

func (r *projectResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c, ok := dataSourceClients(req.ProviderData, &resp.Diagnostics); ok {
		r.clients = c
	}
}

func (r *projectResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// api returns the os-mgt client or reports why there is none.
func (r *projectResource) api(diags *diag.Diagnostics) *osmgt.ClientWithResponses {
	if r.clients == nil || r.clients.OSMgt == nil {
		msg := "The provider is not configured."
		if r.clients != nil && r.clients.OSMgtErr != nil {
			msg = r.clients.OSMgtErr.Error()
		}
		diags.AddError("os-mgt not configured", msg)
		return nil
	}
	return r.clients.OSMgt
}

func ptr[T any](v T) *T { return &v }

func quotaOf(ctx context.Context, m types.Map, diags *diag.Diagnostics) osmgt.CommonProjectQuota {
	raw := map[string]int64{}
	diags.Append(m.ElementsAs(ctx, &raw, false)...)
	q := osmgt.CommonProjectQuota{}
	for k, v := range raw {
		q[k] = int(v)
	}
	return q
}

func membersOf(ctx context.Context, l types.List, diags *diag.Diagnostics) []osmgt.CommonAuthorizedUser {
	var ms []memberModel
	diags.Append(l.ElementsAs(ctx, &ms, false)...)
	out := make([]osmgt.CommonAuthorizedUser, 0, len(ms))
	for _, m := range ms {
		out = append(out, osmgt.CommonAuthorizedUser{Token: ptr(m.Token.ValueString()), Role: ptr(m.Role.ValueString())})
	}
	return out
}

func known(s types.String) bool { return !s.IsNull() && !s.IsUnknown() }

// getProject reads a project node; found is false for 404 (no diagnostics then).
func getProject(ctx context.Context, c *osmgt.ClientWithResponses, id string) (n osmgt.ModelNode, found bool, diags diag.Diagnostics) {
	r, err := c.GetNodeWithResponse(ctx, id)
	if err != nil {
		diags.AddError("os-mgt not reachable", err.Error())
		return n, false, diags
	}
	switch {
	case r.StatusCode() == 404:
		return n, false, diags
	case r.JSON200 == nil:
		diags.Append(APIError("os-mgt", r.StatusCode(), r.Body))
		return n, false, diags
	}
	return *r.JSON200, true, diags
}

// budgetName is what a message names for the budget id: its name, else the id (the name is only for the reader, a failed lookup must not hide the real message).
func budgetName(ctx context.Context, c *osmgt.ClientWithResponses, id string) string {
	if n, found, dg := getProject(ctx, c, id); found && !dg.HasError() && n.Name != nil && *n.Name != "" {
		return *n.Name
	}
	return id
}

// keystoneID is the OpenStack project id of the node's binding, empty while it is not set up.
func keystoneID(n osmgt.ModelNode) string {
	if n.Bindings != nil {
		if b, ok := (*n.Bindings)["openstack"]; ok {
			return deref(b.ExternalId)
		}
	}
	return ""
}

// parentOf is the budget a project was requested from: its first paying budget, or while it still waits, the budget of its first allocation.
func parentOf(n osmgt.ModelNode) string {
	if n.FundingBudgetIds != nil && len(*n.FundingBudgetIds) > 0 {
		return (*n.FundingBudgetIds)[0]
	}
	if n.Allocations != nil {
		for _, a := range *n.Allocations {
			if a.BudgetId != nil && *a.BudgetId != "" {
				return *a.BudgetId
			}
		}
	}
	return ""
}

// changePending reports whether the project has a change waiting for the managers of a budget: an allocation in change_pending or with pending changes.
func changePending(n osmgt.ModelNode) bool {
	if deref(n.Status) == "change_pending" {
		return true
	}
	if n.Allocations != nil {
		for _, a := range *n.Allocations {
			if deref(a.Status) == "change_pending" || a.Pending != nil {
				return true
			}
		}
	}
	return false
}

func nodeMembers(n osmgt.ModelNode) []memberModel {
	var out []memberModel
	if n.AuthorizedUsers != nil {
		for _, u := range *n.AuthorizedUsers {
			out = append(out, memberModel{Token: types.StringValue(deref(u.Token)), Role: types.StringValue(deref(u.Role))})
		}
	}
	return out
}

func membersList(ms []memberModel, diags *diag.Diagnostics) types.List {
	l, dg := types.ListValueFrom(context.Background(), types.ObjectType{AttrTypes: memberAttrTypes}, ms)
	diags.Append(dg...)
	return l
}

// sameMembers compares two member lists as sets in the server's spelling (memberKey).
func sameMembers(a, b []memberModel) bool {
	if len(a) != len(b) {
		return false
	}
	set := map[string]bool{}
	for _, m := range a {
		set[memberKey(m)] = true
	}
	for _, m := range b {
		if !set[memberKey(m)] {
			return false
		}
	}
	return true
}

// memberKey spells a member the way the server stores it: lower-case token and role, and "group:x#member" as "group:x".
func memberKey(m memberModel) string {
	tok := strings.ToLower(strings.TrimSpace(m.Token.ValueString()))
	if strings.HasPrefix(tok, "group:") {
		tok = strings.TrimSuffix(tok, "#member")
	}
	return tok + "|" + strings.ToLower(strings.TrimSpace(m.Role.ValueString()))
}

// stateFromNode builds the state from the API's node and the prior model (plan or state). With planned (after Create and Update) limits, members and a configured end date stay as planned: the API may not have applied them yet (change waiting for approval) and Terraform requires the result to match the plan. Without it (Read) the API's values win, except that limit keys the configuration never named are dropped, members that differ from the prior only in spelling keep it, and reason and the wait settings are kept (defaults when absent, e.g. after import).
func stateFromNode(ctx context.Context, prior projectResourceModel, n osmgt.ModelNode, planned bool) (projectResourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	pm, dg := nodeToProject(n)
	diags.Append(dg...)
	out := prior
	out.ID, out.Name, out.Status = pm.ID, pm.Name, pm.Status
	if planned && strings.TrimSpace(prior.Name.ValueString()) == pm.Name.ValueString() {
		out.Name = prior.Name // the server trims the name; the plan keeps its spelling
	}
	out.KeystoneProject = types.StringValue(keystoneID(n))
	if out.WaitForActive.IsNull() || out.WaitForActive.IsUnknown() {
		out.WaitForActive = types.BoolValue(true)
	}
	if !known(out.WaitTimeout) {
		out.WaitTimeout = types.StringValue(defaultWaitTimeout)
	}
	if !(planned && known(prior.TerminationDate)) {
		out.TerminationDate = strOrNull(effectiveEnd(n))
	}

	apiMembers := nodeMembers(n)
	priorMembers := []memberModel{}
	if !prior.Members.IsNull() && !prior.Members.IsUnknown() {
		diags.Append(prior.Members.ElementsAs(ctx, &priorMembers, false)...)
	}
	switch {
	case planned && !prior.Members.IsUnknown():
		// keep the planned list (null stays null)
	case !prior.Members.IsNull() && !prior.Members.IsUnknown() && sameMembers(priorMembers, apiMembers):
		out.Members = prior.Members
	case len(apiMembers) == 0 && prior.Members.IsNull():
		out.Members = types.ListNull(types.ObjectType{AttrTypes: memberAttrTypes})
	default:
		out.Members = membersList(apiMembers, &diags)
	}

	if p := parentOf(n); p != "" && (!known(prior.ParentID) || !planned && prior.ParentID.ValueString() != p && !inFunding(n, prior.ParentID.ValueString())) {
		out.ParentID = types.StringValue(p)
	}

	if !planned {
		priorKeys := map[string]int64{}
		if !prior.Limits.IsNull() && !prior.Limits.IsUnknown() {
			diags.Append(prior.Limits.ElementsAs(ctx, &priorKeys, false)...)
		}
		api := map[string]int64{}
		for k, v := range effectiveLimit(n) {
			if _, named := priorKeys[k]; named || len(priorKeys) == 0 {
				api[k] = int64(v)
			}
		}
		out.Limits, dg = types.MapValueFrom(ctx, types.Int64Type, api)
		diags.Append(dg...)
	}
	return out, diags
}

// effectiveLimit is what the project has or has asked for. A waiting project reports limit {} (only paying allocations are summed), so its request is read from the pending allocations. On an approved project a change that waits stays on the allocation (status change_pending, pending.limit) while the project keeps the granted limit, so the proposal counts, not the grant: otherwise every apply would file the same change again, notify the managers again and invalidate an approval in progress.
func effectiveLimit(n osmgt.ModelNode) map[string]int {
	out := map[string]int{}
	add := func(q *osmgt.CommonProjectQuota) {
		if q != nil {
			for k, v := range *q {
				out[k] += v
			}
		}
	}
	if n.Allocations != nil {
		for _, a := range *n.Allocations {
			switch deref(a.Status) {
			case "pending":
				add(a.Limit)
			case "approved":
				add(a.Limit)
			case "change_pending":
				if a.Pending != nil && a.Pending.Limit != nil {
					add(a.Pending.Limit)
				} else {
					add(a.Limit)
				}
			}
		}
	}
	if len(out) == 0 && n.Limit != nil {
		add(n.Limit)
	}
	return out
}

// sameQuota reports whether two limits name the same keys with the same amounts.
func sameQuota(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func sameDate(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// granted is what the project has been granted, without the proposal of a change that waits: the limit of its allocations (the project's own limit when they carry none) and its end. pendLimit and pendEnd report whether a waiting proposal on an allocation carries a limit or an end.
func granted(n osmgt.ModelNode) (limit map[string]int, end *string, pendLimit, pendEnd bool) {
	limit = map[string]int{}
	if n.Allocations != nil {
		for _, a := range *n.Allocations {
			switch deref(a.Status) {
			case "pending", "approved", "change_pending":
				if a.Limit != nil {
					for k, v := range *a.Limit {
						limit[k] += v
					}
				}
			}
			if deref(a.Status) == "change_pending" && a.Pending != nil {
				pendLimit = pendLimit || a.Pending.Limit != nil
				pendEnd = pendEnd || a.Pending.TerminationDate != nil
			}
		}
	}
	if len(limit) == 0 && n.Limit != nil {
		for k, v := range *n.Limit {
			limit[k] = v
		}
	}
	return limit, n.TerminationDate, pendLimit, pendEnd
}

// effectiveEnd is the end date the project has or, while a change of it waits on an allocation, the one asked for.
func effectiveEnd(n osmgt.ModelNode) *string {
	if n.Allocations != nil {
		for _, a := range *n.Allocations {
			if deref(a.Status) == "change_pending" && a.Pending != nil && a.Pending.TerminationDate != nil {
				return a.Pending.TerminationDate
			}
		}
	}
	return n.TerminationDate
}

// inFunding reports whether the budget pays for the project (or, while it waits, is the budget of one of its allocations), so a parent_id of the configuration that is one of several is not overwritten.
func inFunding(n osmgt.ModelNode, id string) bool {
	if n.FundingBudgetIds != nil {
		for _, b := range *n.FundingBudgetIds {
			if b == id {
				return true
			}
		}
	}
	if n.Allocations != nil {
		for _, a := range *n.Allocations {
			if deref(a.BudgetId) == id {
				return true
			}
		}
	}
	return false
}

func (r *projectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan projectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	c := r.api(&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	body := osmgt.TreeCreateNodeRequest{
		Kind: osmgt.TreeCreateNodeRequestKindProject, Name: ptr(plan.Name.ValueString()), ParentId: ptr(plan.ParentID.ValueString()),
		Limit: ptr(quotaOf(ctx, plan.Limits, &resp.Diagnostics)),
	}
	if known(plan.Reason) {
		body.Reason = ptr(plan.Reason.ValueString())
	}
	if known(plan.TerminationDate) {
		body.TerminationDate = ptr(plan.TerminationDate.ValueString())
	}
	if !plan.Members.IsNull() && !plan.Members.IsUnknown() {
		body.AuthorizedUsers = ptr(membersOf(ctx, plan.Members, &resp.Diagnostics))
	}
	if resp.Diagnostics.HasError() {
		return
	}
	cr, err := c.CreateNodeWithResponse(ctx, body)
	if err != nil {
		resp.Diagnostics.AddError("os-mgt not reachable", err.Error())
		return
	}
	if cr.JSON201 == nil {
		resp.Diagnostics.Append(APIError("os-mgt", cr.StatusCode(), cr.Body))
		return
	}
	node := *cr.JSON201
	st, dg := stateFromNode(ctx, plan, node, true)
	resp.Diagnostics.Append(dg...)
	// Saved before waiting: whatever happens next, the request exists in the portal and the state must know it.
	resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
	if resp.Diagnostics.HasError() || !st.WaitForActive.ValueBool() {
		return
	}
	timeout, _ := time.ParseDuration(st.WaitTimeout.ValueString())
	final, outcome, wd := waitUntilActive(ctx, c, node, timeout)
	// The project exists from here on. Whatever ends the wait is a warning with the state kept: an error would taint the resource, and the next apply would release and delete it.
	for _, d := range wd {
		resp.Diagnostics.AddWarning("Waiting for the project aborted", d.Summary()+": "+d.Detail())
	}
	if final != nil {
		st, dg = stateFromNode(ctx, st, *final, true)
		resp.Diagnostics.Append(dg...)
		resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
	}
	switch outcome {
	case waitPending:
		resp.Diagnostics.AddWarning("Project waiting for approval", fmt.Sprintf("Project is waiting for approval by the administrators of budget %s. The request has been filed and recorded in the state (status = pending); another run does not file a second request. Once the administrators approve it, a refresh shows the new status. Until then keystone_project_id is empty. Wait time: %s.", budgetName(ctx, c, plan.ParentID.ValueString()), st.WaitTimeout.ValueString()))
	case waitNoBinding:
		resp.Diagnostics.AddWarning("OpenStack project not yet set up", fmt.Sprintf("The project is approved, but after %s it has still not been set up in OpenStack (keystone_project_id is empty). Another run or refresh picks up the ID once it is available.", st.WaitTimeout.ValueString()))
	case waitRejected:
		resp.Diagnostics.AddError("Project request rejected", "The budget's administrators rejected the request or the project was terminated.")
		resp.State.RemoveResource(ctx)
	}
}

type waitOutcome int

const (
	waitDone waitOutcome = iota
	waitPending
	waitNoBinding
	waitRejected
	waitFailed
)

// waitUntilActive polls the project until it is approved and carries its OpenStack project id, it ends (rejected, released, archived) or the time is up. start is the node Create got; the last node read is returned (nil when nothing was read).
func waitUntilActive(ctx context.Context, c *osmgt.ClientWithResponses, start osmgt.ModelNode, timeout time.Duration) (*osmgt.ModelNode, waitOutcome, diag.Diagnostics) {
	deadline := time.Now().Add(timeout)
	cur := start
	for {
		switch deref(cur.Status) {
		case "rejected", "released", "archived", "ended":
			return &cur, waitRejected, nil
		case "approved", "change_pending":
			if keystoneID(cur) != "" {
				return &cur, waitDone, nil
			}
		}
		if !time.Now().Before(deadline) {
			if s := deref(cur.Status); s == "approved" || s == "change_pending" {
				return &cur, waitNoBinding, nil
			}
			return &cur, waitPending, nil
		}
		select {
		case <-ctx.Done():
			return &cur, waitFailed, diag.Diagnostics{diag.NewErrorDiagnostic("Warten abgebrochen", ctx.Err().Error())}
		case <-time.After(min(projectPollInterval, max(time.Until(deadline), time.Millisecond))):
		}
		n, found, dg := getProject(ctx, c, deref(cur.Id))
		if dg.HasError() {
			return &cur, waitFailed, dg
		}
		if !found {
			return &cur, waitRejected, nil
		}
		cur = n
	}
}

func (r *projectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state projectResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	c := r.api(&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	n, found, dg := getProject(ctx, c, state.ID.ValueString())
	resp.Diagnostics.Append(dg...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Gone from the portal, released or archived (or turned down): the project does not exist for the configuration any more, so the next plan creates it again instead of failing here.
	switch deref(n.Status) {
	case "released", "archived", "rejected", "ended":
		found = false
	}
	if found && (n.Kind == nil || *n.Kind != osmgt.ModelNodeKindProject) {
		resp.Diagnostics.AddError("Not a project", fmt.Sprintf("The node %q is not a project.", state.ID.ValueString()))
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	st, dg := stateFromNode(ctx, state, n, false)
	resp.Diagnostics.Append(dg...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
}

func (r *projectResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state projectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	c := r.api(&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	// What was applied so far; a failing second call still leaves the first one in the state.
	cur := state
	cur.Reason, cur.WaitForActive, cur.WaitTimeout = plan.Reason, plan.WaitForActive, plan.WaitTimeout

	if !plan.Name.Equal(state.Name) {
		ur, err := c.UpdateNodeWithResponse(ctx, id, osmgt.TreeUpdateNodeRequest{Name: ptr(plan.Name.ValueString())})
		if err != nil {
			resp.Diagnostics.AddError("os-mgt not reachable", err.Error())
			return
		}
		if ur.JSON200 == nil {
			resp.Diagnostics.Append(APIError("os-mgt", ur.StatusCode(), ur.Body))
			return
		}
		cur.Name = plan.Name
		resp.Diagnostics.Append(resp.State.Set(ctx, &cur)...)
	}

	change := osmgt.TreeChangeNodeRequest{}
	changed := false
	if !plan.Limits.Equal(state.Limits) || (known(plan.TerminationDate) && !plan.TerminationDate.Equal(state.TerminationDate)) {
		// The server replaces the whole waiting proposal with the fields of the request, and request-change replaces the allocation's whole limit. So a request always carries the complete desired proposal: the limit with every key the configuration does not name (default availabilities, keys removed from the configuration) taken from what the server has now, and the end date. Nothing is filed when that equals what the server already has or waits for.
		current, found, dg := getProject(ctx, c, id)
		resp.Diagnostics.Append(dg...)
		if resp.Diagnostics.HasError() {
			return
		}
		if found {
			have := effectiveLimit(current)
			merged := osmgt.CommonProjectQuota{}
			for k, v := range have {
				merged[k] = v
			}
			for k, v := range quotaOf(ctx, plan.Limits, &resp.Diagnostics) {
				merged[k] = v
			}
			haveEnd := effectiveEnd(current)
			end := haveEnd
			if known(plan.TerminationDate) {
				end = ptr(plan.TerminationDate.ValueString())
			}
			sameEnd := sameDate(end, haveEnd)
			sameLimit := sameQuota(merged, have)
			if !sameLimit || !sameEnd {
				// Only what differs from the grant or is already part of the waiting proposal goes into the request (an absent field keeps the granted value, for the server's approval as for effectiveLimit and effectiveEnd). Sending an unchanged limit would switch off "always the maximum" on the project, validate the untouched limit again and show "X → X" in the history; sending an unchanged end would take an end-only change away from the route for projects with several allocations.
				grantedLimit, grantedEnd, pendLimit, pendEnd := granted(current)
				if !sameQuota(merged, grantedLimit) || pendLimit {
					change.Limit = &merged
				}
				if !sameDate(end, grantedEnd) || pendEnd {
					change.TerminationDate = end
				}
				changed = change.Limit != nil || change.TerminationDate != nil
			}
		}
	}
	if !plan.Members.IsUnknown() && !plan.Members.Equal(state.Members) {
		change.AuthorizedUsers = ptr(membersOf(ctx, plan.Members, &resp.Diagnostics))
		changed = true
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if changed {
		if known(plan.Reason) {
			change.Reason = ptr(plan.Reason.ValueString())
		}
		cr, err := c.RequestNodeChangeWithResponse(ctx, id, change)
		if err != nil {
			resp.Diagnostics.AddError("os-mgt not reachable", err.Error())
			return
		}
		if cr.JSON200 == nil {
			resp.Diagnostics.Append(APIError("os-mgt", cr.StatusCode(), cr.Body))
			return
		}
	}

	n, found, dg := getProject(ctx, c, id)
	resp.Diagnostics.Append(dg...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !found {
		resp.Diagnostics.AddError("Project no longer exists", fmt.Sprintf("The project %q was no longer found after the change.", id))
		return
	}
	if changed && changePending(n) {
		resp.Diagnostics.AddWarning("Change waiting for approval", fmt.Sprintf("The change to project %q has been requested and is waiting for approval by the administrators of budget %s. Until then the previous values apply; state and plan carry the requested values, and another run with unchanged configuration does not file a new request.", plan.Name.ValueString(), budgetName(ctx, c, plan.ParentID.ValueString())))
	}
	st, dg := stateFromNode(ctx, plan, n, true)
	resp.Diagnostics.Append(dg...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
}

func (r *projectResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state projectResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	c := r.api(&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	n, found, dg := getProject(ctx, c, id)
	resp.Diagnostics.Append(dg...)
	if resp.Diagnostics.HasError() || !found {
		return
	}
	switch deref(n.Status) {
	case "released", "archived", "rejected", "ended":
		return
	case "pending":
		// A request that was never approved is withdrawn by ending its pending allocations; nothing exists in OpenStack yet.
		withdrawn := 0
		if n.Allocations != nil {
			for _, a := range *n.Allocations {
				if deref(a.Status) != "pending" || a.Id == nil {
					continue
				}
				rr, err := c.ReleaseNodeWithResponse(ctx, *a.Id, osmgt.TreeReleaseNodeRequest{})
				if err != nil {
					resp.Diagnostics.AddError("os-mgt not reachable", err.Error())
					return
				}
				if rr.StatusCode() != 200 && rr.StatusCode() != 404 {
					resp.Diagnostics.Append(APIError("os-mgt", rr.StatusCode(), rr.Body))
					return
				}
				withdrawn++
			}
		}
		if withdrawn == 0 {
			resp.Diagnostics.AddError("Request not found", fmt.Sprintf("The project %q is waiting for approval but has no open allocation that could be withdrawn. Nothing was deleted; withdraw the request in the portal.", id))
			return
		}
		// Approved while the withdrawal ran: the project exists now, and destroying it was asked for.
		after, found, dg := getProject(ctx, c, id)
		resp.Diagnostics.Append(dg...)
		if resp.Diagnostics.HasError() || !found {
			return
		}
		switch deref(after.Status) {
		case "approved", "change_pending":
		default:
			return
		}
	}
	rr, err := c.ReleaseNodeWithResponse(ctx, id, osmgt.TreeReleaseNodeRequest{Delete: ptr(true)})
	if err != nil {
		resp.Diagnostics.AddError("os-mgt not reachable", err.Error())
		return
	}
	if rr.StatusCode() == 409 {
		// Where deleting for good is switched off, the server refuses delete with 409; a plain release still ends the project (its resources are returned and deprovisioned, the node stays as released). If the 409 had another cause (the project left approved meanwhile), the plain release is refused as well and that answer is reported.
		plain, err := c.ReleaseNodeWithResponse(ctx, id, osmgt.TreeReleaseNodeRequest{})
		if err != nil {
			resp.Diagnostics.AddError("os-mgt not reachable", err.Error())
			return
		}
		if plain.StatusCode() == 200 {
			resp.Diagnostics.AddWarning("Project released, not deleted", fmt.Sprintf("This DHBW Cloud instance does not allow permanent deletion of projects. The project %q was therefore only released: its resources go back to the budget and it is torn down in OpenStack, but it remains visible in the portal as released. Response to the delete: %s", id, APIError("os-mgt", rr.StatusCode(), rr.Body).Detail()))
			return
		}
		rr = plain
	}
	if rr.StatusCode() != 200 && rr.StatusCode() != 404 {
		resp.Diagnostics.Append(APIError("os-mgt", rr.StatusCode(), rr.Body))
	}
}
