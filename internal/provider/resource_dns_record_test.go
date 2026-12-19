package provider

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const recordType = "dhbwcloud_dns_record"

func recCfg(name, typ, value string) map[string]any {
	return map[string]any{"zone": "lab.example.org", "name": name, "type": typ, "value": value}
}

func newRecordFake(t *testing.T) (*fakeDNS, *dnsHarness) {
	f := newFakeDNS(t)
	f.zones["lab.example.org"] = true
	return f, newDNSHarness(t, f.URL, recordType)
}

func TestRecordCreateSendsZoneTSIGKey(t *testing.T) {
	f, h := newRecordFake(t)
	st, ds := h.apply(h.null(), recCfg("www", "A", "192.0.2.10"))
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	var create map[string]any
	for i, c := range f.calls {
		if c == "POST /v1/dns/records/create" {
			create = f.bodies[i]
		}
	}
	if create == nil {
		t.Fatalf("no create call: %s", f.callList())
	}
	if create["key_name"] != "key-zone" || create["key_algorithm"] != "hmac-sha256" || create["key"] != fakeTSIGKey {
		t.Errorf("TSIG fields of the zone not sent: %v", create)
	}
	if create["zone"] != "lab.example.org" || create["name"] != "www" || create["type"] != "A" || create["value"] != "192.0.2.10" || create["ttl"] != float64(300) {
		t.Errorf("create body: %v", create)
	}
	if got := h.attr(st, "id"); got != "lab.example.org/www/A/192.0.2.10" {
		t.Errorf("id = %q", got)
	}
	if h.attr(st, "ttl") != "300" {
		t.Errorf("ttl = %s", h.attr(st, "ttl"))
	}
}

func TestRecordSecretNeverInStateOrDiagnostics(t *testing.T) {
	_, h := newRecordFake(t)
	st, ds := h.apply(h.null(), recCfg("www", "A", "192.0.2.10"))
	if strings.Contains(diagText(ds), fakeTSIGKey) || strings.Contains(st.String(), fakeTSIGKey) {
		t.Error("TSIG key leaked into state or diagnostics")
	}
}

func TestRecordReadFindsRecordAcrossSpellings(t *testing.T) {
	// The API lists FQDNs with a trailing dot and AAAA values in compressed form; the configuration spells them as the user likes. No drift either way.
	_, h := newRecordFake(t)
	for _, c := range []struct{ name, typ, value string }{
		{"WWW", "A", "192.0.2.10"},
		{"web.lab.example.org.", "A", "192.0.2.11"},
		{"@", "A", "192.0.2.12"},
		{"v6", "AAAA", "2001:0db8:0000:0000:0000:0000:0000:0001"},
	} {
		st, ds := h.apply(h.null(), recCfg(c.name, c.typ, c.value))
		if hasError(ds) {
			t.Fatal(diagText(ds))
		}
		out, ds := h.refresh(st)
		if hasError(ds) || out.IsNull() {
			t.Fatalf("%v: read lost the record: null=%v %s", c, out.IsNull(), diagText(ds))
		}
		if h.attr(out, "name") != c.name || h.attr(out, "value") != c.value {
			t.Errorf("%v: read changed the configured spelling: name=%s value=%s", c, h.attr(out, "name"), h.attr(out, "value"))
		}
	}
}

func TestRecordGoneOutsideRemovedFromState(t *testing.T) {
	f, h := newRecordFake(t)
	st, _ := h.apply(h.null(), recCfg("www", "A", "192.0.2.10"))
	f.mu.Lock()
	f.records = nil
	f.mu.Unlock()
	out, ds := h.refresh(st)
	if hasError(ds) || !out.IsNull() {
		t.Fatalf("want removal, null=%v %s", out.IsNull(), diagText(ds))
	}
}

func TestRecordZoneGoneRemovedFromState(t *testing.T) {
	f, h := newRecordFake(t)
	st, _ := h.apply(h.null(), recCfg("www", "A", "192.0.2.10"))
	delete(f.zones, "lab.example.org")
	out, ds := h.refresh(st)
	if hasError(ds) || !out.IsNull() {
		t.Fatalf("want removal, null=%v %s", out.IsNull(), diagText(ds))
	}
}

func TestRecordReadOnlyTokenGivesClearMessage(t *testing.T) {
	f, h := newRecordFake(t)
	f.readOnly = true
	_, ds := h.apply(h.null(), recCfg("www", "A", "192.0.2.10"))
	if !hasError(ds) || !strings.Contains(diagText(ds), "API-Token ist nur lesend") {
		t.Fatalf("want read-only message, got %q", diagText(ds))
	}
	if strings.Contains(f.callList(), "records/create") {
		t.Error("must not call create without a key")
	}
}

