package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	updateServerDescription  = "Nameserver that accepts RFC 2136 updates signed with the zone's TSIG key (nsupdate, ddclient with protocol nsupdate, certbot-dns-rfc2136, acme.sh dns_nsupdate, external-dns rfc2136): its public host name without a trailing dot, or its IP address where the DNS API advertises no name. Read from the DNS API's /config.json; null when that cannot be read."
	updatePortDescription    = "Port of update_server and update_server_address, usually 53."
	updateAddressDescription = "IP address of the same nameserver, for clients that accept no host name, such as certbot-dns-rfc2136 (dns_rfc2136_server). It is the address the DNS API reports, currently IPv4 only: from a machine with only IPv6 (the default for VMs in the DHBW Cloud) use update_server with nsupdate, ddclient or acme.sh, whose name resolves there. Null when the DNS API reports no valid address."
)

// updateServer is where RFC 2136 updates of the zones go, as the DNS API's /config.json states it.
type updateServer struct {
	Host    string
	Address string
	Port    int64
}

// dnsConfigJSON is the part of the DNS API's public /config.json that names the nameserver.
type dnsConfigJSON struct {
	Address    string `json:"dns_server_address"`
	Port       int64  `json:"dns_server_port"`
	Advertised string `json:"advertised_nameserver"`
}

// parseUpdateServer takes the update server out of /config.json: the advertised name (without its trailing dot) when there is one, else the raw address; an answer without either or without a port is an error.
func parseUpdateServer(body []byte) (updateServer, error) {
	var c dnsConfigJSON
	if err := json.Unmarshal(body, &c); err != nil {
		return updateServer{}, fmt.Errorf("the answer is not valid JSON: %w", err)
	}
	addr := strings.TrimSpace(c.Address)
	if _, err := netip.ParseAddr(addr); err != nil {
		addr = ""
	}
	host := strings.TrimSuffix(strings.TrimSpace(c.Advertised), ".")
	if host == "" {
		host = strings.TrimSpace(c.Address)
	}
	if host == "" || c.Port <= 0 || c.Port > 65535 {
		return updateServer{}, fmt.Errorf("the answer names no nameserver and port")
	}
	return updateServer{Host: host, Address: addr, Port: c.Port}, nil
}

// dnsUpdateServer reads <dns_url>/config.json once per provider instance; it needs no token.
func (c *Clients) dnsUpdateServer(ctx context.Context) (updateServer, error) {
	c.dnsServerMu.Lock()
	defer c.dnsServerMu.Unlock()
	if c.dnsServerDone {
		return c.dnsServer, c.dnsServerErr
	}
	c.dnsServer, c.dnsServerErr = fetchUpdateServer(ctx, c.dnsURL)
	c.dnsServerDone = true
	return c.dnsServer, c.dnsServerErr
}

func fetchUpdateServer(ctx context.Context, base string) (updateServer, error) {
	if base == "" {
		return updateServer{}, fmt.Errorf("no DNS API URL is configured")
	}
	url := strings.TrimRight(base, "/") + "/config.json"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return updateServer{}, err
	}
	res, err := (&http.Client{Timeout: httpTimeout}).Do(req)
	if err != nil {
		return updateServer{}, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return updateServer{}, fmt.Errorf("%s answered %d", url, res.StatusCode)
	}
	s, err := parseUpdateServer(body)
	if err != nil {
		return updateServer{}, fmt.Errorf("%s: %w", url, err)
	}
	return s, nil
}

// updateServerAttrs are the update server as attribute values.
type updateServerAttrs struct {
	Server, Address types.String
	Port            types.Int64
}

// updateServerValues is the update server as attribute values; when it cannot be read all are null and a warning says why, because the zone itself is fine without them.
func updateServerValues(ctx context.Context, c *Clients, diags *diag.Diagnostics) updateServerAttrs {
	none := updateServerAttrs{types.StringNull(), types.StringNull(), types.Int64Null()}
	if c == nil {
		return none
	}
	s, err := c.dnsUpdateServer(ctx)
	if err != nil {
		diags.AddWarning("Update server unknown", "The nameserver for RFC 2136 updates could not be read from the DNS API, so update_server, update_server_address and update_port stay empty: "+err.Error())
		return none
	}
	a := updateServerAttrs{types.StringValue(s.Host), types.StringNull(), types.Int64Value(s.Port)}
	if s.Address != "" {
		a.Address = types.StringValue(s.Address)
	}
	return a
}
