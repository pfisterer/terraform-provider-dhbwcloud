package provider

import (
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	dynz "github.com/pfisterer/dynamic-zones/client-go"
	osmgt "github.com/pfisterer/openstack-management-api/client-go"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func fileOf(path, content string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if p != path {
			return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
		}
		return []byte(content), nil
	}
}

func noFile(string) ([]byte, error) { return nil, fs.ErrNotExist }

const credFile = `{"os_mgt": {"url": "https://file-os", "token": "os_mgt_file"}, "dns": {"url": "https://file-dns", "token": "dynz_token_file"}}`

func TestLoadConfigDefaults(t *testing.T) {
	got, err := LoadConfig(ProviderModel{}, envOf(nil), noFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(got.CredentialsFile, "/.config/dhbw-cloud/credentials.json") {
		t.Errorf("CredentialsFile = %q", got.CredentialsFile)
	}
	got.CredentialsFile = "" // depends on the home directory of the machine
	want := ResolvedConfig{OSMgtURL: "https://os-mgt-api.apps.dhbw.cloud", DNSURL: "https://dyndnsapi.dhbw.cloud"}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLoadConfigAttributeBeatsEnvBeatsFile(t *testing.T) {
	env := envOf(map[string]string{
		"HOME":                    "/home/u",
		"DHBW_CLOUD_OS_MGT_TOKEN": "os_mgt_env",
		"DHBW_CLOUD_DNS_TOKEN":    "dynz_token_env",
		"DHBW_CLOUD_OS_MGT_URL":   "https://env-os",
		"DHBW_CLOUD_DNS_URL":      "https://env-dns",
	})
	read := fileOf("/home/u/.config/dhbw-cloud/credentials.json", credFile)

	// Attribute wins over env and file.
	got, err := LoadConfig(ProviderModel{
		OSMgtToken: types.StringValue("os_mgt_attr"), DNSToken: types.StringValue("dynz_token_attr"),
		OSMgtURL: types.StringValue("https://attr-os"), DNSURL: types.StringValue("https://attr-dns"),
	}, env, read)
	if err != nil {
		t.Fatal(err)
	}
	want := ResolvedConfig{OSMgtURL: "https://attr-os", OSMgtToken: "os_mgt_attr", DNSURL: "https://attr-dns", DNSToken: "dynz_token_attr", CredentialsFile: "/home/u/.config/dhbw-cloud/credentials.json"}
	if got != want {
		t.Fatalf("attr: got %+v, want %+v", got, want)
	}

	// Env wins over file.
	got, err = LoadConfig(ProviderModel{}, env, read)
	if err != nil {
		t.Fatal(err)
	}
	want = ResolvedConfig{OSMgtURL: "https://env-os", OSMgtToken: "os_mgt_env", DNSURL: "https://env-dns", DNSToken: "dynz_token_env", CredentialsFile: "/home/u/.config/dhbw-cloud/credentials.json"}
	if got != want {
		t.Fatalf("env: got %+v, want %+v", got, want)
	}

	// File alone.
	got, err = LoadConfig(ProviderModel{}, envOf(map[string]string{"HOME": "/home/u"}), read)
	if err != nil {
		t.Fatal(err)
	}
	want = ResolvedConfig{OSMgtURL: "https://file-os", OSMgtToken: "os_mgt_file", DNSURL: "https://file-dns", DNSToken: "dynz_token_file", CredentialsFile: "/home/u/.config/dhbw-cloud/credentials.json"}
	if got != want {
		t.Fatalf("file: got %+v, want %+v", got, want)
	}
}

func TestLoadConfigPartialFileMixesSources(t *testing.T) {
	read := fileOf("/h/.config/dhbw-cloud/credentials.json", `{"dns": {"token": "dynz_token_file"}}`)
	got, err := LoadConfig(ProviderModel{OSMgtToken: types.StringValue("os_mgt_attr")}, envOf(map[string]string{"HOME": "/h"}), read)
	if err != nil {
		t.Fatal(err)
	}
	if got.OSMgtToken != "os_mgt_attr" || got.DNSToken != "dynz_token_file" || got.DNSURL != "https://dyndnsapi.dhbw.cloud" {
		t.Fatalf("got %+v", got)
	}
}

func TestLoadConfigMissingFileIsNoError(t *testing.T) {
	got, err := LoadConfig(ProviderModel{}, envOf(map[string]string{"HOME": "/h"}), noFile)
	if err != nil || got.OSMgtToken != "" || got.DNSToken != "" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestLoadConfigBrokenFileNamesPath(t *testing.T) {
	_, err := LoadConfig(ProviderModel{}, envOf(map[string]string{"DHBW_CLOUD_CREDENTIALS_FILE": "/x/c.json"}), fileOf("/x/c.json", "{not json"))
	if err == nil || !strings.Contains(err.Error(), "/x/c.json") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadConfigUnreadableFileIsError(t *testing.T) {
	read := func(string) ([]byte, error) { return nil, errors.New("permission denied") }
	_, err := LoadConfig(ProviderModel{}, envOf(map[string]string{"HOME": "/h"}), read)
	if err == nil || !strings.Contains(err.Error(), "/h/.config/dhbw-cloud/credentials.json") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadConfigResolvesTilde(t *testing.T) {
	env := envOf(map[string]string{"HOME": "/home/u", "DHBW_CLOUD_CREDENTIALS_FILE": "~/creds/c.json"})
	got, err := LoadConfig(ProviderModel{}, env, fileOf("/home/u/creds/c.json", credFile))
	if err != nil {
		t.Fatal(err)
	}
	if got.OSMgtToken != "os_mgt_file" {
		t.Fatalf("got %+v", got)
	}
}

func TestNewClientsMissingTokenSetsErrOnlyForThatService(t *testing.T) {
	c := NewClients(ResolvedConfig{OSMgtURL: "https://a", OSMgtToken: "os_mgt_x", DNSURL: "https://b"})
	if c.OSMgtErr != nil || c.OSMgt == nil {
		t.Fatalf("os-mgt: %v %v", c.OSMgt, c.OSMgtErr)
	}
	if c.DNS != nil || c.DNSErr == nil {
		t.Fatalf("dns: %v %v", c.DNS, c.DNSErr)
	}
	for _, want := range []string{"dns_token", "DHBW_CLOUD_DNS_TOKEN", "credentials.json"} {
		if !strings.Contains(c.DNSErr.Error(), want) {
			t.Errorf("DNSErr %q lacks %q", c.DNSErr, want)
		}
	}
	c = NewClients(ResolvedConfig{OSMgtURL: "https://a", DNSURL: "https://b", DNSToken: "dynz_token_x"})
	if c.OSMgtErr == nil || !strings.Contains(c.OSMgtErr.Error(), "DHBW_CLOUD_OS_MGT_TOKEN") || c.DNSErr != nil {
		t.Fatalf("%v %v", c.OSMgtErr, c.DNSErr)
	}
}

func TestNewClientsMissingTokenNamesTheResolvedCredentialsFile(t *testing.T) {
	cfg, err := LoadConfig(ProviderModel{}, envOf(map[string]string{"DHBW_CLOUD_CREDENTIALS_FILE": "/srv/ci/dhbw.json"}), noFile)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClients(cfg)
	for _, e := range []error{c.OSMgtErr, c.DNSErr} {
		if e == nil || !strings.Contains(e.Error(), "/srv/ci/dhbw.json") || strings.Contains(e.Error(), "~/.config") {
			t.Errorf("message must name the file from DHBW_CLOUD_CREDENTIALS_FILE: %v", e)
		}
	}
}

func TestNewClientsUseHTTPClientsWithTimeout(t *testing.T) {
	c := NewClients(ResolvedConfig{OSMgtURL: "https://a", OSMgtToken: "os_mgt_x", DNSURL: "https://b", DNSToken: "dynz_token_x"})
	oc, _ := c.OSMgt.ClientInterface.(*osmgt.Client)
	dz, _ := c.DNS.ClientInterface.(*dynz.Client)
	if oc == nil || dz == nil {
		t.Fatalf("unexpected client types %T %T", c.OSMgt.ClientInterface, c.DNS.ClientInterface)
	}
	for name, doer := range map[string]any{"os-mgt": oc.Client, "dns": dz.Client} {
		hc, ok := doer.(*http.Client)
		if !ok || hc.Timeout != httpTimeout || hc.Timeout <= 0 {
			t.Errorf("%s: HTTP client %T without the timeout", name, doer)
		}
	}
}
