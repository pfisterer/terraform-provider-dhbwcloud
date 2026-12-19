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

func (durationValidator) Description(context.Context) string { return "Dauer wie 90s oder 10m" }
func (v durationValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (durationValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if d, err := time.ParseDuration(req.ConfigValue.ValueString()); err != nil || d <= 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Ungültige Dauer", fmt.Sprintf("wait_timeout muss eine Dauer größer als null sein, z. B. 90s oder 10m; erhalten %q.", req.ConfigValue.ValueString()))
	}
}

// dateRE is the only spelling of termination_date the server keeps as given (it stores the date without time); any other spelling would differ after every refresh and file a change on every apply.
var dateRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// keepKeystoneID keeps keystone_project_id from the state in every plan once it is set: the OpenStack project of a node never changes after it is bound, so a rename or a change of limits must not make it unknown, which would plan the replacement of everything that references it (openstack_* resources take the project id as ForceNew). While it is still empty it stays unknown on an update, so an approval between plan and apply is picked up.
type keepKeystoneID struct{}

func (keepKeystoneID) Description(context.Context) string {
	return "Behält die einmal gesetzte keystone_project_id aus dem State."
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
		Description: "Ein Projekt im Self-Service der DHBW Cloud. Das Projekt wird bei einem Budget beantragt (parent_id) und entsteht erst, wenn die Verwaltenden des Budgets es genehmigt haben, sofern das Budget nicht automatisch genehmigt. Achtung: terraform destroy eines genehmigten Projekts gibt es frei und löscht es endgültig, einschließlich aller Server, Volumes und Netze darin; das lässt sich nicht rückgängig machen. Wartet das Projekt noch auf Genehmigung, zieht destroy nur den Antrag zurück.",
		Attributes: map[string]schema.Attribute{
			"id":   schema.StringAttribute{Computed: true, Description: "Knoten-ID des Projekts im Self-Service.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, Description: "Name des Projekts. Eine Umbenennung wirkt sofort und braucht keine Genehmigung."},
			"parent_id": schema.StringAttribute{Required: true, Description: "ID des Budgets, bei dem das Projekt beantragt wird und aus dem es seine Ressourcen bezieht. Eine Änderung ersetzt das Projekt, also löscht das alte endgültig.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"limits": schema.MapAttribute{Required: true, ElementType: types.Int64Type, Description: "Beantragte Ressourcen (Ressource zu Menge), z. B. cores (Kerne), ram (Arbeitsspeicher in GB) und storage (Speicher in GB). Die Schlüssel sind die IDs der Ressourcen, wie sie das Portal und GET /v1/config der os-mgt-API nennen; ein unbekannter Schlüssel wird beim Apply abgelehnt. Eine spätere Änderung ist ein Änderungsantrag und kann auf Genehmigung warten; solange er wartet, zeigen State und Refresh die beantragten Werte, erst nach der Entscheidung die genehmigten. Ein Antrag enthält nur, was sich gegenüber dem Genehmigten ändert oder schon im wartenden Antrag steht; eine reine Änderung des Enddatums lässt die Ressourcen also unberührt. Wird der Antrag abgelehnt oder anders genehmigt, zeigt der nächste Plan den Unterschied, und ein Apply stellt den Antrag erneut, bis du die Konfiguration anpasst. Vom Server ergänzte Schlüssel, die hier nicht stehen, werden ignoriert; ein Schlüssel, den du aus der Konfiguration entfernst, wird nicht mehr verwaltet und behält seinen Wert (setze ihn auf 0, um ihn zurückzugeben)."},
			"termination_date": schema.StringAttribute{Optional: true, Computed: true, Validators: []validator.String{stringvalidator.RegexMatches(dateRE, "muss ein Datum der Form JJJJ-MM-TT sein, z. B. 2027-03-31")}, Description: "Enddatum des Projekts als Datum (JJJJ-MM-TT, ohne Uhrzeit; so speichert es der Server). Ohne Angabe gilt das spätestmögliche Ende des Budgets. Eine Änderung ist ein Änderungsantrag und kann auf Genehmigung warten; solange sie wartet, zeigt der State das beantragte Datum. Nach einer Ablehnung zeigt der nächste Plan den Unterschied, und ein Apply stellt den Antrag erneut.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"members": schema.ListNestedAttribute{Optional: true, Computed: true, Description: "Personen und Gruppen mit Zugriff auf das Projekt. Ohne Angabe bleiben die Mitglieder unverändert; eine leere Liste entfernt alle.",
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"token": schema.StringAttribute{Required: true, Description: "user:<E-Mail> oder group:<Name>."},
					"role":  schema.StringAttribute{Required: true, Description: "member oder reader."},
				}},
			},
			"reason":          schema.StringAttribute{Optional: true, Description: "Begründung des Antrags; sie wird beim Anlegen und bei Änderungsanträgen mitgeschickt und nicht aus dem Portal zurückgelesen."},
			"wait_for_active": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true), Description: "Beim Anlegen warten, bis das Projekt genehmigt und in OpenStack eingerichtet ist. Standard true."},
			"wait_timeout": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(defaultWaitTimeout), Validators: []validator.String{durationValidator{}},
				Description: "Wie lange beim Anlegen auf die Genehmigung gewartet wird, z. B. 10m. Danach endet der Lauf mit einer Warnung, nicht mit einem Fehler; das Projekt bleibt als Antrag (status = pending) im State, ein weiterer Lauf stellt keinen zweiten Antrag. Abhängige Ressourcen sehen dann keystone_project_id = \"\" und müssen damit umgehen können, z. B. mit einer precondition. Wurde der Antrag abgelehnt, entfernt der nächste Refresh das Projekt aus dem State, und der nächste Lauf stellt den Antrag erneut (die Verwaltenden werden wieder benachrichtigt)."},
			"status": schema.StringAttribute{Computed: true, Description: "Status im Self-Service, z. B. pending (wartet auf Genehmigung) oder approved. Bei einer Änderung am Projekt zeigt der Plan ihn als (known after apply), weil sich der Status bis zum Apply ändern kann (etwa durch eine Genehmigung)."},
			"keystone_project_id": schema.StringAttribute{Computed: true, Description: "ID des OpenStack-Projekts; leer, solange das Projekt nicht eingerichtet ist. Einmal gesetzt ändert sie sich nicht mehr, auch nicht bei Änderungen am Projekt; Ressourcen, die sie verwenden, werden deshalb nicht ersetzt.",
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
		msg := "Der Provider ist nicht konfiguriert."
		if r.clients != nil && r.clients.OSMgtErr != nil {
			msg = r.clients.OSMgtErr.Error()
		}
		diags.AddError("os-mgt nicht konfiguriert", msg)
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
		diags.AddError("os-mgt nicht erreichbar", err.Error())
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
		resp.Diagnostics.AddError("os-mgt nicht erreichbar", err.Error())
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
		resp.Diagnostics.AddWarning("Warten auf das Projekt abgebrochen", d.Summary()+": "+d.Detail())
	}
	if final != nil {
		st, dg = stateFromNode(ctx, st, *final, true)
		resp.Diagnostics.Append(dg...)
		resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
	}
	switch outcome {
	case waitPending:
		resp.Diagnostics.AddWarning("Projekt wartet auf Genehmigung", fmt.Sprintf("Projekt wartet auf Genehmigung durch die Verwaltenden des Budgets %s. Der Antrag ist gestellt und im State vermerkt (status = pending); ein weiterer Lauf stellt keinen zweiten Antrag. Genehmigen die Verwaltenden, zeigt ein Refresh den neuen Status. Bis dahin ist keystone_project_id leer. Wartezeit: %s.", budgetName(ctx, c, plan.ParentID.ValueString()), st.WaitTimeout.ValueString()))
	case waitNoBinding:
		resp.Diagnostics.AddWarning("OpenStack-Projekt noch nicht eingerichtet", fmt.Sprintf("Das Projekt ist genehmigt, aber nach %s noch nicht in OpenStack eingerichtet (keystone_project_id ist leer). Ein weiterer Lauf oder Refresh übernimmt die ID, sobald sie vorliegt.", st.WaitTimeout.ValueString()))
	case waitRejected:
		resp.Diagnostics.AddError("Projektantrag abgelehnt", "Die Verwaltenden des Budgets haben den Antrag abgelehnt oder das Projekt wurde beendet.")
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
		resp.Diagnostics.AddError("Kein Projekt", fmt.Sprintf("Der Knoten %q ist kein Projekt.", state.ID.ValueString()))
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
			resp.Diagnostics.AddError("os-mgt nicht erreichbar", err.Error())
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
			resp.Diagnostics.AddError("os-mgt nicht erreichbar", err.Error())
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
		resp.Diagnostics.AddError("Projekt nicht mehr vorhanden", fmt.Sprintf("Das Projekt %q wurde nach der Änderung nicht mehr gefunden.", id))
		return
	}
	if changed && changePending(n) {
		resp.Diagnostics.AddWarning("Änderung wartet auf Genehmigung", fmt.Sprintf("Die Änderung am Projekt %q ist beantragt und wartet auf Genehmigung durch die Verwaltenden des Budgets %s. Bis dahin gelten die bisherigen Werte; State und Plan führen die beantragten Werte, ein weiterer Lauf mit unveränderter Konfiguration stellt keinen neuen Antrag.", plan.Name.ValueString(), budgetName(ctx, c, plan.ParentID.ValueString())))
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
					resp.Diagnostics.AddError("os-mgt nicht erreichbar", err.Error())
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
			resp.Diagnostics.AddError("Antrag nicht gefunden", fmt.Sprintf("Das Projekt %q wartet auf Genehmigung, hat aber keine offene Zuteilung, die sich zurückziehen ließe. Es wurde nichts gelöscht; zieh den Antrag im Portal zurück.", id))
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
		resp.Diagnostics.AddError("os-mgt nicht erreichbar", err.Error())
		return
	}
	if rr.StatusCode() == 409 {
		// Where deleting for good is switched off, the server refuses delete with 409; a plain release still ends the project (its resources are returned and deprovisioned, the node stays as released). If the 409 had another cause (the project left approved meanwhile), the plain release is refused as well and that answer is reported.
		plain, err := c.ReleaseNodeWithResponse(ctx, id, osmgt.TreeReleaseNodeRequest{})
		if err != nil {
			resp.Diagnostics.AddError("os-mgt nicht erreichbar", err.Error())
			return
		}
		if plain.StatusCode() == 200 {
			resp.Diagnostics.AddWarning("Projekt freigegeben, nicht gelöscht", fmt.Sprintf("Diese DHBW-Cloud-Instanz erlaubt kein endgültiges Löschen von Projekten. Das Projekt %q wurde deshalb nur freigegeben: Seine Ressourcen gehen an das Budget zurück und es wird in OpenStack abgebaut, im Portal bleibt es als freigegeben sichtbar. Antwort auf das Löschen: %s", id, APIError("os-mgt", rr.StatusCode(), rr.Body).Detail()))
			return
		}
		rr = plain
	}
	if rr.StatusCode() != 200 && rr.StatusCode() != 404 {
		resp.Diagnostics.Append(APIError("os-mgt", rr.StatusCode(), rr.Body))
	}
}
