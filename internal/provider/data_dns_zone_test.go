package provider

import (
	"strings"
	"testing"
)

// zoneDS reads the data source dhbwcloud_dns_zone against the fake DNS API.
func zoneDS(t *testing.T, f *fakeDNS, name string) (map[string]string, string) {
	t.Helper()
	h := newDNSHarness(t, f.URL, zoneType)
	ds := &dsHarness{t: t, srv: h.srv, sch: h.sch}
	m, diags := ds.read(zoneType, map[string]string{"name": name})
	if m == nil {
		return nil, diagText(diags)
	}
	out := map[string]string{}
	for k, v := range m {
		switch {
		case v.IsNull():
			out[k] = "<null>"
		case k == "update_port":
			out[k] = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(v.String(), "tftypes.Number<\""), "\">"))
		default:
			out[k] = tfStr(t, v)
		}
	}
	return out, ""
}

func TestZoneDataSourceReadsKeyAndUpdateServer(t *testing.T) {
	f := newFakeDNS(t)
	f.zones["alice.users.example.org"] = true
	got, errs := zoneDS(t, f, "alice.users.example.org")
	if got == nil {
		t.Fatal(errs)
	}
	for k, want := range map[string]string{"id": "alice.users.example.org", "tsig_key_name": "key-zone", "tsig_algorithm": "hmac-sha256", "tsig_key": fakeTSIGKey, "update_server": "ns.example.org", "update_server_address": "192.0.2.53", "update_port": "5353"} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	// Reading must never change the zone.
	for _, c := range strings.Split(f.callList(), "\n") {
		if !strings.HasPrefix(c, "GET ") {
			t.Errorf("unexpected call %s", c)
		}
	}
}

func TestZoneDataSourceFallsBackToServerAddress(t *testing.T) {
	f := newFakeDNS(t)
	f.noAdvertised = true
	f.zones["lab.example.org"] = true
	got, errs := zoneDS(t, f, "lab.example.org")
	if got == nil {
		t.Fatal(errs)
	}
	if got["update_server"] != "192.0.2.53" || got["update_server_address"] != "192.0.2.53" {
		t.Errorf("update_server = %q", got["update_server"])
	}
}

func TestZoneDataSourceReadOnlyTokenHasNoKey(t *testing.T) {
	f := newFakeDNS(t)
	f.readOnly = true
	f.zones["lab.example.org"] = true
	got, errs := zoneDS(t, f, "lab.example.org")
	if got == nil {
		t.Fatal(errs)
	}
	if got["tsig_key"] != "<null>" || got["tsig_key_name"] != "<null>" {
		t.Errorf("want no key with a read-only token, got %v", got)
	}
}

func TestZoneDataSourceMissingZoneIsAnError(t *testing.T) {
	f := newFakeDNS(t)
	got, errs := zoneDS(t, f, "nope.example.org")
	if got != nil || !strings.Contains(errs, "does not exist") {
		t.Fatalf("want a not-found error, got %v %q", got, errs)
	}
}

func TestZoneDataSourceNotOwnerIsAnError(t *testing.T) {
	f := newFakeDNS(t)
	f.zoneForbidden = true
	got, errs := zoneDS(t, f, "lab.example.org")
	if got != nil || !strings.Contains(errs, "not yours") {
		t.Fatalf("want a not-owner error, got %v %q", got, errs)
	}
}

func TestZoneDataSourceWithoutConfigKeepsKey(t *testing.T) {
	f := newFakeDNS(t)
	f.configFails = true
	f.zones["lab.example.org"] = true
	got, errs := zoneDS(t, f, "lab.example.org")
	if got == nil {
		t.Fatal(errs)
	}
	if got["tsig_key"] != fakeTSIGKey || got["update_server"] != "<null>" || got["update_server_address"] != "<null>" || got["update_port"] != "<null>" {
		t.Errorf("want the key and an empty server, got %v", got)
	}
}

func TestZoneResourceHasUpdateServer(t *testing.T) {
	f := newFakeDNS(t)
	h := newDNSHarness(t, f.URL, zoneType)
	st, ds := h.apply(h.null(), map[string]any{"name": "lab.example.org"})
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if h.attr(st, "update_server") != "ns.example.org" || h.attr(st, "update_port") != "5353" {
		t.Errorf("update_server %q port %q", h.attr(st, "update_server"), h.attr(st, "update_port"))
	}
	// A refresh while config.json is down keeps what the state knows.
	f.configFails = true
	h2 := newDNSHarness(t, f.URL, zoneType)
	st2, ds := h2.refresh(st)
	if hasError(ds) {
		t.Fatal(diagText(ds))
	}
	if h2.attr(st2, "update_server") != "ns.example.org" {
		t.Errorf("refresh lost update_server: %q", h2.attr(st2, "update_server"))
	}
}

func TestParseUpdateServer(t *testing.T) {
	for _, c := range []struct {
		body, host, addr string
		port             int64
		bad              bool
	}{
		{`{"dns_server_address":"141.72.5.244","dns_server_port":53,"advertised_nameserver":"ns.cloud-ns.dhbw-mannheim.de."}`, "ns.cloud-ns.dhbw-mannheim.de", "141.72.5.244", 53, false},
		{`{"dns_server_address":"141.72.5.244","dns_server_port":53}`, "141.72.5.244", "141.72.5.244", 53, false},
		{`{"dns_server_address":"not-an-ip","dns_server_port":53,"advertised_nameserver":"ns.example.org."}`, "ns.example.org", "", 53, false},
		{`{"dns_server_port":53}`, "", "", 0, true},
		{`{"dns_server_address":"141.72.5.244"}`, "", "", 0, true},
		{`nonsense`, "", "", 0, true},
	} {
		s, err := parseUpdateServer([]byte(c.body))
		if (err != nil) != c.bad || s.Host != c.host || s.Address != c.addr || s.Port != c.port {
			t.Errorf("%s: got %+v %v", c.body, s, err)
		}
	}
}