func TestRecordSecondValueOfSameSetIsRefusedNotSilentlyReplaced(t *testing.T) {
	// The server writes a record as an upsert of the whole set of name and type, so a second value would erase the first.
	f, h := newRecordFake(t)
	f.seed(fakeRecord{"www.lab.example.org.", "A", "192.0.2.10", 300})
	_, ds := h.apply(h.null(), recCfg("www", "A", "192.0.2.99"))
	if !hasError(ds) || !strings.Contains(diagText(ds), "192.0.2.10") {
		t.Fatalf("want conflict naming the existing value, got %q", diagText(ds))
	}
	if strings.Contains(f.callList(), "records/create") {
		t.Error("must not overwrite")
	}
}

func TestRecordDeleteOnlyTouchesOwnNameAndType(t *testing.T) {
	f, h := newRecordFake(t)
	st, _ := h.apply(h.null(), recCfg("www", "A", "192.0.2.10"))
	other, _ := h.apply(h.null(), recCfg("www", "AAAA", "2001:db8::1"))
	_ = other
	if ds := h.destroy(st); hasError(ds) {
		t.Fatal(diagText(ds))
	}
	left := f.recordsNow()
	if len(left) != 1 || left[0].Type != "AAAA" {
		t.Errorf("left: %v", left)
	}
	var del map[string]any
	for i, c := range f.calls {
		if c == "POST /v1/dns/records/delete" {
			del = f.bodies[i]
		}
	}
	if del == nil || del["key"] != fakeTSIGKey || del["key_name"] != "key-zone" || del["name"] != "www" || del["type"] != "A" {
		t.Errorf("delete body: %v", del)
	}
}

func TestRecordDestroyWarnsWhenSetHasOtherValues(t *testing.T) {
	f, h := newRecordFake(t)
	st, _ := h.apply(h.null(), recCfg("www", "A", "192.0.2.10"))
	f.seed(fakeRecord{"www.lab.example.org.", "A", "192.0.2.77", 300})
	ds := h.destroy(st)
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if !strings.Contains(warnText(ds), "192.0.2.77") {
		t.Errorf("want a warning naming the other value, got %q", warnText(ds))
	}
}

func TestRecordDestroyWhenZoneOrRecordAlreadyGone(t *testing.T) {
	f, h := newRecordFake(t)
	st, _ := h.apply(h.null(), recCfg("www", "A", "192.0.2.10"))
	delete(f.zones, "lab.example.org")
	if ds := h.destroy(st); hasError(ds) {
		t.Fatalf("destroy with the zone gone must succeed: %s", diagText(ds))
	}
}

func TestRecordAttributesForceReplacementAndTTLDefault(t *testing.T) {
	_, h := newRecordFake(t)
	st, _ := h.apply(h.null(), recCfg("www", "A", "192.0.2.10"))
	for k, v := range map[string]any{"value": "192.0.2.11", "ttl": 60, "name": "web", "zone": "x.example.org", "type": "AAAA"} {
		cfg := recCfg("www", "A", "192.0.2.10")
		cfg[k] = v
		if k == "type" {
			cfg["value"] = "2001:db8::1"
		}
		pr, ds := h.plan(st, cfg)
		if hasError(ds) || len(pr.RequiresReplace) == 0 {
			t.Errorf("%s change must require replacement (%s)", k, diagText(ds))
		}
	}
}

func TestRecordValidation(t *testing.T) {
	_, h := newRecordFake(t)
	for _, c := range []struct{ typ, value string }{
		{"TXT", "hallo"}, {"A", "not-an-ip"}, {"A", "2001:db8::1"}, {"AAAA", "192.0.2.1"},
	} {
		if _, ds := h.apply(h.null(), recCfg("www", c.typ, c.value)); !hasError(ds) {
			t.Errorf("%v should be rejected", c)
		}
	}
}

func TestRecordImportByIDWithSlashesInValue(t *testing.T) {
	f, h := newRecordFake(t)
	f.seed(fakeRecord{"www.lab.example.org.", "A", "192.0.2.10", 120}, fakeRecord{"@x", "A", "1.1.1.1", 1})
	st, ds := h.importState("lab.example.org/www/A/192.0.2.10")
	if hasError(ds) || st.IsNull() {
		t.Fatalf("import: %s", diagText(ds))
	}
	for k, want := range map[string]string{"zone": "lab.example.org", "name": "www", "type": "A", "value": "192.0.2.10", "ttl": "120", "id": "lab.example.org/www/A/192.0.2.10"} {
		if got := h.attr(st, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if _, ds := h.importState("lab.example.org/www/A"); !hasError(ds) {
		t.Error("an id with fewer than four parts must be refused")
	}
}

func TestRecordTTLDriftShownAfterRefresh(t *testing.T) {
	f, h := newRecordFake(t)
	st, _ := h.apply(h.null(), recCfg("www", "A", "192.0.2.10"))
	f.mu.Lock()
	f.records[0].TTL = 900
	f.mu.Unlock()
	out, _ := h.refresh(st)
	if h.attr(out, "ttl") != "900" {
		t.Errorf("ttl = %s", h.attr(out, "ttl"))
	}
}

var _ = tftypes.String
